package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// publishUnderStatusLock writes a hook record the way the hook handler does:
// holding hooks/<id>.lock. It blocks while another holder has the lock.
func publishUnderStatusLock(t *testing.T, id, body string) error {
	dir := GetHooksDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, id+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	return os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o600)
}

// Review round 2 (finding 1): the attach return decides keep-or-remove of the
// hook file under the hook handler's status lock, so the background
// SessionEnd of the /exit typed in the attached pane is never removed. It can
// publish before the check, while the check holds the lock (it then lands
// after the unlink, as a new file), or after the first verdict. Every order
// ends stopped.
func TestIssue3603_AttachReturnClearKeepsRacingCleanExit(t *testing.T) {
	for _, order := range []string{"before the check", "between check and unlink", "after the first verdict"} {
		t.Run(order, func(t *testing.T) {
			isolatedHomeDir(t)
			id := "issue3603-attach-" + strings.ReplaceAll(order, " ", "-")
			i := absentClaudeRow(t, id, StatusWaiting)
			record := cleanExitRecord(time.Now())
			var published chan error
			switch order {
			case "before the check":
				if err := publishUnderStatusLock(t, id, record); err != nil {
					t.Fatal(err)
				}
			case "between check and unlink":
				published = make(chan error, 1)
				clearHookStatusCheckedForTest = func() {
					go func() { published <- publishUnderStatusLock(t, id, record) }()
					// Give the writer time to block on the lock.
					time.Sleep(50 * time.Millisecond)
				}
				t.Cleanup(func() { clearHookStatusCheckedForTest = nil })
			}

			kept := i.ClearHookStatusUnlessCleanExit()
			if order == "before the check" && !kept {
				t.Fatal("the current launch's clean exit was removed")
			}
			if published != nil {
				if err := <-published; err != nil {
					t.Fatal(err)
				}
			}
			i.ForceNextStatusCheck()
			if err := i.UpdateStatus(); err != nil {
				t.Fatal(err)
			}
			if order == "after the first verdict" {
				if got := i.GetStatusThreadSafe(); got != StatusError {
					t.Fatalf("before the record: Status = %q, want error", got)
				}
				if err := publishUnderStatusLock(t, id, record); err != nil {
					t.Fatal(err)
				}
				if hs := readHookStatusFile(id); hs != nil {
					i.UpdateHookStatus(hs)
				}
				if err := i.UpdateStatus(); err != nil {
					t.Fatal(err)
				}
			}
			if got := i.GetStatusThreadSafe(); got != StatusStopped {
				t.Fatalf("/exit published %s: Status = %q, want stopped", order, got)
			}
			if _, err := os.Stat(filepath.Join(GetHooksDir(), id+".json")); err != nil {
				t.Fatalf("clean-exit record gone after the attach return: %v", err)
			}
		})
	}
}

// Any other record is still removed at the attach return (#2436).
func TestIssue3603_AttachReturnClearRemovesOtherRecords(t *testing.T) {
	isolatedHomeDir(t)
	id := "issue3603-attach-running"
	i := absentClaudeRow(t, id, StatusRunning)
	writeHookFileForTest(t, id, fmt.Sprintf(`{"status":"running","event":"UserPromptSubmit","ts":%d}`, time.Now().Unix()))
	if i.ClearHookStatusUnlessCleanExit() {
		t.Fatal("a running record was kept")
	}
	if _, err := os.Stat(filepath.Join(GetHooksDir(), id+".json")); !os.IsNotExist(err) {
		t.Fatalf("running record not removed: %v", err)
	}
}

// Review round 2 (finding 3): a crash record on disk that is newer than the
// in-memory clean exit (the watcher is behind) decides: error, not stopped.
func TestIssue3603_NewerCrashOnDiskOutranksCachedCleanExit(t *testing.T) {
	isolatedHomeDir(t)
	id := "issue3603-newer-crash"
	i := absentClaudeRow(t, id, StatusRunning)
	now := time.Now()
	i.UpdateHookStatus(&HookStatus{Status: HookStatusExited, Event: "SessionEnd", UpdatedAt: now.Add(-2 * time.Second)})
	writeHookFileForTest(t, id, fmt.Sprintf(`{"status":"dead","event":"SessionEnd","ts":%d,"received_at_ns":%d}`, now.Unix(), now.UnixNano()))
	if err := i.UpdateStatus(); err != nil {
		t.Fatal(err)
	}
	if got := i.GetStatusThreadSafe(); got != StatusError {
		t.Fatalf("Status = %q, want error", got)
	}
}

// Review round 2 (finding 4): with remain-on-exit (sandbox sessions) tmux
// keeps the pane of a process that died after /clear or /resume. The
// conversation-switch record must not take the waiting fast path: the dead
// pane is judged by its exit code, which is kept. Real tmux, private socket.
func TestIssue3603_RetainedPaneCrashAfterSwitch(t *testing.T) {
	for _, reason := range []string{"clear", "resume"} {
		t.Run(reason, func(t *testing.T) {
			isolatedHomeDir(t)
			i := NewInstance("issue3603-retained-"+reason, t.TempDir())
			i.Tool, i.Status = "claude", StatusRunning
			i.CreatedAt = time.Now().Add(-time.Minute)
			socket := "issue3603-retained-switch"
			name := "agentdeck_" + i.ID
			i.tmuxSession = &tmux.Session{Name: name, SocketName: socket}
			tmuxRun := func(args ...string) {
				t.Helper()
				if out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("tmux %v: %v: %s", args, err, out)
				}
			}
			tmuxRun("new-session", "-d", "-s", name, "/bin/sh")
			t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-session", "-t", name).Run() })
			tmuxRun("set-option", "-t", name, "remain-on-exit", "on")
			now := time.Now()
			writeHookFileForTest(t, i.ID, fmt.Sprintf(`{"status":"dead","event":"SessionEnd","exit_disposition":"conversation_switch","ts":%d,"received_at_ns":%d}`, now.Unix(), now.UnixNano()))
			ReloadHookStatus(i)
			tmuxRun("send-keys", "-t", name, "exit 17", "Enter")
			deadline := time.Now().Add(5 * time.Second)
			for {
				if code, known := i.tmuxSession.PaneDeadExitStatus(); known && code == 17 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("tmux did not retain exit 17")
				}
				time.Sleep(50 * time.Millisecond)
			}
			if !i.tmuxSession.Exists() {
				t.Fatal("remain-on-exit pane gone")
			}
			if err := i.UpdateStatus(); err != nil {
				t.Fatal(err)
			}
			if got := i.GetStatusThreadSafe(); got != StatusError {
				t.Fatalf("crash after /%s with a retained pane: Status = %q, want error", reason, got)
			}
			if !i.ErrorFromExitCode() {
				t.Fatal("the error was not judged from the retained exit code")
			}
		})
	}
}

// The shared terminal verdict (fleet, web GET): a known exit code first and
// final, then only the current launch's end record.
func TestIssue3603_TerminalExitVerdict(t *testing.T) {
	isolatedHomeDir(t)
	const id = "issue3603-verdict"
	old := issueLaunchToken(id)
	current := issueLaunchToken(id)
	now := time.Now()
	exited := func(tok string) *HookStatus {
		return &HookStatus{Status: HookStatusExited, Event: "SessionEnd", UpdatedAt: now, LaunchToken: tok}
	}
	for _, tc := range []struct {
		name     string
		hs       *HookStatus
		code     int
		haveCode bool
		want     ExitVerdict
	}{
		{"no record", nil, 0, false, ExitUnresolved},
		{"Stop only", &HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: now}, 0, false, ExitUnresolved},
		{"current launch's exit", exited(current), 0, false, ExitClean},
		{"previous launch's exit", exited(old), 0, false, ExitUnresolved},
		{"crash record", &HookStatus{Status: "dead", Event: "SessionEnd", UpdatedAt: now}, 0, false, ExitCrash},
		{"crash after /clear", &HookStatus{Status: "waiting", Event: "SessionEnd", UpdatedAt: now}, 0, false, ExitCrash},
		{"exit 17 beats a clean-exit record", exited(current), 17, true, ExitCrash},
		{"exit 0", nil, 0, true, ExitClean},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TerminalExitVerdict(id, tc.hs, tc.code, tc.haveCode); got != tc.want {
				t.Fatalf("TerminalExitVerdict = %v, want %v", got, tc.want)
			}
		})
	}
}

// The writer side of the launch token: every spawn of a Claude session
// issues a fresh token before the process starts, stores it, and exports it
// to the command; other tools get none.
func TestIssue3603_PrepareCommandIssuesLaunchToken(t *testing.T) {
	isolatedHomeDir(t)
	i := NewInstance("issue3603-prepare", t.TempDir())
	i.Tool = "claude"
	var tokens []string
	for range 2 {
		cmd, _, err := i.prepareCommand(i.buildBashExportPrefix(false) + "claude")
		if err != nil {
			t.Fatal(err)
		}
		i.commitLaunchToken() // the spawn replaced the pane
		tok, ok := currentLaunchToken(i.ID)
		if !ok {
			t.Fatal("no launch token stored")
		}
		if !strings.Contains(cmd, "export "+LaunchTokenEnv+"="+tok+"; ") {
			t.Fatalf("command does not export the stored token: %q", cmd)
		}
		tokens = append(tokens, tok)
	}
	if tokens[0] == tokens[1] {
		t.Fatal("a new spawn reused the previous launch's token")
	}
	// The cross-harness launch puts the id on as an assignment word
	// (agentDeckEnvAssignments): the token goes on the same way.
	cmd, _, err := i.prepareCommand(i.agentDeckEnvAssignments("claude") + "claude")
	if err != nil {
		t.Fatal(err)
	}
	i.commitLaunchToken()
	if tok, ok := currentLaunchToken(i.ID); !ok || !strings.Contains(cmd, LaunchTokenEnv+"="+tok+" AGENTDECK_INSTANCE_ID=") {
		t.Fatalf("assignment-form launch: token %q stored %v, command %q", tok, ok, cmd)
	}
	// A spawn whose command cannot be built keeps the previous launch's
	// token: that process may still be the one running.
	before, _ := currentLaunchToken(i.ID)
	i.SSHHost = "-oProxyCommand=bad"
	if _, _, err := i.prepareCommand(i.buildBashExportPrefix(false) + "claude"); err == nil {
		t.Fatal("prepareCommand accepted an invalid SSH host")
	}
	i.commitLaunchToken() // nothing pending: no-op
	i.SSHHost = ""
	if after, _ := currentLaunchToken(i.ID); after != before {
		t.Fatalf("a failed build rotated the token: %q -> %q", before, after)
	}
	// A launch command without the Claude env exports gets no token, and
	// the previous one is dropped: no record can pass for this launch.
	if cmd, _, err := i.prepareCommand("claude"); err != nil || strings.Contains(cmd, LaunchTokenEnv) {
		t.Fatalf("bare command: %q, %v", cmd, err)
	}
	i.commitLaunchToken()
	if _, ok := currentLaunchToken(i.ID); ok {
		t.Fatal("the previous launch's token survived a spawn that issued none")
	}

	shell := NewInstance("issue3603-prepare-shell", t.TempDir())
	shell.Tool = "codex"
	cmd, _, err = shell.prepareCommand(shell.buildBashExportPrefix(false) + "codex")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmd, LaunchTokenEnv) {
		t.Fatalf("non-Claude command got a launch token: %q", cmd)
	}
}

// Review of round 2 (finding 5, outside the TUI): the exit code tmux kept for
// the current launch's dead pane is kept on disk, so a reader in another
// process (standalone web, CLI, fleet), or this one after tmux dropped the
// pane, still judges by it: a known nonzero exit stays error even with the
// launch's clean-exit record. The next spawn drops it.
func TestIssue3603_KnownExitCodeOutlivesThePane(t *testing.T) {
	isolatedHomeDir(t)
	id := "issue3603-exitcode"
	token := issueLaunchToken(id)
	writeHookFileForTest(t, id, cleanExitRecordOf(time.Now(), token))
	recordLaunchExitCode(id, 17, token)
	if got := TerminalExitVerdict(id, readHookStatusFile(id), 0, false); got != ExitCrash {
		t.Fatalf("verdict with exit 17 kept = %v, want crash", got)
	}
	fresh := absentClaudeRow(t, id, StatusRunning)
	if err := fresh.UpdateStatus(); err != nil {
		t.Fatal(err)
	}
	if got := fresh.GetStatusThreadSafe(); got != StatusError || !fresh.ErrorFromExitCode() {
		t.Fatalf("fresh reader: Status = %q (from exit code %v), want error from the kept exit code", got, fresh.ErrorFromExitCode())
	}
	issueLaunchToken(id) // the next spawn
	if _, ok := launchExitCode(id); ok {
		t.Fatal("the previous launch's exit code survived a new spawn")
	}
}
