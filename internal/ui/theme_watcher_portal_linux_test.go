//go:build linux

package ui

import (
	"context"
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
