package web

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3603, review round 3 (claude finding 2): the user's /exit, then the
// process exits 17 and tmux keeps the pane. A GET is the only reader that
// sees the code, and no status pass publishes it (ErrorFromExitCode unset).
// tmux then drops the pane: the next GET still reads error, because the GET
// kept the code for the launch as the status pass does.
func TestIssue3603_WebGETKeepsNonzeroExitCode(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	id := "issue3603-web-keeps-17"
	socket := "issue3603-web-keeps"
	tmuxRun := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
	}
	tmuxRun("new-session", "-d", "-s", id, "/bin/sh")
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-session", "-t", id).Run() })
	tmuxRun("set-option", "-t", id, "remain-on-exit", "on")
	tmuxRun("send-keys", "-t", id, "exit 17", "Enter")
	sess := &tmux.Session{Name: id, SocketName: socket}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got, known := sess.PaneDeadExitStatus(); known && got == 17 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("tmux did not retain exit 17")
		}
		time.Sleep(50 * time.Millisecond)
	}
	token := session.IssueLaunchTokenForTest(id)
	now := time.Now()
	writeIssue3603HookFile(t, id, fmt.Sprintf(`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d,"received_at_ns":%d,"launch_token":%q}`,
		now.Unix(), now.UnixNano(), token))

	row := &MenuSession{ID: id, Tool: "claude", Status: session.StatusError, TmuxSession: id, TmuxSocketName: socket}
	if got := issue3603SessionGET(t, row); got != session.StatusError {
		t.Fatalf("retained exit 17 after /exit: GET status = %q, want error", got)
	}
	tmuxRun("kill-session", "-t", id)
	if got := issue3603SessionGET(t, row); got != session.StatusError {
		t.Fatalf("exit 17 after /exit, pane gone: GET status = %q, want error", got)
	}
}

// A restart window used to bind launch 1's exit 0 to launch 2; launch 2 then
// crashed with no pane left. An exit 0 on disk is never final: the GET
// keeps the published error.
func TestIssue3603_WebGETKeptExitZeroDoesNotHideCrash(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubPaneGone(t, true)
	id := "issue3603-web-kept-zero"
	token := session.IssueLaunchTokenForTest(id)
	writeIssue3603File(t, id+session.HookExitCodeSuffix, "0 "+token)
	now := time.Now()
	writeIssue3603HookFile(t, id, fmt.Sprintf(`{"status":"waiting","exit_disposition":"exited","event":"SessionEnd","ts":%d,"received_at_ns":%d}`,
		now.Unix(), now.UnixNano()))
	if got := issue3603SessionGET(t, &MenuSession{ID: id, Tool: "claude", Status: session.StatusError, TmuxSession: id}); got != session.StatusError {
		t.Fatalf("kept exit 0 with a tokenless exit record: GET status = %q, want error", got)
	}
}

func writeIssue3603File(t *testing.T, name, body string) {
	t.Helper()
	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooksDir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
