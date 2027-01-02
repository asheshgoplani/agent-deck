package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// #3823: `agent-deck session ack <id|title>` marks a waiting session seen
// without attaching. It applies the rule `session attach` applies before it
// shows a session, through the same write: only a waiting session turns
// seen, and a turn that ends after the visit time stays unseen. The tests
// drive the built binary against a live, inert tmux pane, so nothing here
// attaches.

// ackJSON runs `session ack --json` and returns the decoded answer.
func ackJSON(t *testing.T, home, id string) (answer struct {
	Success      bool   `json:"success"`
	SessionID    string `json:"session_id"`
	Acknowledged bool   `json:"acknowledged"`
	Status       string `json:"status"`
}, exitCode int) {
	t.Helper()
	stdout, stderr, code := runAgentDeck(t, home, "session", "ack", "--json", id)
	if err := json.Unmarshal([]byte(stdout), &answer); err != nil {
		t.Fatalf("session ack --json: not JSON: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	return answer, code
}

// A waiting session turns seen and the command says it did.
func TestSessionAck_MarksWaitingSessionSeen(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("before ack: list --json status = %q, want waiting", got)
	}

	answer, code := ackJSON(t, home, id)

	if code != 0 || !answer.Success || !answer.Acknowledged || answer.SessionID != id || answer.Status != "idle" {
		t.Fatalf("ack answer = %+v exit %d, want success, acknowledged, idle, session %q", answer, code, id)
	}
	if got := listJSONStatus(t, home, id); got != "idle" {
		t.Fatalf("after ack: list --json status = %q, want idle", got)
	}
}

// A turn that ends after the command takes the visit time is a turn the user
// has not seen. The hook here is stamped a few seconds ahead, so it is newer
// than the visit time: the visit is recorded and the session stays waiting.
func TestSessionAck_StopAfterVisitTimeStaysWaiting(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, -5*time.Second)

	answer, code := ackJSON(t, home, id)

	if code != 0 || !answer.Success {
		t.Fatalf("ack answer = %+v exit %d, want success", answer, code)
	}
	if !answer.Acknowledged || answer.Status != "waiting" {
		t.Fatalf("ack answer = %+v, want the visit recorded (acknowledged) and the session still waiting", answer)
	}
	rows, err := openSubprocessDB(t, home).ReadAllStatuses()
	if err != nil {
		t.Fatal(err)
	}
	if !rows[id].Acknowledged {
		t.Fatal("after ack: state.db has no visit: session ack did not record it")
	}
	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("after ack: list --json status = %q, want waiting: a Stop newer than the visit was treated as seen", got)
	}
}

// A session that is not waiting is left as it is, and the command says it
// did nothing. Running, starting, idle and stopped are the rows the rule
// leaves alone.
func TestSessionAck_LeavesOtherStatusesUnchanged(t *testing.T) {
	runningHook := func(t *testing.T, home, id string) {
		t.Helper()
		hook, _ := json.Marshal(map[string]any{"status": "running", "event": "UserPromptSubmit", "cwd": filepath.Join(home, "project"), "ts": time.Now().Unix()})
		if err := os.WriteFile(filepath.Join(session.GetHooksDir(), id+".json"), hook, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A stopped session is one whose pane is gone after a clean Stop (the hook
	// the fixture leaves says waiting), so the fixture removes the pane.
	paneGone := func(t *testing.T, home, id string) {
		t.Helper()
		var socket, name string
		if err := openSubprocessDB(t, home).DB().QueryRow(
			`SELECT tmux_socket_name, tmux_session FROM instances WHERE id = ?`, id).Scan(&socket, &name); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("tmux", "-L", socket, "kill-session", "-t", name).CombinedOutput(); err != nil {
			t.Fatalf("tmux kill-session: %v %s", err, out)
		}
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, home, id string)
		want  string
	}{
		{"running", func(t *testing.T, home, id string) {
			setStoredStatus(t, home, id, session.StatusRunning)
			runningHook(t, home, id)
		}, "running"},
		{"starting-but-now-running", func(t *testing.T, home, id string) {
			setStoredStatus(t, home, id, session.StatusStarting)
			runningHook(t, home, id)
		}, "running"},
		// Seen already and no newer Stop: the visit stays, the status is idle.
		{"idle", func(t *testing.T, home, id string) {}, "idle"},
		{"stopped", paneGone, "stopped"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			visit := noVisit
			if tc.name == "idle" {
				visit = time.Minute
			}
			home, id := seedWaitingClaudeSession(t, visit, 2*time.Minute)
			tc.setup(t, home, id)
			before := listJSONStatus(t, home, id)
			if before != tc.want {
				t.Fatalf("before ack: list --json status = %q, want %q (fixture)", before, tc.want)
			}
			rowBefore, err := openSubprocessDB(t, home).ReadAllStatuses()
			if err != nil {
				t.Fatal(err)
			}

			answer, code := ackJSON(t, home, id)

			if code != 0 || !answer.Success || answer.Acknowledged {
				t.Fatalf("ack answer = %+v exit %d, want success with acknowledged false", answer, code)
			}
			if got := listJSONStatus(t, home, id); got != tc.want {
				t.Fatalf("after ack: list --json status = %q, want %q: ack changed a session that was not waiting", got, tc.want)
			}
			rowAfter, err := openSubprocessDB(t, home).ReadAllStatuses()
			if err != nil {
				t.Fatal(err)
			}
			if rowBefore[id].Acknowledged != rowAfter[id].Acknowledged || !rowBefore[id].AcknowledgedAt.Equal(rowAfter[id].AcknowledgedAt) {
				t.Fatalf("after ack: state.db visit changed from %+v to %+v for a session that was not waiting", rowBefore[id], rowAfter[id])
			}
		})
	}
}

// The seen mark ends when the session next goes from running to waiting,
// exactly as after an attach, so nothing new is hidden: a Stop newer than the
// recorded visit makes the session waiting again.
func TestSessionAck_NextTurnShowsWaitingAgain(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	if answer, code := ackJSON(t, home, id); code != 0 || !answer.Acknowledged {
		t.Fatalf("ack answer = %+v exit %d, want acknowledged", answer, code)
	}
	if got := listJSONStatus(t, home, id); got != "idle" {
		t.Fatalf("after ack: list --json status = %q, want idle", got)
	}

	// The session works again and ends the next turn: a Stop newer than the visit.
	running, _ := json.Marshal(map[string]any{"status": "running", "event": "UserPromptSubmit", "cwd": filepath.Join(home, "project"), "ts": time.Now().Unix()})
	hook := filepath.Join(session.GetHooksDir(), id+".json")
	if err := os.WriteFile(hook, running, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := listJSONStatus(t, home, id); got != "running" {
		t.Fatalf("next turn: list --json status = %q, want running", got)
	}
	stop, _ := json.Marshal(map[string]any{"status": "waiting", "event": "Stop", "cwd": filepath.Join(home, "project"), "ts": time.Now().Add(time.Second).Unix()})
	if err := os.WriteFile(hook, stop, 0o600); err != nil {
		t.Fatal(err)
	}

	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("after the next turn ended: list --json status = %q, want waiting: the earlier ack hid a turn the user has not seen", got)
	}
}

// The status cached in state.db can lag the hooks: it still says running
// while the Stop hook, and so `list --json`, says waiting. The command goes
// by the live status, as attach does, and marks the session seen.
func TestSessionAck_WaitingSessionStoredAsRunning(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	setStoredStatus(t, home, id, session.StatusRunning)
	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("before ack: list --json status = %q, want waiting", got)
	}

	answer, code := ackJSON(t, home, id)

	if code != 0 || !answer.Acknowledged {
		t.Fatalf("ack answer = %+v exit %d, want acknowledged", answer, code)
	}
	if got := listJSONStatus(t, home, id); got != "idle" {
		t.Fatalf("after ack: list --json status = %q, want idle: a stale running row kept the visit from being recorded", got)
	}
}

// An unknown session is a not-found error (exit 2); a missing argument is an
// invalid-usage error (exit 1). Neither touches any session.
func TestSessionAck_Errors(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)

	if _, _, code := runAgentDeck(t, home, "session", "ack", "no-such-session"); code != 2 {
		t.Fatalf("ack of an unknown session exited %d, want 2", code)
	}
	if _, _, code := runAgentDeck(t, home, "session", "ack"); code != 1 {
		t.Fatalf("ack without a session exited %d, want 1", code)
	}
	if _, _, code := runAgentDeck(t, home, "session", "ack", id, "extra"); code != 1 {
		t.Fatalf("ack with two sessions exited %d, want 1", code)
	}
	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("after failed acks: list --json status = %q, want waiting", got)
	}
}

// The command gives the same result with and without a running TUI: while a
// real TUI is up on a PTY and running its background sweeps, `session ack`
// marks a waiting session seen without attaching or resizing its pane, leaves a
// running one alone, and the TUI's sweep neither reverts it nor keeps it
// waiting.
func TestSessionAck_SameResultWithAndWithoutRunningTUI(t *testing.T) {
	// Without a running TUI.
	homeNoTUI, idNoTUI := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	withoutTUI, codeNoTUI := ackJSON(t, homeNoTUI, idNoTUI)
	if codeNoTUI != 0 || !withoutTUI.Success || !withoutTUI.Acknowledged {
		t.Fatalf("without TUI: ack = %+v exit %d", withoutTUI, codeNoTUI)
	}
	if got := listJSONStatus(t, homeNoTUI, idNoTUI); got != "idle" {
		t.Fatalf("without TUI: status = %q, want idle", got)
	}

	// With a running TUI.
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	var socket, tmuxName string
	if err := openSubprocessDB(t, home).DB().QueryRow(
		`SELECT tmux_socket_name, tmux_session FROM instances WHERE id = ?`, id).Scan(&socket, &tmuxName); err != nil {
		t.Fatal(err)
	}
	tmuxOut := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// Suppress first-run prompts (telemetry/updates/hooks) so the TUI opens on the list.
	cfgDir := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"),
		[]byte("[telemetry]\ndisabled = true\n[updates]\ncheck_enabled = false\n[claude]\nhooks_enabled = false\n[tmux]\nsocket_name = '"+socket+"'\n"),
		0o600); err != nil {
		t.Fatal(err)
	}
	// Resize the target pane to a distinct size so any unintended attach resize is caught.
	_ = exec.Command("tmux", "-L", socket, "resize-window", "-t", tmuxName, "-x", "91", "-y", "27").Run()
	paneSizeBefore := tmuxOut("display-message", "-t", tmuxName, "-p", "#{pane_width}x#{pane_height}")

	bin := channelsCLIBinary(t)
	cmd := exec.Command(bin)
	cmd.Env = agentDeckTestEnv(home, []string{"TERM=xterm-256color"})
	cmd.Dir = home
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 120, Rows: 40})
	if err != nil {
		t.Fatalf("start TUI: %v", err)
	}
	processDone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(processDone) }()
	t.Cleanup(func() {
		_ = terminal.Close()
		_ = cmd.Process.Kill()
		select {
		case <-processDone:
		case <-time.After(3 * time.Second):
			t.Error("TUI cleanup timed out")
		}
	})

	var outMu sync.Mutex
	var tail []byte
	go func() {
		buf := make([]byte, 8192)
		for {
			n, err := terminal.Read(buf)
			if n > 0 {
				outMu.Lock()
				tail = append(tail, buf[:n]...)
				for _, q := range []struct{ req, resp string }{
					{"\x1b]11;?\x1b\\", "\x1b]11;rgb:0000/0000/0000\x1b\\"},
					{"\x1b]11;?\a", "\x1b]11;rgb:0000/0000/0000\x1b\\"},
					{"\x1b[6n", "\x1b[1;1R"},
				} {
					for bytes.Contains(tail, []byte(q.req)) {
						_, _ = terminal.WriteString(q.resp)
						tail = bytes.Replace(tail, []byte(q.req), nil, 1)
					}
				}
				if len(tail) > 1<<16 {
					tail = tail[len(tail)-1<<16:]
				}
				outMu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	listed := func() bool {
		outMu.Lock()
		defer outMu.Unlock()
		return bytes.Contains(tail, []byte("ack reload"))
	}
	for deadline := time.Now().Add(20 * time.Second); !listed(); time.Sleep(25 * time.Millisecond) {
		if time.Now().After(deadline) {
			outMu.Lock()
			screen := string(tail)
			outMu.Unlock()
			if len(screen) > 4000 {
				screen = screen[len(screen)-4000:]
			}
			t.Fatalf("timed out waiting for TUI to list session; tail=%q", screen)
		}
	}
	time.Sleep(1500 * time.Millisecond)

	// The TUI's incremental poll can show a session waiting while state.db still
	// says running: the CLI must go by the live status, as attach does.
	setStoredStatus(t, home, id, session.StatusRunning)
	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("with TUI, before ack: list --json status = %q, want waiting (hook says Stop)", got)
	}

	withTUI, codeWithTUI := ackJSON(t, home, id)

	if codeWithTUI != codeNoTUI || withTUI.Success != withoutTUI.Success || withTUI.Acknowledged != withoutTUI.Acknowledged {
		t.Fatalf("with TUI: ack = %+v exit %d, want same as without TUI %+v exit %d",
			withTUI, codeWithTUI, withoutTUI, codeNoTUI)
	}
	// The running TUI observes the write on its next sweep: the row it shows
	// ends idle, and the stored status follows the waiting the user saw.
	rows, err := openSubprocessDB(t, home).ReadAllStatuses()
	if err != nil {
		t.Fatal(err)
	}
	if !rows[id].Acknowledged {
		t.Fatal("with running TUI: state.db has no visit after session ack")
	}
	if rows[id].Status == string(session.StatusRunning) {
		t.Fatalf("with running TUI: stored status = %q, want the waiting the user saw", rows[id].Status)
	}
	deadline := time.Now().Add(8 * time.Second)
	for listJSONStatus(t, home, id) != "idle" {
		if time.Now().After(deadline) {
			t.Fatalf("with running TUI: status = %q, want idle", listJSONStatus(t, home, id))
		}
		time.Sleep(250 * time.Millisecond)
	}
	// Keep watching through one more TUI sweep (~2s) to ensure it is not reverted.
	time.Sleep(2500 * time.Millisecond)
	if got := listJSONStatus(t, home, id); got != "idle" {
		t.Fatalf("after TUI sweep: status = %q, want idle", got)
	}
	if clients := tmuxOut("list-clients", "-t", tmuxName, "-F", "c#{client_control_mode}"); strings.Contains(clients, "c0") {
		t.Fatalf("session ack attached a terminal client: %q", clients)
	}
	if gotSize := tmuxOut("display-message", "-t", tmuxName, "-p", "#{pane_width}x#{pane_height}"); gotSize != paneSizeBefore {
		t.Fatalf("pane resized from %s to %s during session ack", paneSizeBefore, gotSize)
	}

	// Running session stays unchanged while TUI is up too.
	runningHook, _ := json.Marshal(map[string]any{"status": "running", "event": "UserPromptSubmit", "cwd": filepath.Join(home, "project"), "ts": time.Now().Unix()})
	if err := os.WriteFile(filepath.Join(session.GetHooksDir(), id+".json"), runningHook, 0o600); err != nil {
		t.Fatal(err)
	}
	setStoredStatus(t, home, id, session.StatusRunning)
	if got := listJSONStatus(t, home, id); got != "running" {
		t.Fatalf("running fixture: status = %q, want running", got)
	}
	runningAns, runningCode := ackJSON(t, home, id)
	if runningCode != 0 || !runningAns.Success || runningAns.Acknowledged {
		t.Fatalf("running session with TUI: ack = %+v exit %d, want acknowledged false", runningAns, runningCode)
	}
}
