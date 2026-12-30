package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JenicoMadigi/MadigiRouter/ota/client"
)

// End-to-end strict tests for the GitHub OTA pipeline: the real catalog
// generator (fetchReleases + buildGitHubCatalog) reads a mock GitHub Releases
// API, and the real client state machine consumes the generated catalog and
// downloads assets through a server that mimics GitHub's behaviour (302
// redirect to the asset CDN, HTTP Range/206 resume).

func e2eAssets(version string) map[string][]byte {
	body := []byte("MAR GitHub installer " + version)
	return map[string][]byte{
		"mar-setup-" + version + "-amd64.exe": body,
		"mar-" + version + "-amd64.dmg":       body,
		"mar_" + version + "_amd64.deb":       body,
	}
}

func e2eDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// e2eGitHub mimics the two GitHub sides the OTA client touches:
//   - the Releases API (digests, prerelease/draft flags, null digests)
//   - the asset download (302 redirect, Range/206 resume)
type e2eGitHub struct {
	api    *httptest.Server
	assets *httptest.Server
	files  map[string][]byte
	ranges atomic.Int32
	tamper func(name string)
}

func newE2eGitHub(t *testing.T, version string) *e2eGitHub {
	t.Helper()
	files := e2eAssets(version)
	g := &e2eGitHub{files: files}
	g.assets = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			http.Redirect(w, r, "/blob/"+strings.TrimPrefix(r.URL.Path, "/assets/"), http.StatusFound)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/blob/") {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/blob/")
		body, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if g.tamper != nil {
			g.tamper(name)
		}
		if rg := r.Header.Get("Range"); rg != "" {
			var start int64
			if _, err := fmt.Sscanf(rg, "bytes=%d-", &start); err == nil && start >= 0 && start < int64(len(body)) {
				g.ranges.Add(1)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(body)-1, len(body)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(body[start:])
				return
			}
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(g.assets.Close)

	mkAsset := func(name string, body []byte, digest any) map[string]any {
		return map[string]any{
			"name":                 name,
			"size":                 len(body),
			"digest":               digest,
			"browser_download_url": g.assets.URL + "/assets/" + name,
		}
	}
	release := func(tag, published string, draft, prerelease bool, assets ...map[string]any) map[string]any {
		return map[string]any{
			"tag_name": tag, "draft": draft, "prerelease": prerelease,
			"published_at": published,
			"html_url":     "https://github.com/o/r/releases/tag/" + tag,
			"assets":       assets,
		}
	}
	body := files["mar-setup-"+version+"-amd64.exe"]
	digest := "sha256:" + e2eDigest(body)
	releases := []map[string]any{
		// A prerelease and a draft must never reach clients.
		release("v9.9.9-rc1", "2026-12-30T00:00:00Z", false, true,
			mkAsset("mar-setup-9.9.9-rc1-amd64.exe", body, digest)),
		release("v9.9.8", "2026-12-30T00:00:00Z", true, false,
			mkAsset("mar-setup-9.9.8-amd64.exe", body, digest)),
		// The current release: three platforms plus assets that must be skipped
		// (no digest, unknown file name).
		release("v"+version, "2026-12-30T00:00:00Z", false, false,
			mkAsset("mar-setup-"+version+"-amd64.exe", body, digest),
			mkAsset("mar-"+version+"-amd64.dmg", files["mar-"+version+"-amd64.dmg"], "sha256:"+e2eDigest(files["mar-"+version+"-amd64.dmg"])),
			mkAsset("mar_"+version+"_amd64.deb", files["mar_"+version+"_amd64.deb"], "sha256:"+e2eDigest(files["mar_"+version+"_amd64.deb"])),
			mkAsset("mar-setup-"+version+"-arm64.exe", body, nil),
			mkAsset("README.txt", []byte("notes"), "sha256:"+e2eDigest([]byte("notes")))),
		// An older release, for version ordering.
		release("v1.2.0", "2026-12-29T00:00:00Z", false, false,
			mkAsset("mar-setup-1.2.0-amd64.exe", []byte("MAR GitHub installer 1.2.0"), "sha256:"+e2eDigest([]byte("MAR GitHub installer 1.2.0")))),
	}
	g.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/o/r/releases" {
			_ = json.NewEncoder(w).Encode(releases)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(g.api.Close)
	return g
}

func (g *e2eGitHub) catalog(t *testing.T) client.GitHubCatalog {
	t.Helper()
	releases, err := fetchReleases(g.api.URL, "o/r", "", 30)
	if err != nil {
		t.Fatalf("fetchReleases: %v", err)
	}
	return buildGitHubCatalog(releases, time.Now())
}

func (g *e2eGitHub) serve(t *testing.T, cat client.GitHubCatalog) string {
	t.Helper()
	raw, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		t.Fatalf("marshal catalog: %v", err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog.json" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(raw)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts.URL + "/catalog.json"
}

func e2eManager(t *testing.T, catalogURL, current string) (*client.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	m := client.NewManager(client.Config{
		AppName:          "MAR",
		CurrentVersion:   current,
		Platform:         "windows",
		Arch:             "amd64",
		DataDir:          dir,
		Settings:         client.DefaultSettings(),
		InstallSupported: true,
		Runner: func(context.Context, client.InstallPlan, string) (int, error) {
			return 0, nil
		},
		AutoCheckInterval: time.Hour,
		FirstCheckDelay:   time.Hour,
	})
	patch, _ := json.Marshal(map[string]any{
		"backend":       "github",
		"catalog_url":   catalogURL,
		"auto_download": false,
	})
	if _, err := m.SaveSettings(context.Background(), patch); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	return m, dir
}

func waitE2EPhase(t *testing.T, m *client.Manager, want string) client.OTAStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last client.OTAStatus
	for time.Now().Before(deadline) {
		last, _ = m.Status(context.Background())
		if last.Phase == want {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("phase did not become %q, last: %+v", want, last)
	return last
}

func TestGitHubCatalogGeneratorStrict(t *testing.T) {
	g := newE2eGitHub(t, "1.3.0")
	cat := g.catalog(t)

	if cat.Latest != "1.3.0" {
		t.Fatalf("latest = %q, want 1.3.0 (prerelease/draft must be excluded)", cat.Latest)
	}
	if len(cat.Releases) != 2 {
		t.Fatalf("releases = %d, want 2 (1.3.0 + 1.2.0)", len(cat.Releases))
	}
	if cat.Releases[0].Version != "1.3.0" || cat.Releases[1].Version != "1.2.0" {
		t.Fatalf("releases not sorted newest first: %v %v", cat.Releases[0].Version, cat.Releases[1].Version)
	}
	platforms := cat.Releases[0].Platforms
	if len(platforms) != 3 {
		t.Fatalf("platforms = %d, want 3 (exe, dmg, deb)", len(platforms))
	}
	for _, key := range []string{"windows-x64", "macos-x64", "linux-x64-deb"} {
		p, ok := platforms[key]
		if !ok {
			t.Fatalf("missing platform %s", key)
		}
		if !strings.HasPrefix(p.URL, g.assets.URL+"/assets/") {
			t.Fatalf("%s url = %q", key, p.URL)
		}
		if len(p.SHA256) != 64 || p.Size <= 0 {
			t.Fatalf("%s digest/size wrong: %+v", key, p)
		}
	}
	// The arm64 exe has no digest and the README is not a platform asset:
	// neither may appear.
	if _, ok := platforms["windows-arm64"]; ok {
		t.Fatalf("asset without a GitHub digest must be skipped")
	}
	if platforms["windows-x64"].InstallationMethod != "exe" || platforms["windows-x64"].CommandArgs != "/S" {
		t.Fatalf("windows install method/args wrong: %+v", platforms["windows-x64"])
	}
	if platforms["macos-x64"].InstallationMethod != "manual" || platforms["linux-x64-deb"].Kind != "deb" {
		t.Fatalf("macos/linux method wrong: %+v %+v", platforms["macos-x64"], platforms["linux-x64-deb"])
	}
}

func TestPlatformForAssetNaming(t *testing.T) {
	cases := []struct{ name, want string }{
		{"mar-setup-1.3.0-amd64.exe", "windows-x64"},
		{"mar-setup-1.3.0-arm64.exe", "windows-arm64"},
		{"mar-1.3.0-amd64.dmg", "macos-x64"},
		{"MAR-1.3.0-macOS-x64.app.zip", "macos-x64-zip"},
		{"mar_1.3.0_amd64.deb", "linux-x64-deb"},
		{"mar-1.3.0-linux-amd64.tar.gz", "linux-x64-tar"},
		{"SHA256SUMS", ""},
		{"mar-1.3.0-linux-arm64.tar.gz", "linux-arm64-tar"},
	}
	for _, c := range cases {
		key, _, ok := platformForAsset(c.name)
		if ok != (c.want != "") || (c.want != "" && key != c.want) {
			t.Fatalf("platformForAsset(%q) = %q,%v want %q", c.name, key, ok, c.want)
		}
	}
}

func TestGitHubE2ECheckDownloadInstall(t *testing.T) {
	g := newE2eGitHub(t, "1.3.0")
	catalogURL := g.serve(t, g.catalog(t))
	m, dir := e2eManager(t, catalogURL, "1.2.0")

	snap, err := m.Check(context.Background())
	if err != nil || snap.Phase != client.PhaseAvailable {
		t.Fatalf("check: %+v %v", snap, err)
	}
	if snap.Release == nil || snap.Release.Version != "1.3.0" || snap.Release.CheckSum != e2eDigest(e2eAssets("1.3.0")["mar-setup-1.3.0-amd64.exe"]) {
		t.Fatalf("release wrong: %+v", snap.Release)
	}

	snap, err = m.Download(context.Background())
	if err != nil || snap.Phase != client.PhaseReady {
		t.Fatalf("download: %+v %v", snap, err)
	}
	cached, err := os.ReadFile(filepath.Join(dir, "downloads", snap.Release.CheckSum+".pkg"))
	if err != nil || string(cached) != "MAR GitHub installer 1.3.0" {
		t.Fatalf("cached package wrong: %v %q", err, cached)
	}
	if g.ranges.Load() != 0 {
		t.Fatalf("fresh download must not use Range, got %d partial responses", g.ranges.Load())
	}

	if _, err := m.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	snap = waitE2EPhase(t, m, client.PhaseInstalled)
	if snap.LastReport == nil || !snap.LastReport.Delivered || !snap.LastReport.Result || snap.LastReport.Version != "1.3.0" {
		t.Fatalf("report wrong: %+v", snap.LastReport)
	}
}

func TestGitHubE2EResumeUsesRange(t *testing.T) {
	g := newE2eGitHub(t, "1.3.0")
	catalogURL := g.serve(t, g.catalog(t))
	m, dir := e2eManager(t, catalogURL, "1.2.0")
	snap, _ := m.Check(context.Background())
	if snap.Release == nil {
		t.Fatalf("no release offered: %+v", snap)
	}
	// Simulate an interrupted download: keep the first 10 bytes.
	body := e2eAssets("1.3.0")["mar-setup-1.3.0-amd64.exe"]
	partDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(partDir, 0o755); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(partDir, snap.Release.CheckSum+".pkg.part")
	if err := os.WriteFile(part, body[:10], 0o644); err != nil {
		t.Fatal(err)
	}

	snap, err := m.Download(context.Background())
	if err != nil || snap.Phase != client.PhaseReady {
		t.Fatalf("resume download: %+v %v", snap, err)
	}
	if g.ranges.Load() == 0 {
		t.Fatalf("resume must fetch the remainder with Range/206")
	}
	final, err := os.ReadFile(filepath.Join(partDir, snap.Release.CheckSum+".pkg"))
	if err != nil || string(final) != string(body) {
		t.Fatalf("resumed package wrong: %v %q", err, final)
	}
}

func TestGitHubE2ETamperedAssetRejected(t *testing.T) {
	g := newE2eGitHub(t, "1.3.0")
	catalogURL := g.serve(t, g.catalog(t))
	m, _ := e2eManager(t, catalogURL, "1.2.0")
	if snap, _ := m.Check(context.Background()); snap.Phase != client.PhaseAvailable {
		t.Fatalf("expected available: %+v", snap)
	}
	// The asset changes after the catalog was generated: the digest check must
	// catch it, exactly like a tampered GitHub asset would.
	g.tamper = func(name string) {
		if strings.HasSuffix(name, ".exe") {
			g.files[name][0] ^= 0xFF
			g.tamper = nil
		}
	}
	snap, err := m.Download(context.Background())
	if err != nil || snap.Phase != client.PhaseError || (snap.ErrorCode != "checksum" && snap.ErrorCode != "size") {
		t.Fatalf("tampered asset must fail verification: %+v %v", snap, err)
	}
}

func TestGitHubE2EAlreadyUpToDate(t *testing.T) {
	g := newE2eGitHub(t, "1.3.0")
	catalogURL := g.serve(t, g.catalog(t))
	m, _ := e2eManager(t, catalogURL, "1.3.0")
	snap, err := m.Check(context.Background())
	if err != nil || snap.Phase != client.PhaseUpToDate || snap.Release != nil {
		t.Fatalf("current version must stay up_to_date: %+v %v", snap, err)
	}
}
