package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// WUI-1: `agent-deck web` reads `[web] osc52_clipboard` once at start, warns
// on stderr about a value it does not know (as it does for refused
// file_link_roots entries) and serves the browser the mode it will enforce.
func TestWebOSC52ClipboardMode(t *testing.T) {
	for _, tc := range []struct {
		config   string
		want     string
		warnings bool
	}{
		{"", "gesture", false},
		{"[web]\nosc52_clipboard = \"off\"\n", "off", false},
		{"[web]\nosc52_clipboard = \"on\"\n", "on", false},
		{"[web]\nosc52_clipboard = \"gesture\"\n", "gesture", false},
		{"[web]\nosc52_clipboard = \"yes\"\n", "gesture", true},
	} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		configDir := filepath.Join(home, ".config", "agent-deck")
		if err := os.MkdirAll(configDir, 0o755); err != nil {
			t.Fatalf("mkdir config dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(tc.config), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		session.ClearUserConfigCache()
		t.Cleanup(session.ClearUserConfigCache)

		var stderr bytes.Buffer
		got := webOSC52ClipboardMode(&stderr)
		if got != tc.want {
			t.Errorf("config %q: mode = %q, want %q", tc.config, got, tc.want)
		}
		warned := strings.Contains(stderr.String(), "osc52_clipboard")
		if warned != tc.warnings {
			t.Errorf("config %q: stderr = %q, want a warning: %v", tc.config, stderr.String(), tc.warnings)
		}
	}
}
