package sessionstatus

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3603: Derive maps a clean-exit hook through the shared terminal
// verdict once the process has ended: a retained pane's exit code first, then
// the record if it is this launch's. Without a liveness verdict, or with a
// live pane, the prior status stands. A /clear or /resume SessionEnd never
// hides an error, and an error judged from a known exit code is final.
func TestDerive_Issue3603ExitedAndConversationSwitch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const id = "issue3603-derive"
	now := time.Now()
	exited := &session.HookStatus{Status: session.HookStatusExited, Event: "SessionEnd", UpdatedAt: now, ReceivedAt: now}
	clear := &session.HookStatus{Status: "waiting", Event: "SessionEnd", UpdatedAt: now}
	type paneEnd func() (bool, int, bool)
	gone := paneEnd(func() (bool, int, bool) { return true, 0, false })
	alive := paneEnd(func() (bool, int, bool) { return false, 0, false })
	retained := func(code int) paneEnd { return func() (bool, int, bool) { return true, code, true } }
	for _, tc := range []struct {
		name         string
		prior        session.Status
		fromExitCode bool
		hook         *session.HookStatus
		paneEnd      paneEnd
		want         session.Status
	}{
		{"exited, pane gone", session.StatusRunning, false, exited, gone, session.StatusStopped},
		{"exited, error before the record, pane gone", session.StatusError, false, exited, gone, session.StatusStopped},
		{"exited, pane alive", session.StatusWaiting, false, exited, alive, session.StatusWaiting},
		{"exited, no liveness verdict", session.StatusRunning, false, exited, nil, session.StatusRunning},
		{"exited, retained pane exit 0 after a stale error", session.StatusError, false, exited, retained(0), session.StatusStopped},
		{"exited, retained pane exit 17", session.StatusError, false, exited, retained(17), session.StatusError},
		{"exited, retained pane exit 17 over a stale running", session.StatusRunning, false, exited, retained(17), session.StatusError},
		{"exited, pane gone after an error from a known exit code", session.StatusError, true, exited, gone, session.StatusError},
		{"clear after an error", session.StatusError, false, clear, gone, session.StatusError},
		{"clear on a live pane", session.StatusRunning, false, clear, alive, session.StatusWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Derive(Input{Tool: "claude", PriorStatus: tc.prior, Hook: tc.hook, Now: now,
				AllowStaleWaiting: true, InstanceID: id, PaneEnd: tc.paneEnd, PriorErrorFromExitCode: tc.fromExitCode})
			if got.Status != tc.want {
				t.Fatalf("Derive = %q, want %q", got.Status, tc.want)
			}
		})
	}
}

// A clean exit counts only for the launch that wrote it (launch token): one
// from an earlier launch leaves an error standing, and the current launch's
// reopens an unresolved one.
func TestDerive_Issue3603ExitedBoundToLaunch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const id = "issue3603-derive-launch"
	old := session.IssueLaunchTokenForTest(id)
	current := session.IssueLaunchTokenForTest(id)
	now := time.Now()
	gone := func() (bool, int, bool) { return true, 0, false }
	for _, tc := range []struct {
		name  string
		token string
		want  session.Status
	}{
		{"earlier launch's exit", old, session.StatusError},
		{"record without a launch", "", session.StatusError},
		{"current launch's exit", current, session.StatusStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hook := &session.HookStatus{Status: session.HookStatusExited, Event: "SessionEnd", UpdatedAt: now, LaunchToken: tc.token}
			got := Derive(Input{Tool: "claude", PriorStatus: session.StatusError, Hook: hook, Now: now,
				AllowStaleWaiting: true, InstanceID: id, PaneEnd: gone})
			if got.Status != tc.want {
				t.Fatalf("Derive = %q, want %q", got.Status, tc.want)
			}
		})
	}
}
