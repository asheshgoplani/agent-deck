package ui

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// requestUpdateCheck itself asks the gate, so a check started after an
// install (handleUpdateInstallFinished, handleUnattendedInstallFinished)
// does not run with check_enabled = false either.
func TestRequestUpdateCheck_CheckDisabledAfterInstall(t *testing.T) {
	for _, tc := range []struct {
		name      string
		enabled   bool
		wantCheck bool
	}{
		{"check_enabled = false", false, false},
		{"check_enabled = true", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubUpdateSettings(t, session.UpdateSettings{CheckEnabled: boolPtr(tc.enabled)})
			h := newInstallTestHome(t)
			h.handleUpdateInstallFinished(updateInstallFinishedMsg{})
			if h.updateCheckInFlight != tc.wantCheck {
				t.Fatalf("after the explicit install: check started=%v, want %v", h.updateCheckInFlight, tc.wantCheck)
			}

			h = newInstallTestHome(t)
			h.handleUnattendedInstallFinished(unattendedInstallFinishedMsg{version: "1.16.1"})
			if h.updateCheckInFlight != tc.wantCheck {
				t.Fatalf("after the unattended install: check started=%v, want %v", h.updateCheckInFlight, tc.wantCheck)
			}
		})
	}
}

// writeUnreadableConfig points HOME at a temp dir whose config.toml holds
// check_enabled = false but does not parse, and makes the TUI read it.
func writeUnreadableConfig(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "[updates]\ncheck_enabled = false\n\n[ui]\nbroken = = 1\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	prev := loadUpdateSettings
	loadUpdateSettings = session.GetUpdateSettings
	t.Cleanup(func() { loadUpdateSettings = prev })
}

// The startup What's new fetch asks the shared gate, so an unreadable
// config.toml (which may say check_enabled = false) skips it too.
func TestWhatsNewStartup_UnreadableConfigSkips(t *testing.T) {
	f := newWhatsNewFakes(t, "1.16.36", fixedReport())
	h := newWhatsNewTestHome(t, f, "1.16.37")
	writeUnreadableConfig(t)
	startUp(t, h, f)
	if f.fetchCalls != 0 || h.whatsNewDialog.IsVisible() {
		t.Fatalf("unreadable config.toml: fetched %d times, visible %v; want no startup fetch", f.fetchCalls, h.whatsNewDialog.IsVisible())
	}
}
