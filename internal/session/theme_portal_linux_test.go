//go:build linux

package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/darkmode/darkmodetest"
)

// With theme = "system" and no COLORFGBG, a Linux desktop that prefers light
// (portal color-scheme 2) must resolve to light.
func TestResolveTheme_SystemReadsLinuxPortal(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("HOME", tempDir)
	isolateConfigHomeXDG(t)
	t.Setenv("COLORFGBG", "")
	if err := os.MkdirAll(filepath.Join(tempDir, ".agent-deck"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := SaveUserConfig(&UserConfig{Theme: "system"}); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)

	darkmodetest.Start(t, 2, true)
	if got := ResolveTheme(); got != "light" {
		t.Errorf("ResolveTheme() with the portal preferring light = %q, want %q", got, "light")
	}
}
