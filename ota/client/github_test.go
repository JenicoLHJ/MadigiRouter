package client_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JenicoMadigi/MadigiRouter/ota/client"
)

// newGitHubCatalogServer serves a static catalog at /catalog.json and the
// package bytes at /asset.
func newGitHubCatalogServer(t *testing.T, body []byte, catalog func(baseURL string) client.GitHubCatalog) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var polls atomic.Int32
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/catalog.json":
			polls.Add(1)
			_ = json.NewEncoder(w).Encode(catalog(ts.URL))
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts, &polls
}

func githubRelease(version, baseURL string, body []byte, platforms ...string) client.GitHubRelease {
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	asset := func(name string, method, kind string) client.GitHubPlatform {
		p := client.GitHubPlatform{Asset: name, URL: baseURL + "/assets/" + name, SHA256: digest, Size: int64(len(body)), InstallationMethod: method, Kind: kind}
		if method == "exe" {
			p.CommandArgs = "/S"
		}
		return p
	}
	all := map[string]client.GitHubPlatform{
		"windows-x64":   asset("mar-setup-"+version+"-amd64.exe", "exe", "exe"),
		"macos-x64":     asset("mar-"+version+"-amd64.dmg", "manual", "dmg"),
		"linux-x64-deb": asset("mar_"+version+"_amd64.deb", "manual", "deb"),
	}
	picked := map[string]client.GitHubPlatform{}
	for _, key := range platforms {
		if p, ok := all[key]; ok {
			picked[key] = p
		}
	}
	return client.GitHubRelease{
		Version:     version,
		Tag:         "v" + version,
		PublishedAt: "2026-12-30T00:00:00Z",
		NotesURL:    "https://github.com/JenicoMadigi/MadigiRouter/releases/tag/v" + version,
		Platforms:   picked,
	}
}

func githubManager(t *testing.T, goos, goarch string, installSupported bool, runner client.Runner) (*client.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := client.Config{
		AppName:           "MAR",
		CurrentVersion:    "1.1.1",
		Platform:          goos,
		Arch:              goarch,
		DataDir:           dir,
		Identity:          client.Identity{SystemManufacturer: "LENOVO", SystemModel: "82XX"},
		Settings:          client.DefaultSettings(),
		InstallSupported:  installSupported,
		Relaunch:          func() {},
		AutoCheckInterval: time.Hour,
		FirstCheckDelay:   time.Hour,
	}
	if runner != nil {
		cfg.Runner = runner
	}
	return client.NewManager(cfg), dir
}

func saveGitHubSettings(t *testing.T, m *client.Manager, catalogURL string, autoDownload bool) {
	t.Helper()
	patch, _ := json.Marshal(map[string]any{
		"backend":       "github",
		"catalog_url":   catalogURL,
		"auto_check":    true,
		"auto_download": autoDownload,
	})
	if _, err := m.SaveSettings(context.Background(), patch); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
}

func TestGitHubBackendCheckDownloadInstall(t *testing.T) {
	body := []byte("MAR GitHub installer 1.2.0")
	var mu sync.Mutex
	var plans []client.InstallPlan
	ts, polls := newGitHubCatalogServer(t, body, func(base string) client.GitHubCatalog {
		return client.GitHubCatalog{
			SchemaVersion: 1, Latest: "1.2.0",
			Releases: []client.GitHubRelease{githubRelease("1.2.0", base, body, "windows-x64", "macos-x64", "linux-x64-deb")},
		}
	})
	m, dir := githubManager(t, "windows", "amd64", true, func(_ context.Context, plan client.InstallPlan, logPath string) (int, error) {
		mu.Lock()
		plans = append(plans, plan)
		mu.Unlock()
		return 0, nil
	})
	saveGitHubSettings(t, m, ts.URL+"/catalog.json", false)

	snap, err := m.Check(context.Background())
	if err != nil || snap.Phase != client.PhaseAvailable {
		t.Fatalf("check: %+v %v", snap, err)
	}
	if polls.Load() != 1 {
		t.Fatalf("catalog polled %d times, want 1", polls.Load())
	}
	if snap.Release == nil || snap.Release.Version != "1.2.0" || snap.Release.CommandArgs != "/S" || snap.Release.InstallationMethod != "exe" {
		t.Fatalf("unexpected release: %+v", snap.Release)
	}
	if snap.Release.CheckSum != hex.EncodeToString(sha256Sum(body)) || snap.Release.FileSize != int64(len(body)) || snap.Release.FileURL != ts.URL+"/assets/mar-setup-1.2.0-amd64.exe" {
		t.Fatalf("release integrity fields wrong: %+v", snap.Release)
	}
	if snap.Release.Date != "2026-12-30" {
		t.Fatalf("release date %q, want 2026-12-30", snap.Release.Date)
	}
	if snap.Settings.Backend != "github" || snap.Settings.CatalogURL != ts.URL+"/catalog.json" || snap.Settings.HeartbeatSeconds != 60 {
		t.Fatalf("github settings not exposed: %+v", snap.Settings)
	}
	if snap.LastHeartbeatAt == nil || snap.LastCheckedAt == nil {
		t.Fatalf("the catalog poll must move last_checked_at and last_heartbeat_at: %+v", snap)
	}

	snap, err = m.Download(context.Background())
	if err != nil || snap.Phase != client.PhaseReady || snap.DownloadedBytes != snap.Release.FileSize {
		t.Fatalf("download: %+v %v", snap, err)
	}
	cached, err := os.ReadFile(filepath.Join(dir, "downloads", snap.Release.CheckSum+".pkg"))
	if err != nil || string(cached) != string(body) {
		t.Fatalf("cached package wrong: %v", err)
	}

	if _, err := m.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	snap = waitPhase(t, m, client.PhaseInstalled, 5*time.Second)
	if snap.LastReport == nil || !snap.LastReport.Delivered || !snap.LastReport.Result || snap.LastReport.Version != "1.2.0" {
		t.Fatalf("github outcome not recorded: %+v", snap.LastReport)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(plans) != 1 || plans[0].Method != "exe" || len(plans[0].Args) != 1 || plans[0].Args[0] != "/S" {
		t.Fatalf("unexpected install plan: %+v", plans)
	}
}

func TestGitHubBackendPlatformSelection(t *testing.T) {
	body := []byte("MAR GitHub installer 1.2.0")
	ts, _ := newGitHubCatalogServer(t, body, func(base string) client.GitHubCatalog {
		return client.GitHubCatalog{
			SchemaVersion: 1, Latest: "1.2.0",
			Releases: []client.GitHubRelease{githubRelease("1.2.0", base, body, "windows-x64", "macos-x64", "linux-x64-deb")},
		}
	})
	cases := []struct {
		goos, goarch string
		want         string
		phase        string
		method       string
	}{
		{"windows", "amd64", "1.2.0", client.PhaseAvailable, "exe"},
		{"darwin", "amd64", "1.2.0", client.PhaseAvailable, "manual"},
		{"linux", "amd64", "1.2.0", client.PhaseAvailable, "manual"},
		// No arm64 asset in this catalog: the installation stays up to date.
		{"darwin", "arm64", "", client.PhaseUpToDate, ""},
	}
	for _, tc := range cases {
		m, _ := githubManager(t, tc.goos, tc.goarch, false, nil)
		saveGitHubSettings(t, m, ts.URL+"/catalog.json", false)
		snap, err := m.Check(context.Background())
		if err != nil || snap.Phase != tc.phase {
			t.Fatalf("%s/%s: %+v %v", tc.goos, tc.goarch, snap, err)
		}
		if tc.want != "" {
			if snap.Release == nil || snap.Release.Version != tc.want || snap.Release.InstallationMethod != tc.method {
				t.Fatalf("%s/%s: release %+v", tc.goos, tc.goarch, snap.Release)
			}
		}
	}
}

func TestGitHubBackendUpToDate(t *testing.T) {
	body := []byte("MAR GitHub installer 1.1.1")
	ts, _ := newGitHubCatalogServer(t, body, func(base string) client.GitHubCatalog {
		return client.GitHubCatalog{
			SchemaVersion: 1, Latest: "1.1.1",
			Releases: []client.GitHubRelease{githubRelease("1.1.1", base, body, "windows-x64")},
		}
	})
	m, _ := githubManager(t, "windows", "amd64", true, nil)
	saveGitHubSettings(t, m, ts.URL+"/catalog.json", false)
	snap, err := m.Check(context.Background())
	if err != nil || snap.Phase != client.PhaseUpToDate || snap.Release != nil {
		t.Fatalf("same version must be up_to_date: %+v %v", snap, err)
	}
}

func TestGitHubBackendInvalidNewerPackageBlocks(t *testing.T) {
	body := []byte("MAR GitHub installer 1.3.0")
	ts, _ := newGitHubCatalogServer(t, body, func(base string) client.GitHubCatalog {
		rel := githubRelease("1.3.0", base, body, "windows-x64")
		broken := rel.Platforms["windows-x64"]
		broken.SHA256 = "not-a-digest"
		rel.Platforms["windows-x64"] = broken
		return client.GitHubCatalog{SchemaVersion: 1, Latest: "1.3.0", Releases: []client.GitHubRelease{rel}}
	})
	m, _ := githubManager(t, "windows", "amd64", true, nil)
	saveGitHubSettings(t, m, ts.URL+"/catalog.json", false)
	snap, err := m.Check(context.Background())
	if err != nil || snap.Phase != client.PhaseError || snap.ErrorCode != "invalid_package" {
		t.Fatalf("invalid newer package must block: %+v %v", snap, err)
	}
}

func TestGitHubBackendUnreachableCatalog(t *testing.T) {
	ts, _ := newGitHubCatalogServer(t, nil, func(string) client.GitHubCatalog { return client.GitHubCatalog{} })
	catalogURL := ts.URL + "/catalog.json"
	ts.Close()
	m, _ := githubManager(t, "windows", "amd64", true, nil)
	saveGitHubSettings(t, m, catalogURL, false)
	snap, err := m.Check(context.Background())
	if err != nil || snap.Phase != client.PhaseError || snap.ErrorCode != "network" {
		t.Fatalf("unreachable catalog must fail as network: %+v %v", snap, err)
	}
}

func TestGitHubBackendManualOnUnsupportedPlatform(t *testing.T) {
	body := []byte("MAR GitHub dmg 1.2.0")
	ts, _ := newGitHubCatalogServer(t, body, func(base string) client.GitHubCatalog {
		return client.GitHubCatalog{
			SchemaVersion: 1, Latest: "1.2.0",
			Releases: []client.GitHubRelease{githubRelease("1.2.0", base, body, "macos-x64")},
		}
	})
	m, _ := githubManager(t, "darwin", "amd64", false, nil)
	saveGitHubSettings(t, m, ts.URL+"/catalog.json", false)
	if snap, _ := m.Check(context.Background()); snap.Phase != client.PhaseAvailable {
		t.Fatalf("expected available: %+v", snap)
	}
	if snap, _ := m.Download(context.Background()); snap.Phase != client.PhaseReady {
		t.Fatalf("expected ready: %+v", snap)
	}
	if _, err := m.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	snap := waitPhase(t, m, client.PhaseError, 5*time.Second)
	if snap.ErrorCode != "manual" || !strings.Contains(snap.ErrorDetail, "manual installation required") || !strings.Contains(snap.ErrorDetail, "1.2.0") {
		t.Fatalf("manual package must be extracted and explained: %+v", snap)
	}
}

func TestGitHubBackendSettingsValidation(t *testing.T) {
	m, _ := githubManager(t, "windows", "amd64", true, nil)
	if _, err := m.SaveSettings(context.Background(), json.RawMessage(`{"backend":"bogus"}`)); err == nil {
		t.Fatalf("unknown backend must be rejected")
	}
	if _, err := m.SaveSettings(context.Background(), json.RawMessage(`{"backend":"github","catalog_url":"ftp://x/catalog.json"}`)); err == nil {
		t.Fatalf("non-http catalog url must be rejected")
	}
	if _, err := m.SaveSettings(context.Background(), json.RawMessage(`{"heartbeat_seconds":-5}`)); err == nil {
		t.Fatalf("negative heartbeat_seconds must be rejected")
	}
	zero, err := m.SaveSettings(context.Background(), json.RawMessage(`{"heartbeat_seconds":0}`))
	if err != nil || zero.Settings.HeartbeatSeconds != 60 {
		t.Fatalf("zero heartbeat_seconds must fall back to 60: %+v %v", zero.Settings, err)
	}
	snap, err := m.SaveSettings(context.Background(), json.RawMessage(`{"backend":"github"}`))
	if err != nil {
		t.Fatalf("switch to github: %v", err)
	}
	if snap.Configured || snap.Phase != client.PhaseUnconfigured {
		t.Fatalf("github without catalog url must be unconfigured: %+v", snap)
	}
	check, _ := m.Check(context.Background())
	if check.Phase != client.PhaseUnconfigured {
		t.Fatalf("check without catalog url: %+v", check)
	}
}

func TestGitHubBackendHeartbeatScheduler(t *testing.T) {
	body := []byte("MAR GitHub installer 1.2.0")
	ts, polls := newGitHubCatalogServer(t, body, func(base string) client.GitHubCatalog {
		return client.GitHubCatalog{
			SchemaVersion: 1, Latest: "1.2.0",
			Releases: []client.GitHubRelease{githubRelease("1.2.0", base, body, "windows-x64")},
		}
	})
	m, _ := githubManager(t, "windows", "amd64", true, nil)
	saveGitHubSettings(t, m, ts.URL+"/catalog.json", false)
	// Speed the first poll up; the heartbeat interval itself is 1s so the
	// test observes several polls inside the timeout.
	if _, err := m.SaveSettings(context.Background(), json.RawMessage(`{"heartbeat_seconds":1}`)); err != nil {
		t.Fatalf("set heartbeat: %v", err)
	}
	// FirstCheckDelay is one hour in githubManager; a Wake (from SaveSettings)
	// resets the timer and starts a cycle immediately.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		m.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for polls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if polls.Load() < 3 {
		t.Fatalf("heartbeat scheduler polled %d times in 5s, want at least 3 at a 1s interval", polls.Load())
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Run did not return after cancel")
	}
}

func sha256Sum(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

func TestCommittedCatalogSelectsLatest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "catalog", "catalog.json"))
	if err != nil {
		t.Skipf("catalog not present: %v", err)
	}
	var cat client.GitHubCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		t.Fatalf("catalog JSON invalid: %v", err)
	}
	if cat.Latest == "" || len(cat.Releases) == 0 {
		t.Fatalf("catalog is empty: %+v", cat)
	}
	for _, tc := range []struct{ goos, goarch string }{
		{"windows", "amd64"},
		{"darwin", "amd64"},
		{"linux", "amd64"},
	} {
		rel, err := client.SelectGitHubRelease(cat, "0.0.1", tc.goos, tc.goarch)
		if err != nil || rel == nil || rel.Version != cat.Latest {
			t.Fatalf("%s/%s: %+v %v", tc.goos, tc.goarch, rel, err)
		}
		if rel.FileSize <= 0 || len(rel.CheckSum) != 64 || !strings.HasPrefix(rel.FileURL, "https://github.com/") {
			t.Fatalf("%s/%s: release fields wrong: %+v", tc.goos, tc.goarch, rel)
		}
	}
}
