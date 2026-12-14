package web

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// stubPaneGone answers the overlay's liveness question without tmux.
func stubPaneGone(t *testing.T, gone bool) {
	t.Helper()
	orig := menuSessionPaneGone
	menuSessionPaneGone = func(*MenuSession) bool { return gone }
	t.Cleanup(func() { menuSessionPaneGone = orig })
}

// Issue #3603: the web GET overlays the hook file on the status the TUI
// published. A Claude /exit's record says the user quit; once the pane is
// gone the session is stopped, whatever stale status (running, or an error
// from a pass that ran before the background SessionEnd landed) the snapshot
// still holds. A live pane keeps the published status: the hook alone does
// not prove the process ended.
func TestIssue3603_WebOverlayCleanExit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prior session.Status
		gone  bool
		want  session.Status
	}{
		{"stale running, pane gone", session.StatusRunning, true, session.StatusStopped},
		{"error published before the record, pane gone", session.StatusError, true, session.StatusStopped},
		{"pane still alive", session.StatusRunning, false, session.StatusRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			stubPaneGone(t, tc.gone)
			now := time.Now()
			hooks := map[string]*session.HookStatus{
				"sess-exit": {Status: session.HookStatusExited, Event: "SessionEnd", UpdatedAt: now, ReceivedAt: now},
			}
			snap := snapshotWithSession("sess-exit", "claude", tc.prior)
			refreshSnapshotHookStatusesAt(snap, hooks, now)
			if got := snap.Items[0].Session.Status; got != tc.want {
				t.Fatalf("Status = %q, want %q", got, tc.want)
			}
		})
	}
}

// A /clear or /resume SessionEnd says the process meant to go on, not that
// it did: an error the TUI published for the dead pane stays error. With a
// live pane (no error) it is waiting, as before.
func TestIssue3603_WebOverlayConversationSwitchDoesNotHideCrash(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Now()
	hooks := map[string]*session.HookStatus{
		"sess-clear": {Status: "waiting", Event: "SessionEnd", UpdatedAt: now},
	}
	snap := snapshotWithSession("sess-clear", "claude", session.StatusError)
	refreshSnapshotHookStatusesAt(snap, hooks, now)
	if got := snap.Items[0].Session.Status; got != session.StatusError {
		t.Fatalf("crash after /clear: Status = %q, want %q", got, session.StatusError)
	}
	snap = snapshotWithSession("sess-clear", "claude", session.StatusRunning)
	refreshSnapshotHookStatusesAt(snap, hooks, now)
	if got := snap.Items[0].Session.Status; got != session.StatusWaiting {
		t.Fatalf("live pane after /clear: Status = %q, want %q", got, session.StatusWaiting)
	}
}

// The web's own hook-file loader reads the new field back.
func TestIssue3603_DefaultLoadHookStatusesReadsExitDisposition(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for id, body := range map[string]string{
		"inst-exit":  fmt.Sprintf(`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d,"received_at_ns":%d}`, now.Unix(), now.UnixNano()),
		"inst-clear": fmt.Sprintf(`{"status":"dead","exit_disposition":"conversation_switch","event":"SessionEnd","ts":%d}`, now.Unix()),
	} {
		if err := os.WriteFile(filepath.Join(hooksDir, id+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := defaultLoadHookStatuses()
	if hs := got["inst-exit"]; hs == nil || hs.Status != session.HookStatusExited || hs.ReceivedAt.UnixNano() != now.UnixNano() {
		t.Fatalf("clean exit loaded as %+v, want exited with its receipt time", hs)
	}
	if hs := got["inst-clear"]; hs == nil || hs.Status != "waiting" || hs.Event != "SessionEnd" {
		t.Fatalf("/clear loaded as %+v, want waiting from SessionEnd", hs)
	}
}
