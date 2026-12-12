//go:build linux

package ui

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/darkmode/darkmodetest"
)

// The watcher reports the portal's current preference, then follows a
// change the desktop announces with SettingChanged.
func TestThemeWatcher_FollowsLinuxPortal(t *testing.T) {
	portal := darkmodetest.Start(t, 2, true)

	tw := NewThemeWatcher(context.Background())
	if tw == nil {
		t.Fatal("NewThemeWatcher returned nil")
	}
	t.Cleanup(tw.Close)

	next := func(want bool) {
		t.Helper()
		select {
		case got := <-tw.ChangeChannel():
			if got != want {
				t.Fatalf("watcher reported dark=%v, want dark=%v", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("watcher reported nothing within 5s, want dark=%v", want)
		}
	}
	next(false)
	portal.Set(t, 1)
	next(true)
}

// With no session bus available, NewThemeWatcher returns nil without running
// dbus-launch.
func TestThemeWatcher_NoBusDoesNotLaunchOne(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "launched")
	script := "#!/bin/sh\ntouch " + marker + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "dbus-launch"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	if tw := NewThemeWatcher(context.Background()); tw != nil {
		tw.Close()
		t.Fatal("NewThemeWatcher() with no session bus returned non-nil")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("NewThemeWatcher() ran dbus-launch to start a session bus")
	}
}
