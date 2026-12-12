package ui

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// writeThemeConfig writes config.toml under the TestMain-isolated HOME and
// drops the cached config so the next InitTheme reads it.
func writeThemeConfig(t *testing.T, body string) {
	t.Helper()
	path, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
}

// TestInitTheme_AppliesConfiguredColorOverrides goes through InitTheme with a
// real [theme_colors.dark] table, so it fails if InitTheme stops applying the
// overrides, stops skipping invalid entries, or stops logging them once
// logging is up.
func TestInitTheme_AppliesConfiguredColorOverrides(t *testing.T) {
	var buf bytes.Buffer
	themeMu.Lock()
	prevLog, prevReady, prevPending := uiLog, themeLogReady, pendingIgnoredThemeColors
	uiLog = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	themeLogReady, pendingIgnoredThemeColors = false, nil // as at startup, before logging.Init
	themeMu.Unlock()
	cfgPath, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	prevCfg, readErr := os.ReadFile(cfgPath)
	t.Cleanup(func() {
		if readErr == nil {
			_ = os.WriteFile(cfgPath, prevCfg, 0o600)
		} else {
			_ = os.Remove(cfgPath)
		}
		session.ClearUserConfigCache()
		InitTheme("dark")
		themeMu.Lock()
		uiLog, themeLogReady, pendingIgnoredThemeColors = prevLog, prevReady, prevPending
		themeMu.Unlock()
	})

	writeThemeConfig(t, "[theme_colors.dark]\ntext = \"#f0f0f0\"\ngreen = \"zzz\"\n")
	InitTheme("dark")

	if ColorText != "#f0f0f0" {
		t.Errorf("ColorText = %q, want the configured #f0f0f0", ColorText)
	}
	if ColorGreen != darkColors.Green {
		t.Errorf("ColorGreen = %q, want built-in %q for an invalid value", ColorGreen, darkColors.Green)
	}
	if got := buf.String(); got != "" {
		t.Errorf("logged before logging was up (startup logs would be lost): %s", got)
	}

	// Logging comes up: the skipped entry is logged exactly once.
	FlushThemeColorWarnings()
	logs := buf.String()
	if strings.Count(logs, "theme_color_ignored") != 1 || !strings.Contains(logs, `"key":"green"`) || !strings.Contains(logs, `"value":"zzz"`) {
		t.Errorf("want one theme_color_ignored for green=zzz after logging is up, got: %s", logs)
	}

	// A later reload logs directly.
	session.ClearUserConfigCache()
	InitTheme("dark")
	if n := strings.Count(buf.String(), "theme_color_ignored"); n != 2 {
		t.Errorf("theme_color_ignored count after reload = %d, want 2", n)
	}

	// A reload without the table restores the built-in color.
	writeThemeConfig(t, "")
	InitTheme("dark")
	if ColorText != darkColors.Text {
		t.Errorf("ColorText = %q after removing the override, want built-in %q", ColorText, darkColors.Text)
	}
}
