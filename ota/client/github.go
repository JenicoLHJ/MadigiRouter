package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/JenicoMadigi/MadigiRouter/ota/protocol"
)

// DefaultGitHubCatalogURL is the static catalog committed in the repository.
// It is served by raw.githubusercontent.com (CDN, outside the REST API rate
// limit), so a 60s poll from every client never consumes GitHub API quota.
const DefaultGitHubCatalogURL = "https://raw.githubusercontent.com/JenicoMadigi/MadigiRouter/main/ota/catalog/catalog.json"

// GitHubPlatform is the asset of one release for one platform key. SHA256 is
// GitHub's own release-asset digest with the "sha256:" prefix removed.
type GitHubPlatform struct {
	Asset              string `json:"asset"`
	URL                string `json:"url"`
	SHA256             string `json:"sha256"`
	Size               int64  `json:"size"`
	InstallationMethod string `json:"installationMethod,omitempty"`
	CommandArgs        string `json:"commandArgs,omitempty"`
	Kind               string `json:"kind,omitempty"`
}

// GitHubRelease is one version of the catalog.
type GitHubRelease struct {
	Version     string                    `json:"version"`
	Tag         string                    `json:"tag"`
	PublishedAt string                    `json:"publishedAt"`
	NotesURL    string                    `json:"notesUrl"`
	Platforms   map[string]GitHubPlatform `json:"platforms"`
}

// GitHubCatalog is the static catalog the github backend polls.
type GitHubCatalog struct {
	SchemaVersion int             `json:"schemaVersion"`
	GeneratedAt   string          `json:"generatedAt"`
	Latest        string          `json:"latest"`
	Releases      []GitHubRelease `json:"releases"`
}

// PlatformKeys returns the catalog platform keys of a GOOS/GOARCH pair in
// preference order: on Linux the .deb is preferred over the tarball.
func PlatformKeys(goos, goarch string) []string {
	arch := strings.ToLower(strings.TrimSpace(goarch))
	switch arch {
	case "amd64", "x86_64", "x64":
		arch = "x64"
	case "arm64", "aarch64":
		arch = "arm64"
	case "386", "x86":
		arch = "x86"
	}
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "windows":
		return []string{"windows-" + arch}
	case "darwin":
		return []string{"macos-" + arch, "macos-" + arch + "-zip"}
	case "linux":
		return []string{"linux-" + arch + "-deb", "linux-" + arch + "-tar"}
	default:
		return []string{strings.ToLower(goos) + "-" + arch}
	}
}

// FetchGitHubCatalog reads the static catalog JSON. No credentials are sent:
// the catalog is public static content, which keeps the poll outside the
// GitHub REST API rate limit.
func FetchGitHubCatalog(ctx context.Context, hc *http.Client, catalogURL string) (GitHubCatalog, error) {
	if hc == nil {
		hc = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, catalogURL, nil)
	if err != nil {
		return GitHubCatalog{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := hc.Do(req)
	if err != nil {
		return GitHubCatalog{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return GitHubCatalog{}, fmt.Errorf("catalog http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return GitHubCatalog{}, err
	}
	var cat GitHubCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return GitHubCatalog{}, fmt.Errorf("invalid catalog: %w", err)
	}
	if cat.SchemaVersion != 0 && cat.SchemaVersion != 1 {
		return GitHubCatalog{}, fmt.Errorf("unsupported catalog schemaVersion %d", cat.SchemaVersion)
	}
	return cat, nil
}

// SelectGitHubRelease returns the newest release of the catalog that ships an
// asset for this platform and is newer than current. A release newer than the
// best usable one whose asset is invalid blocks the update (invalid_package),
// so a broken release cannot be skipped silently.
func SelectGitHubRelease(cat GitHubCatalog, currentVersion, goos, goarch string) (*UpdateRelease, error) {
	keys := PlatformKeys(goos, goarch)
	var best *UpdateRelease
	var invalidVersion string
	var invalidErr error
	for _, rel := range cat.Releases {
		if !protocol.IsNewer(rel.Version, currentVersion) {
			continue
		}
		platform, key, ok := platformOf(rel, keys)
		if !ok {
			continue
		}
		relCopy := rel
		relCopy.Version = strings.TrimSpace(relCopy.Version)
		candidate, err := releaseFromGitHub(relCopy, key, platform)
		if err != nil {
			if best == nil || invalidVersion == "" || protocol.IsNewer(rel.Version, invalidVersion) {
				invalidVersion = rel.Version
				invalidErr = fmt.Errorf("invalid update package %s: %w", rel.Version, err)
			}
			continue
		}
		if best == nil || protocol.IsNewer(candidate.Version, best.Version) {
			copied := candidate
			best = &copied
		}
	}
	if best == nil {
		if invalidErr != nil {
			return nil, invalidErr
		}
		return nil, nil
	}
	if invalidErr != nil && protocol.IsNewer(invalidVersion, best.Version) {
		return nil, invalidErr
	}
	return best, nil
}

// platformOf picks the first catalog platform key present in rel.
func platformOf(rel GitHubRelease, keys []string) (GitHubPlatform, string, bool) {
	for _, key := range keys {
		if p, ok := rel.Platforms[key]; ok && strings.TrimSpace(p.URL) != "" {
			return p, key, true
		}
	}
	return GitHubPlatform{}, "", false
}

// releaseFromGitHub converts one catalog platform entry into the release the
// state machine and the UI already understand.
func releaseFromGitHub(rel GitHubRelease, platformKey string, p GitHubPlatform) (UpdateRelease, error) {
	method := strings.TrimSpace(p.InstallationMethod)
	if method == "" {
		if strings.HasPrefix(platformKey, "windows-") {
			method = "exe"
		} else {
			method = "manual"
		}
	}
	date := strings.TrimSpace(rel.PublishedAt)
	if len(date) >= 10 {
		date = date[:10]
	}
	release := UpdateRelease{
		Version:            strings.TrimSpace(rel.Version),
		Date:               date,
		DisplayName:        "MAR",
		PackageType:        PackageTypeApp,
		PackageIdentity:    protocol.SHA256Hex([]byte("github\x1f" + platformKey)),
		InstallationMethod: method,
		EntryFile:          strings.TrimSpace(p.Asset),
		CommandArgs:        p.CommandArgs,
		FileURL:            strings.TrimSpace(p.URL),
		FileSize:           p.Size,
		CheckSum:           strings.ToLower(strings.TrimSpace(p.SHA256)),
	}
	if err := release.Validate(); err != nil {
		return UpdateRelease{}, err
	}
	return release, nil
}

// GitHubHeartbeatInterval is the catalog poll interval of settings.
func GitHubHeartbeatInterval(s Settings) time.Duration {
	secs := s.HeartbeatSeconds
	if secs <= 0 {
		secs = DefaultHeartbeatSeconds
	}
	return time.Duration(secs) * time.Second
}
