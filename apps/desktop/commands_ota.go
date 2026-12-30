package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"

	"github.com/JenicoMadigi/MadigiRouter/ota/client"

	"github.com/QuantumNous/astrlink/desktop/internal/host"
	"github.com/QuantumNous/astrlink/desktop/internal/ota"
)

// registerOTACommands binds the standalone MAR OTA service
// (src/native-host/commands-ota.ts). The service is separate from the MyGo
// app updater in commands_release.go: it speaks the computer-manager OTA API
// and keeps all of its state under <userData>/ota.
func registerOTACommands(h *host.Host) {
	manager := newOTAManager(h)
	h.OnStarted(func() {
		go manager.Run(context.Background())
	})
	mygo.Bind(ota.New(manager))
}

// Defaults of the GitHub OTA backend: the static catalog committed in the
// repository (served by raw.githubusercontent.com, outside the GitHub REST
// API rate limit) lists every published release with its installer URL and
// GitHub's own SHA-256 digest. The legacy otad service address and app key
// are deployment-specific and are not baked into the source: provide them
// through MAR_OTA_SERVER / MAR_OTA_API_KEY or the OTA panel.
const (
	defaultOTACatalogURL = client.DefaultGitHubCatalogURL
	defaultOTAServerURL  = "" // set MAR_OTA_SERVER or configure the OTA panel
	defaultOTAAppID      = "MAR"
	defaultOTAApiKey     = "" // set MAR_OTA_API_KEY or configure the OTA panel
)

// newOTAManager builds the OTA manager once the host has its paths. The
// defaults point at the GitHub catalog; the MAR_OTA_SERVER,
// MAR_OTA_APP_ID and MAR_OTA_API_KEY environment variables seed the otad
// fields of settings.json on first run; afterwards the OTA panel owns them.
func newOTAManager(h *host.Host) *client.Manager {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		log.Printf("astrlink: unable to resolve the OTA data directory: %v", err)
	}
	transport := netproxy.Transport().Clone()
	settings := client.DefaultSettings()
	settings.Backend = client.BackendGitHub
	settings.CatalogURL = defaultOTACatalogURL
	settings.ServerURL = defaultOTAServerURL
	settings.AppID = defaultOTAAppID
	settings.APIKey = defaultOTAApiKey
	if v := strings.TrimSpace(os.Getenv("MAR_OTA_BACKEND")); v != "" {
		settings.Backend = v
	}
	if v := strings.TrimSpace(os.Getenv("MAR_OTA_CATALOG_URL")); v != "" {
		settings.CatalogURL = v
	}
	if v := strings.TrimSpace(os.Getenv("MAR_OTA_SERVER")); v != "" {
		settings.ServerURL = v
	}
	if v := strings.TrimSpace(os.Getenv("MAR_OTA_APP_ID")); v != "" {
		settings.AppID = v
	}
	if v := strings.TrimSpace(os.Getenv("MAR_OTA_API_KEY")); v != "" {
		settings.APIKey = v
	}
	otaDir := filepath.Join(dir, "ota")
	manager := client.NewManager(client.Config{
		AppName:        "MAR",
		CurrentVersion: mygo.App.Version(),
		Platform:       host.PlatformName(),
		Arch:           runtime.GOARCH,
		DataDir:        otaDir,
		Settings:       settings,
		HTTP:           &http.Client{Transport: transport, Timeout: 45 * time.Second},
		DownloadHTTP:   &http.Client{Transport: transport},
		// Only Windows can run the documented installation methods
		// (exe, msi, powershell, bat, inf). Elsewhere the github backend
		// offers the manual method: the installer is downloaded, verified and
		// extracted, and the user runs it (Install still accepts manual).
		InstallSupported: runtime.GOOS == "windows",
		Relaunch:         func() { mygo.App.Relaunch() },
		Publish: func(snapshot client.OTAStatus) {
			if main := h.MainWindow(); main != nil {
				if err := host.OtaStatus.Emit(main, snapshot); err != nil {
					log.Printf("astrlink: unable to publish the OTA state: %v", err)
				}
			}
		},
	})
	migrateLegacyOTASettings(manager, otaDir)
	return manager
}

// migrateLegacyOTASettings switches a settings.json written before the backend
// field existed (it only knew the otad service) to the GitHub backend, once.
// After the migration the file carries the backend field, so an explicit
// choice of otad in the OTA panel is kept.
func migrateLegacyOTASettings(m *client.Manager, dataDir string) {
	raw, err := os.ReadFile(filepath.Join(dataDir, "settings.json"))
	if err != nil {
		return
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return
	}
	if _, ok := fields["backend"]; ok {
		return
	}
	backend := client.BackendGitHub
	if v := strings.TrimSpace(os.Getenv("MAR_OTA_BACKEND")); v != "" {
		backend = v
	}
	patch, _ := json.Marshal(map[string]any{
		"backend":     backend,
		"catalog_url": defaultOTACatalogURL,
	})
	if _, err := m.SaveSettings(context.Background(), patch); err != nil {
		log.Printf("astrlink: unable to migrate the OTA settings to GitHub: %v", err)
	}
}
