// Command mar-ota publishes MAR releases to an OTA service and inspects the
// catalog. It speaks the documented admin-service and app-service APIs with
// the same signed requests as the client.
//
//	mar-ota publish -server https://ota.example.com -app-id MAR -api-key <key> \
//	    -file mar-setup-1.0.4-amd64.exe -version 1.0.4 -args /S
//	mar-ota catalog -server https://ota.example.com -app-id MAR -api-key <key> -manufacturer LENOVO -model 82xx
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/JenicoMadigi/MadigiRouter/ota/client"
	"github.com/JenicoMadigi/MadigiRouter/ota/protocol"
)

const version = "1.0.0"

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: mar-ota <publish|catalog|github-catalog|version> [flags]")
	fmt.Fprintln(os.Stderr, "  publish         upload a package file and publish its metadata JSON")
	fmt.Fprintln(os.Stderr, "  catalog         fetch GET /manager-app-service/catalog/driver and print it")
	fmt.Fprintln(os.Stderr, "  github-catalog  build the static catalog JSON from GitHub Releases")
	fmt.Fprintln(os.Stderr, "  version         print the tool version")
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "publish":
		runPublish(os.Args[2:])
	case "catalog":
		runCatalog(os.Args[2:])
	case "github-catalog":
		runGitHubCatalog(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("mar-ota %s\n", version)
	default:
		usage()
		os.Exit(2)
	}
}

func runPublish(args []string) {
	fs := flag.NewFlagSet("publish", flag.ExitOnError)
	serverURL := fs.String("server", envOr("MAR_OTA_SERVER", ""), "OTA service base URL")
	appID := fs.String("app-id", envOr("MAR_OTA_APP_ID", "MAR"), "X-App-ID")
	apiKey := fs.String("api-key", envOr("MAR_OTA_API_KEY", ""), "X-Api-Key (admin)")
	file := fs.String("file", "", "package file to upload (required)")
	directoryCode := fs.String("directory-code", "APP", "storage directory code of the presigned upload")
	ver := fs.String("version", "", "driverVersion published to clients, e.g. 1.0.4 (required)")
	date := fs.String("date", "", "driverDate YYYY-MM-DD (default today, UTC)")
	manufacturer := fs.String("manufacturer", "*", "systemManufacturer (* = every machine)")
	model := fs.String("model", "*", "systemModel (* = every model)")
	sku := fs.String("sku", "", "systemSku")
	board := fs.String("board", "*", "baseBoardProduct (* = every board)")
	displayName := fs.String("display-name", "MAR", "displayName")
	packageType := fs.String("package-type", client.PackageTypeApp, "packageType (app = MAR application update)")
	group := fs.String("group", "software-components", "driverGroupId")
	method := fs.String("method", "exe", "installationMethod: powershell, exe, msi, bat, inf, manual")
	entryFile := fs.String("entry-file", "", "entryFile (default: the file name)")
	commandArgs := fs.String("args", "", "commandArgs, e.g. /S")
	identity := fs.String("identity", "", "packageIdentity (default: derived from the target fields)")
	hardware := fs.String("hardware-ids", "", "comma-separated hardwareIds")
	projectCode := fs.String("project-code", "", "projectCode")
	remark := fs.String("remark", "", "remark")
	timeout := fs.Duration("timeout", 30*time.Minute, "upload timeout")
	fs.Parse(args)

	if *serverURL == "" || *file == "" || *ver == "" {
		fs.Usage()
		os.Exit(2)
	}
	if *date == "" {
		*date = time.Now().UTC().Format("2006-01-02")
	}
	f, err := os.Open(*file)
	if err != nil {
		fatal(err)
	}
	sum := sha256.New()
	size, err := io.Copy(sum, f)
	f.Close()
	if err != nil {
		fatal(err)
	}
	checksum := hex.EncodeToString(sum.Sum(nil))
	c := &client.Client{BaseURL: *serverURL, AppID: *appID, APIKey: *apiKey, Language: protocol.LangZhCN, Env: protocol.EnvProd}
	req := protocol.UploadRequest{
		ProjectCode:        *projectCode,
		SystemManufacturer: *manufacturer,
		SystemModel:        *model,
		SystemSku:          *sku,
		BaseBoardProduct:   *board,
		HardwareIDs:        splitList(*hardware),
		DriverGroupID:      *group,
		DisplayName:        *displayName,
		PackageIdentity:    strings.ToLower(strings.TrimSpace(*identity)),
		PackageType:        *packageType,
		DriverDate:         *date,
		DriverVersion:      *ver,
		InstallationMethod: *method,
		EntryFile:          *entryFile,
		FilePath:           "",
		FileSize:           size,
		CheckSum:           checksum,
	}
	if *commandArgs != "" {
		req.CommandArgs = commandArgs
	}
	if *remark != "" {
		req.Remark = remark
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	name := filepath.Base(*file)
	presigned, err := c.PublishFile(ctx, req, *directoryCode, name, func() (io.ReadCloser, error) { return os.Open(*file) }, size, checksum)
	if err != nil {
		fatal(err)
	}
	if req.PackageIdentity == "" {
		req.PackageIdentity = protocol.PackageIdentity(req.SystemManufacturer, req.SystemModel, req.SystemSku, req.BaseBoardProduct, req.DriverGroupID, req.PackageType, req.DisplayName)
	}
	fmt.Printf("uploaded  %s (%d bytes, sha256 %s)\n", presigned.FilePath, size, checksum)
	fmt.Printf("published %s %s packageType=%s identity=%s\n", *displayName, *ver, *packageType, req.PackageIdentity)
}

func runCatalog(args []string) {
	fs := flag.NewFlagSet("catalog", flag.ExitOnError)
	serverURL := fs.String("server", envOr("MAR_OTA_SERVER", ""), "OTA service base URL")
	appID := fs.String("app-id", envOr("MAR_OTA_APP_ID", "MAR"), "X-App-ID")
	apiKey := fs.String("api-key", envOr("MAR_OTA_API_KEY", ""), "X-Api-Key")
	manufacturer := fs.String("manufacturer", "*", "systemManufacturer")
	model := fs.String("model", "", "systemModel")
	sku := fs.String("sku", "", "systemSku")
	board := fs.String("board", "", "baseBoardProduct")
	fs.Parse(args)
	if *serverURL == "" {
		fs.Usage()
		os.Exit(2)
	}
	c := &client.Client{BaseURL: *serverURL, AppID: *appID, APIKey: *apiKey, Language: protocol.LangZhCN, Env: protocol.EnvProd, HTTP: &http.Client{Timeout: 30 * time.Second}}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	groups, err := c.Catalog(ctx, protocol.DeviceQuery{SystemManufacturer: *manufacturer, SystemModel: *model, SystemSku: *sku, BaseBoardProduct: *board})
	if err != nil {
		fatal(err)
	}
	raw, _ := json.MarshalIndent(groups, "", "  ")
	fmt.Println(string(raw))
}

// ghRelease and ghAsset are the GitHub Releases API fields the catalog
// builder reads.
type ghRelease struct {
	TagName     string    `json:"tag_name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt string    `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	Assets      []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// runGitHubCatalog builds the static catalog the github OTA backend polls.
// The SHA-256 of every asset comes from GitHub's own release-asset digest, so
// the catalog never has to download the packages. The result is committed
// into the repository (ota/catalog/catalog.json) and served by
// raw.githubusercontent.com, outside the REST API rate limit.
func runGitHubCatalog(args []string) {
	fs := flag.NewFlagSet("github-catalog", flag.ExitOnError)
	repo := fs.String("repo", envOr("GITHUB_REPOSITORY", "JenicoMadigi/MadigiRouter"), "GitHub repository owner/name")
	out := fs.String("out", "catalog/catalog.json", "catalog file to write")
	api := fs.String("api", "https://api.github.com", "GitHub API base URL")
	token := fs.String("token", envOr("GITHUB_TOKEN", ""), "GitHub token for the API (optional for public repositories)")
	limit := fs.Int("max", 30, "how many recent releases to read")
	fs.Parse(args)

	releases, err := fetchReleases(*api, *repo, *token, *limit)
	if err != nil {
		fatal(err)
	}
	cat := buildGitHubCatalog(releases, time.Now().UTC())
	if cat.Latest == "" {
		fatal(errors.New("no release with a known platform asset and sha256 digest was found"))
	}
	raw, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		fatal(err)
	}
	raw = append(raw, '\n')
	if dir := filepath.Dir(*out); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fatal(err)
		}
	}
	if err := os.WriteFile(*out, raw, 0o644); err != nil {
		fatal(err)
	}
	fmt.Printf("catalog %s: latest %s, %d releases\n", *out, cat.Latest, len(cat.Releases))
}

func fetchReleases(api, repo, token string, limit int) ([]ghRelease, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	url := fmt.Sprintf("%s/repos/%s/releases?per_page=%d", strings.TrimRight(api, "/"), strings.Trim(repo, "/"), limit)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github releases http %d", resp.StatusCode)
	}
	var releases []ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, fmt.Errorf("decode releases: %w", err)
	}
	return releases, nil
}

// buildGitHubCatalog turns the GitHub releases into the static catalog, newest
// version first. Drafts, prereleases and assets without a digest are skipped.
func buildGitHubCatalog(releases []ghRelease, now time.Time) client.GitHubCatalog {
	cat := client.GitHubCatalog{SchemaVersion: 1, GeneratedAt: now.UTC().Format(time.RFC3339)}
	for _, rel := range releases {
		if rel.Draft || rel.Prerelease {
			continue
		}
		version := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v"), "V")
		if version == "" {
			continue
		}
		platforms := map[string]client.GitHubPlatform{}
		for _, asset := range rel.Assets {
			key, platform, ok := platformForAsset(asset.Name)
			if !ok {
				continue
			}
			digest := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(asset.Digest)), "sha256:")
			if !protocol.ValidCheckSum(digest) {
				fmt.Fprintf(os.Stderr, "mar-ota: skipping %s: GitHub reports no sha256 digest\n", asset.Name)
				continue
			}
			if _, exists := platforms[key]; exists {
				continue
			}
			platform.Asset = asset.Name
			platform.URL = asset.BrowserDownloadURL
			platform.SHA256 = digest
			platform.Size = asset.Size
			platforms[key] = platform
		}
		if len(platforms) == 0 {
			continue
		}
		cat.Releases = append(cat.Releases, client.GitHubRelease{
			Version:     version,
			Tag:         rel.TagName,
			PublishedAt: rel.PublishedAt,
			NotesURL:    rel.HTMLURL,
			Platforms:   platforms,
		})
	}
	sort.SliceStable(cat.Releases, func(i, j int) bool {
		return protocol.CompareVersions(cat.Releases[i].Version, cat.Releases[j].Version) > 0
	})
	if len(cat.Releases) > 0 {
		cat.Latest = cat.Releases[0].Version
	}
	return cat
}

// platformForAsset maps a release asset file name to its catalog platform
// key. The keys match client.PlatformKeys.
func platformForAsset(name string) (string, client.GitHubPlatform, bool) {
	lower := strings.ToLower(name)
	arch := "x64"
	if strings.Contains(lower, "arm64") || strings.Contains(lower, "aarch64") {
		arch = "arm64"
	}
	switch {
	case strings.HasSuffix(lower, ".exe") && strings.Contains(lower, "setup"):
		return "windows-" + arch, client.GitHubPlatform{InstallationMethod: "exe", CommandArgs: "/S", Kind: "exe"}, true
	case strings.HasSuffix(lower, ".dmg"):
		return "macos-" + arch, client.GitHubPlatform{InstallationMethod: "manual", Kind: "dmg"}, true
	case strings.HasSuffix(lower, ".app.zip"):
		return "macos-" + arch + "-zip", client.GitHubPlatform{InstallationMethod: "manual", Kind: "zip"}, true
	case strings.HasSuffix(lower, ".deb"):
		return "linux-" + arch + "-deb", client.GitHubPlatform{InstallationMethod: "manual", Kind: "deb"}, true
	case strings.HasSuffix(lower, ".tar.gz") && strings.Contains(lower, "linux"):
		return "linux-" + arch + "-tar", client.GitHubPlatform{InstallationMethod: "manual", Kind: "tar.gz"}, true
	}
	return "", client.GitHubPlatform{}, false
}

func splitList(value string) []string {
	var out []string
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "mar-ota:", err)
	os.Exit(1)
}
