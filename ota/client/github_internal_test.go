package client

import (
	"testing"
	"time"
)

func TestCheckIntervalUsesHeartbeatForGitHub(t *testing.T) {
	m := NewManager(Config{CurrentVersion: "1.0.0", DataDir: t.TempDir(), Settings: DefaultSettings()})
	if got := m.checkInterval(); got != 6*time.Hour {
		t.Fatalf("otad interval = %v, want 6h", got)
	}
	s := DefaultSettings()
	s.Backend = BackendGitHub
	s.CatalogURL = "https://example.com/catalog.json"
	m = NewManager(Config{CurrentVersion: "1.0.0", DataDir: t.TempDir(), Settings: s})
	if got := m.checkInterval(); got != 60*time.Second {
		t.Fatalf("github heartbeat interval = %v, want 60s", got)
	}
	s.HeartbeatSeconds = 5
	m = NewManager(Config{CurrentVersion: "1.0.0", DataDir: t.TempDir(), Settings: s})
	if got := m.checkInterval(); got != 5*time.Second {
		t.Fatalf("configured heartbeat interval = %v, want 5s", got)
	}
}
