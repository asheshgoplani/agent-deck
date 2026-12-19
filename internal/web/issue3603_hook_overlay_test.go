package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// stubPaneGone answers the overlay's liveness question without tmux: the
// tmux session is gone (no exit code left) or alive.
func stubPaneGone(t *testing.T, gone bool) {
	t.Helper()
	orig := menuSessionPaneEnd
	menuSessionPaneEnd = func(*MenuSession) (bool, int, bool) { return gone, 0, false }
	t.Cleanup(func() { menuSessionPaneEnd = orig })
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

// issue3603SessionGET runs the real GET /api/session/<id> route, with the
// production hook-file loader, over a published row.
func issue3603SessionGET(t *testing.T, row *MenuSession) session.Status {
	t.Helper()
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{
		Items: []MenuItem{{Type: MenuItemTypeSession, Session: row}},
	}}
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/api/session/"+row.ID, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", rr.Code, rr.Body.String())
	}
	var resp sessionDetailsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || resp.Session == nil {
		t.Fatalf("decode GET response: %v (%s)", err, rr.Body.String())
	}
	return resp.Session.Status
}

func writeIssue3603HookFile(t *testing.T, id, body string) {
	t.Helper()
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooksDir, id+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Review round 2 (finding 5): sandbox sessions run with remain-on-exit, so
// tmux keeps the dead pane and its exit code. GET reads that code through the
// shared terminal verdict: exit 0 with the user's clean exit is stopped even
// over a stale published error, and exit 17 is an error that stays one, also
// after tmux drops the pane, because the published error says it came from a
// known exit code. Real tmux on a private socket.
func TestIssue3603_WebGETRetainedPaneExitCode(t *testing.T) {
	for _, code := range []int{0, 17} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			id := fmt.Sprintf("issue3603-web-retained-%d", code)
			socket := "issue3603-web-retained"
			tmuxRun := func(args ...string) {
				t.Helper()
				if out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("tmux %v: %v: %s", args, err, out)
				}
			}
			tmuxRun("new-session", "-d", "-s", id, "/bin/sh")
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-session", "-t", id).Run() })
			tmuxRun("set-option", "-t", id, "remain-on-exit", "on")
			tmuxRun("send-keys", "-t", id, fmt.Sprintf("exit %d", code), "Enter")
			sess := &tmux.Session{Name: id, SocketName: socket}
			deadline := time.Now().Add(5 * time.Second)
			for {
				if got, known := sess.PaneDeadExitStatus(); known && got == code {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("tmux did not retain exit %d", code)
				}
				time.Sleep(50 * time.Millisecond)
			}
			now := time.Now()
			writeIssue3603HookFile(t, id, fmt.Sprintf(`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d,"received_at_ns":%d}`, now.Unix(), now.UnixNano()))

			row := &MenuSession{ID: id, Tool: "claude", Status: session.StatusError, TmuxSession: id, TmuxSocketName: socket}
			if code == 0 {
				if got := issue3603SessionGET(t, row); got != session.StatusStopped {
					t.Fatalf("retained exit 0 after /exit: GET status = %q, want stopped", got)
				}
				return
			}
			if got := issue3603SessionGET(t, row); got != session.StatusError {
				t.Fatalf("retained exit 17: GET status = %q, want error", got)
			}
			// The TUI judged the retained pane from its exit code and
			// published that; tmux may then drop the pane.
			row.ErrorFromExitCode = true
			tmuxRun("kill-session", "-t", id)
			if got := issue3603SessionGET(t, row); got != session.StatusError {
				t.Fatalf("exit 17 after the pane is gone: GET status = %q, want error", got)
			}
		})
	}
}

// The clean exit is read through the canonical reader: a record from another
// hook generation, or from an earlier launch, is not this launch's exit and
// leaves a published error alone; the current launch's reopens it.
func TestIssue3603_WebGETCleanExitBoundToLaunch(t *testing.T) {
	stubPaneGone(t, true)
	now := time.Now()
	body := func(extra string) string {
		return fmt.Sprintf(`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d,"received_at_ns":%d%s}`, now.Unix(), now.UnixNano(), extra)
	}
	t.Run("other generation", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		id := "issue3603-web-other-gen"
		writeIssue3603HookFile(t, id+".generation", `{"generation":"current"}`)
		writeIssue3603HookFile(t, id, body(`,"hook_generation":"previous"`))
		if got := issue3603SessionGET(t, &MenuSession{ID: id, Tool: "claude", Status: session.StatusError, TmuxSession: id}); got != session.StatusError {
			t.Fatalf("other generation's exit: GET status = %q, want error", got)
		}
	})
	t.Run("earlier launch", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		id := "issue3603-web-old-launch"
		old := session.IssueLaunchTokenForTest(id)
		session.IssueLaunchTokenForTest(id)
		writeIssue3603HookFile(t, id, body(`,"launch_token":"`+old+`"`))
		if got := issue3603SessionGET(t, &MenuSession{ID: id, Tool: "claude", Status: session.StatusError, TmuxSession: id}); got != session.StatusError {
			t.Fatalf("earlier launch's exit: GET status = %q, want error", got)
		}
	})
	t.Run("current launch", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		id := "issue3603-web-current-launch"
		current := session.IssueLaunchTokenForTest(id)
		writeIssue3603HookFile(t, id, body(`,"launch_token":"`+current+`"`))
		if got := issue3603SessionGET(t, &MenuSession{ID: id, Tool: "claude", Status: session.StatusError, TmuxSession: id}); got != session.StatusStopped {
			t.Fatalf("current launch's exit: GET status = %q, want stopped", got)
		}
	})
}
