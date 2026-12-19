package viewerfocus

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// #3653: `session focus --attach X` ran switch-client on EVERY client of the
// tmux server, so every open terminal jumped to X. Run from inside session S
// (an agent asking to show X), it must move only the terminal viewing S.
// These drive the real binary against real tmux clients on a private socket.

type focusE2E struct {
	t      *testing.T
	bin    string
	home   string
	socket string
	env    []string
}

type focusE2ESession struct {
	id   string
	tmux string
}

func newFocusE2E(t *testing.T) *focusE2E {
	t.Helper()
	testutil.SkipShort(t, "runs the real agent-deck binary end to end")
	for _, tool := range []string{"tmux", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("requires %s", tool)
		}
	}
	e := &focusE2E{t: t, bin: harness.NewSandbox(t).BinPath, home: t.TempDir()}
	e.socket = fmt.Sprintf("focus3653-%d", time.Now().UnixNano())
	e.write(filepath.Join(e.home, ".config", "agent-deck", "config.toml"), "[tmux]\nsocket_name = '"+e.socket+"'\n")
	e.write(filepath.Join(e.home, ".zshrc"), "# focus viewer test\n")
	// The panes run an idle reader so typed keys (used to make one client
	// the most recently active) go nowhere harmful.
	e.write(filepath.Join(e.home, "idle.py"), "import sys\nfor _ in sys.stdin:\n    pass\n")
	for _, kv := range os.Environ() {
		key := strings.SplitN(kv, "=", 2)[0]
		if key == "HOME" || key == "TERM" || strings.HasPrefix(key, "XDG_") || strings.HasPrefix(key, "AGENTDECK_") || strings.HasPrefix(key, "TMUX") {
			continue
		}
		e.env = append(e.env, kv)
	}
	e.env = append(e.env, "HOME="+e.home, "TERM=xterm-256color", "AGENTDECK_SKIP_UPDATE_CHECK=1")
	return e
}

func (e *focusE2E) write(path, body string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		e.t.Fatal(err)
	}
}

func (e *focusE2E) run(extraEnv []string, args ...string) string {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.bin, args...)
	cmd.Env = append(append([]string{}, e.env...), extraEnv...)
	cmd.Dir = e.home
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("CLI %v: %v %s", args, err, out)
	}
	return string(out)
}

func (e *focusE2E) tmux(args ...string) string {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", append([]string{"-L", e.socket}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + e.home}
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("tmux %v: %v %s", args, err, out)
	}
	return string(out)
}

// session adds and starts a session titled title and returns its id and
// tmux session name.
func (e *focusE2E) session(title string) focusE2ESession {
	e.t.Helper()
	e.run(nil, "add", e.home, "--title", title, "--cmd", "shell", "--wrapper", "python3 -u "+filepath.Join(e.home, "idle.py"), "--json")
	e.run(nil, "session", "start", title, "--json")
	e.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, e.bin, "session", "stop", title)
		cmd.Env = e.env
		_, _ = cmd.CombinedOutput()
	})
	var show struct {
		ID          string `json:"id"`
		TmuxSession string `json:"tmux_session"`
	}
	out := e.run(nil, "session", "show", title, "--json")
	if err := json.Unmarshal([]byte(out), &show); err != nil || show.ID == "" || show.TmuxSession == "" {
		e.t.Fatalf("session show %s: %v %s", title, err, out)
	}
	return focusE2ESession{id: show.ID, tmux: show.TmuxSession}
}

// attach starts a real tmux client in a pty viewing s and returns its pid
// and pty, once the server lists it.
func (e *focusE2E) attach(s focusE2ESession) (int, *os.File) {
	e.t.Helper()
	cmd := exec.Command("tmux", "-u", "-L", e.socket, "attach-session", "-t", s.tmux)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + e.home, "TERM=xterm-256color"}
	p, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 100, Rows: 30})
	if err != nil {
		e.t.Fatalf("attach: %v", err)
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := p.Read(buf); err != nil {
				return
			}
		}
	}()
	e.t.Cleanup(func() {
		_ = p.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	pid := cmd.Process.Pid
	e.waitFor("client listed", func() bool { _, ok := e.clients()[pid]; return ok })
	return pid, p
}

// clients maps each attached client pid to the session it shows.
func (e *focusE2E) clients() map[int]string {
	out := e.tmux("list-clients", "-F", "#{client_pid} #{session_name}")
	got := map[int]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		pidText, name, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if pid, err := strconv.Atoi(pidText); err == nil {
			got[pid] = name
		}
	}
	return got
}

func (e *focusE2E) waitFor(what string, ready func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	e.t.Fatalf("timed out: %s", what)
}

// focusFrom runs `session focus <target> --attach` as an agent inside
// session caller would.
func (e *focusE2E) focusFrom(caller focusE2ESession, target string) {
	e.t.Helper()
	e.run([]string{"AGENTDECK_INSTANCE_ID=" + caller.id}, "session", "focus", target, "--attach", "--json")
}

// expect checks where every client is, after giving a wrong switch time to
// land.
func (e *focusE2E) expect(want map[int]string) {
	e.t.Helper()
	time.Sleep(300 * time.Millisecond)
	got := e.clients()
	for pid, session := range want {
		if got[pid] != session {
			e.t.Errorf("client %d shows %q, want %q (all clients: %v)", pid, got[pid], session, got)
		}
	}
}

func TestSessionFocusAttach_MovesOnlyTheCallersViewer_Issue3653(t *testing.T) {
	e := newFocusE2E(t)
	s, x, y := e.session("s"), e.session("x"), e.session("y")
	onS, _ := e.attach(s)
	onY1, _ := e.attach(y)
	onY2, _ := e.attach(y)

	e.focusFrom(s, "x")

	e.expect(map[int]string{onS: x.tmux, onY1: y.tmux, onY2: y.tmux})
}

func TestSessionFocusAttach_NoViewerOfCallerMovesNothing_Issue3653(t *testing.T) {
	e := newFocusE2E(t)
	s, y := e.session("s"), e.session("y")
	e.session("x")
	onY1, _ := e.attach(y)
	onY2, _ := e.attach(y)

	e.focusFrom(s, "x")

	e.expect(map[int]string{onY1: y.tmux, onY2: y.tmux})
}

func TestSessionFocusAttach_TwoViewersOnlyMostRecentMoves_Issue3653(t *testing.T) {
	e := newFocusE2E(t)
	s, x := e.session("s"), e.session("x")
	first, firstPTY := e.attach(s)
	second, _ := e.attach(s)
	// client_activity has one-second resolution: wait past the attaches,
	// then type in the first terminal so it is the one used last.
	time.Sleep(1100 * time.Millisecond)
	if _, err := firstPTY.Write([]byte(" ")); err != nil {
		t.Fatal(err)
	}
	e.waitFor("first client most recent", func() bool {
		out := e.tmux("list-clients", "-F", "#{client_pid} #{client_activity}")
		act := map[string]int64{}
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			p, a, _ := strings.Cut(line, " ")
			n, _ := strconv.ParseInt(a, 10, 64)
			act[p] = n
		}
		return act[strconv.Itoa(first)] > act[strconv.Itoa(second)]
	})

	e.focusFrom(s, "x")

	e.expect(map[int]string{first: x.tmux, second: s.tmux})
}
