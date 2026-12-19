package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Round 3 of the #3603 review: a real crash (nonzero, or unknown with no
// clean-exit evidence of the current launch) never reads stopped.

func crashRecordOf(at time.Time, token string) string {
	return fmt.Sprintf(`{"status":"dead","event":"SessionEnd","ts":%d,"received_at_ns":%d,"launch_token":%q}`,
		at.Unix(), at.UnixNano(), token)
}

func writeExitCodeFileForTest(t *testing.T, id, body string) {
	t.Helper()
	path := filepath.Join(GetHooksDir(), id+HookExitCodeSuffix)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Real-tmux ordering of a restart (instance_restart.go: prepareCommand, then
// RespawnPane). Launch 1 quit cleanly and tmux keeps its dead pane with exit
// 0 (remain-on-exit). The restart builds launch 2's command; before the pane
// is replaced, a status pass in another process samples launch 1's dead pane.
// Launch 2 then crashes and tmux drops the session, so no exit code is left
// to read. Launch 1's exit 0 must not pass for launch 2's: error.
func TestIssue3603_RestartWindowOldPaneExitDoesNotHideNewCrash(t *testing.T) {
	skipIfNoTmuxBinary(t)
	isolatedHomeDir(t)
	i := NewInstance("issue3603-restart-window", t.TempDir())
	i.Tool, i.Status = "claude", StatusRunning
	i.CreatedAt = time.Now().Add(-time.Minute)
	socket := "issue3603-r3-restart"
	name := "agentdeck_" + i.ID
	i.tmuxSession = &tmux.Session{Name: name, SocketName: socket}
	tmuxRun := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
	}
	// Launch 1.
	if _, _, err := i.prepareCommand(i.buildBashExportPrefix(false) + "claude"); err != nil {
		t.Fatal(err)
	}
	tmuxRun("new-session", "-d", "-s", name, "/bin/sh")
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-session", "-t", name).Run() })
	i.commitLaunchToken()
	t1, _ := currentLaunchToken(i.ID)
	tmuxRun("set-option", "-t", name, "remain-on-exit", "on")
	tmuxRun("send-keys", "-t", name, "exit 0", "Enter")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if code, known := i.tmuxSession.PaneDeadExitStatus(); known && code == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("tmux did not retain exit 0")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := i.UpdateStatus(); err != nil {
		t.Fatal(err)
	}
	if got := i.GetStatusThreadSafe(); got != StatusStopped {
		t.Fatalf("launch 1 exit 0: Status = %q, want stopped", got)
	}

	// Restart: launch 2's command is built first.
	launch2, _, err := i.prepareCommand(i.buildBashExportPrefix(false) + "claude")
	if err != nil {
		t.Fatal(err)
	}
	// A status pass in another process before RespawnPane: the pane is
	// still launch 1's, dead with exit 0.
	other := NewInstance("x", t.TempDir())
	other.ID, other.Tool, other.Status = i.ID, "claude", StatusRunning
	other.CreatedAt = i.CreatedAt
	other.tmuxSession = &tmux.Session{Name: name, SocketName: socket}
	if err := other.UpdateStatus(); err != nil {
		t.Fatal(err)
	}

	// RespawnPane replaces the pane; the spawn then stores launch 2's token.
	tmuxRun("respawn-pane", "-k", "-t", name+":", "/bin/sh")
	i.commitLaunchToken()
	t2, _ := currentLaunchToken(i.ID)
	if t2 == "" || t2 == t1 || !strings.Contains(launch2, LaunchTokenEnv+"="+t2) {
		t.Fatalf("restart did not store launch 2's token: t1=%q t2=%q", t1, t2)
	}
	// Launch 2 crashes (its own SessionEnd "dead"), then tmux drops it.
	writeHookFileForTest(t, i.ID, crashRecordOf(time.Now(), t2))
	tmuxRun("kill-session", "-t", name)

	if code, ok := launchExitCode(i.ID); ok {
		t.Errorf("launch 2 inherited launch 1's exit code %d", code)
	}
	if got := TerminalExitVerdict(i.ID, readHookStatusFile(i.ID), 0, false); got != ExitCrash {
		t.Errorf("launch 2 crash: TerminalExitVerdict = %v, want ExitCrash (%v)", got, ExitCrash)
	}
	fresh := absentClaudeRow(t, i.ID, StatusRunning)
	if err := fresh.UpdateStatus(); err != nil {
		t.Fatal(err)
	}
	if got := fresh.GetStatusThreadSafe(); got != StatusError {
		t.Fatalf("launch 2 crashed after a restart of a quit retained pane: Status = %q, want error", got)
	}
}

// The pass samples launch 1's dead pane, and the restart replaces the pane
// and stores launch 2's token while the sample is in flight (the pass drops
// i.mu around it). What the sample saw belongs to launch 1.
func TestIssue3603_SampleThenRotateBindsOldLaunch(t *testing.T) {
	for _, code := range []int{0, 17} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			isolatedHomeDir(t)
			id := fmt.Sprintf("issue3603-sample-rotate-%d", code)
			i := absentClaudeRow(t, id, StatusRunning)
			issueLaunchToken(id) // launch 1
			var t2 string
			i.paneDeadExitStatusForTest = func() (int, bool) {
				t2 = issueLaunchToken(id) // the restart, concurrently
				return code, true         // launch 1's retained pane
			}
			i.mu.Lock()
			i.applyTerminatedPaneStatusOf(nil, &tmux.Session{Name: "agentdeck_" + id, SocketName: "issue3603-none"})
			i.mu.Unlock()
			if got, ok := launchExitCode(id); ok {
				t.Fatalf("launch 1's exit %d was kept as launch 2's (%d)", code, got)
			}
			// Launch 2 crashes with no pane left: error.
			writeHookFileForTest(t, id, crashRecordOf(time.Now(), t2))
			if got := TerminalExitVerdict(id, readHookStatusFile(id), 0, false); got != ExitCrash {
				t.Fatalf("launch 2 crash: verdict = %v, want ExitCrash (%v)", got, ExitCrash)
			}
		})
	}
}

// A restart whose RespawnPane fails leaves the previous process running:
// its token stays current, so its /exit still reads as the clean exit it is
// (review round 3, fable finding 1).
func TestIssue3603_FailedRespawnKeepsRunningLaunchToken(t *testing.T) {
	isolatedHomeDir(t)
	i := NewInstance("issue3603-failed-respawn", t.TempDir())
	i.Tool = "claude"
	if _, _, err := i.prepareCommand(i.buildBashExportPrefix(false) + "claude"); err != nil {
		t.Fatal(err)
	}
	i.commitLaunchToken()
	t1, _ := currentLaunchToken(i.ID)
	// The restart builds launch 2's command, and RespawnPane fails.
	if _, _, err := i.prepareCommand(i.buildBashExportPrefix(false) + "claude"); err != nil {
		t.Fatal(err)
	}
	if got, _ := currentLaunchToken(i.ID); got != t1 {
		t.Fatalf("token stored before the pane was replaced: %q, want the running launch's %q", got, t1)
	}
	writeHookFileForTest(t, i.ID, cleanExitRecordOf(time.Now(), t1))
	if !HookCleanExitOfCurrentLaunch(i.ID, readHookStatusFile(i.ID)) {
		t.Fatal("the still-running launch's /exit does not read as its clean exit")
	}
}

// An exit 0 kept by an earlier build of this PR (it kept every code), or by
// a restart window, never makes a crash read stopped: only nonzero codes
// are kept and taken.
func TestIssue3603_KeptExitZeroIsNotFinal(t *testing.T) {
	isolatedHomeDir(t)
	id := "issue3603-kept-zero"
	token := issueLaunchToken(id)
	writeExitCodeFileForTest(t, id, "0 "+token)
	writeHookFileForTest(t, id, crashRecordOf(time.Now(), token))
	if code, ok := launchExitCode(id); ok {
		t.Fatalf("kept exit code %d taken", code)
	}
	i := absentClaudeRow(t, id, StatusRunning)
	if err := i.UpdateStatus(); err != nil {
		t.Fatal(err)
	}
	if got := i.GetStatusThreadSafe(); got != StatusError {
		t.Fatalf("crash with a kept exit 0 on disk: Status = %q, want error", got)
	}
	// A pass that sees a retained exit 0 keeps nothing on disk.
	if err := os.Remove(launchExitCodePath(id)); err != nil {
		t.Fatal(err)
	}
	pass := absentClaudeRow(t, id, StatusRunning)
	pass.paneDeadExitStatusForTest = func() (int, bool) { return 0, true }
	pass.mu.Lock()
	pass.applyTerminatedPaneStatusOf(nil, &tmux.Session{Name: "agentdeck_" + id, SocketName: "issue3603-none"})
	pass.mu.Unlock()
	if data, err := os.ReadFile(launchExitCodePath(id)); err == nil {
		t.Fatalf("a retained exit 0 was kept on disk: %q", data)
	}
}

// Downgrade, then upgrade: an older binary restarts the session without
// rotating hooks/<id>.launch or removing hooks/<id>.exitcode; that launch
// crashes, and the new binary reads it. Evidence from before the newest
// spawn began is not the current launch's.
func TestIssue3603_OldBinaryRestartLeavesStaleEvidence(t *testing.T) {
	t.Run("kept exit code", func(t *testing.T) {
		isolatedHomeDir(t)
		id := "issue3603-downgrade-code"
		t1 := issueLaunchToken(id)
		writeExitCodeFileForTest(t, id, "0 "+t1)
		old := time.Now().Add(-time.Minute)
		_ = os.Chtimes(launchExitCodePath(id), old, old)
		MarkInstanceSpawnedForTest(id, time.Now().Add(-30*time.Second))
		writeHookFileForTest(t, id, fmt.Sprintf(`{"status":"dead","event":"SessionEnd","ts":%d}`, time.Now().Unix()))
		i := absentClaudeRow(t, id, StatusRunning)
		if err := i.UpdateStatus(); err != nil {
			t.Fatal(err)
		}
		if got := i.GetStatusThreadSafe(); got != StatusError {
			t.Fatalf("crash of an old-binary launch: Status = %q, want error", got)
		}
	})
	t.Run("previous launch's clean exit", func(t *testing.T) {
		isolatedHomeDir(t)
		id := "issue3603-downgrade-record"
		t1 := issueLaunchToken(id)
		writeHookFileForTest(t, id, cleanExitRecordOf(time.Now().Add(-time.Minute), t1))
		MarkInstanceSpawnedForTest(id, time.Now().Add(-30*time.Second))
		i := absentClaudeRow(t, id, StatusRunning)
		if err := i.UpdateStatus(); err != nil {
			t.Fatal(err)
		}
		if got := i.GetStatusThreadSafe(); got != StatusError {
			t.Fatalf("old-binary relaunch crashed before its first hook: Status = %q, want error", got)
		}
		if HookCleanExitOfCurrentLaunch(id, readHookStatusFile(id)) {
			t.Fatal("a clean exit from before the newest spawn passed for the current launch's")
		}
	})
}

// The invariant on every session-package surface: the TUI and daemon
// status pass, the CLI's absent-row verdict, the shared verdict (fleet,
// web) and the fleet clean-exit seam. A crash never reads stopped.
func TestIssue3603_CrashNeverReadsStopped(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, id string)
	}{
		{
			// Claude r3 finding 2: the user's /exit, then the process exits
			// 17; the code was kept by the pass that saw the pane.
			name: "exit 17 after /exit",
			setup: func(t *testing.T, id string) {
				token := issueLaunchToken(id)
				writeHookFileForTest(t, id, cleanExitRecordOf(time.Now(), token))
				writeExitCodeFileForTest(t, id, "17 "+token)
			},
		},
		{
			// The stale exit 0 a restart window used to bind to the new
			// launch, then that launch's crash.
			name: "restart window exit 0, then crash",
			setup: func(t *testing.T, id string) {
				token := issueLaunchToken(id)
				writeExitCodeFileForTest(t, id, "0 "+token)
				writeHookFileForTest(t, id, crashRecordOf(time.Now(), token))
			},
		},
		{
			name: "unknown exit, previous launch's clean exit",
			setup: func(t *testing.T, id string) {
				t1 := issueLaunchToken(id)
				writeHookFileForTest(t, id, cleanExitRecordOf(time.Now(), t1))
				issueLaunchToken(id)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolatedHomeDir(t)
			id := "issue3603-invariant"
			tc.setup(t, id)

			if got := TerminalExitVerdict(id, readHookStatusFile(id), 0, false); got == ExitClean {
				t.Errorf("TerminalExitVerdict = ExitClean")
			}
			row := absentClaudeRow(t, id, StatusRunning)
			if row.HookRecordsCleanExit() {
				t.Errorf("fleet clean-exit seam: HookRecordsCleanExit = true")
			}
			if got := row.ExitVerdict(); got == ExitClean {
				t.Errorf("fleet ExitVerdict = ExitClean")
			}
			if err := row.UpdateStatus(); err != nil {
				t.Fatal(err)
			}
			if got := row.GetStatusThreadSafe(); got == StatusStopped {
				t.Errorf("status pass: Status = stopped")
			}
			// The CLI's verdict for an error row whose session is gone.
			cli := absentClaudeRow(t, id, StatusError)
			cli.classifyAbsentError(cli.tmuxSession)
			if got := cli.GetStatusThreadSafe(); got == StatusStopped {
				t.Errorf("CLI absent-row verdict: Status = stopped")
			}
		})
	}
}
