package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/testutil/multiclienttmux"
)

// Integration tests for switchViewer (#3653) with tmuxViewerDriver against
// real tmux servers on private -L sockets (under the isolated TMUX_TMPDIR of
// this package's TestMain): exactly one terminal moves, the others stay.

// vsiClient is a real tmux client attached in a pty.
type vsiClient struct {
	pid int
	tty string
	pty *os.File
}

func vsiWaitFor(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cond()
}

func vsiEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TMUX=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "TERM=xterm-256color")
}

func vsiNewSession(t *testing.T, socket, name string) {
	t.Helper()
	out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-s", name, "-x", "100", "-y", "30").CombinedOutput()
	if err != nil {
		t.Fatalf("new-session %s on %s: %v\n%s", name, socket, err, out)
	}
}

func vsiAttach(t *testing.T, socket, sessionName string) *vsiClient {
	t.Helper()
	cmd := exec.Command("tmux", "-u", "-L", socket, "attach-session", "-t", sessionName)
	cmd.Env = vsiEnv()
	p, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatalf("attach client to %s: %v", sessionName, err)
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := p.Read(buf); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = p.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	c := &vsiClient{pid: cmd.Process.Pid, pty: p}
	if !vsiWaitFor(5*time.Second, func() bool {
		if vsiSessions(socket)[c.pid] != sessionName {
			return false
		}
		c.tty = vsiList(socket, "#{client_tty}")[c.pid]
		return c.tty != ""
	}) {
		t.Fatalf("client pid %d never showed up viewing %s on %s", c.pid, sessionName, socket)
	}
	return c
}

// vsiList returns pid -> format's value for every client on socket.
func vsiList(socket, format string) map[int]string {
	m := map[int]string{}
	out, err := exec.Command("tmux", "-L", socket, "list-clients", "-F", "#{client_pid} "+format).Output()
	if err != nil {
		return m
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		pidStr, val, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if pid, err := strconv.Atoi(pidStr); err == nil {
			m[pid] = val
		}
	}
	return m
}

func vsiSessions(socket string) map[int]string { return vsiList(socket, "#{session_name}") }

func vsiTTYSessions(socket string) map[string]string {
	m := map[string]string{}
	out, err := exec.Command("tmux", "-L", socket, "list-clients", "-F", "#{client_tty} #{session_name}").Output()
	if err != nil {
		return m
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if tty, sess, ok := strings.Cut(line, " "); ok {
			m[tty] = sess
		}
	}
	return m
}

// vsiMakeMostRecent makes c strictly the most recently active client on
// socket (client_activity has a one-second resolution): wait past the
// current second, type a space into c, poll until tmux agrees.
func vsiMakeMostRecent(t *testing.T, socket string, c *vsiClient) {
	t.Helper()
	ahead := func() bool {
		acts := vsiList(socket, "#{client_activity}")
		mine, err := strconv.ParseInt(acts[c.pid], 10, 64)
		if err != nil {
			return false
		}
		for pid, a := range acts {
			if pid == c.pid {
				continue
			}
			other, err := strconv.ParseInt(a, 10, 64)
			if err != nil || other >= mine {
				return false
			}
		}
		return true
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(1100 * time.Millisecond)
		if _, err := c.pty.Write([]byte(" ")); err != nil {
			t.Fatalf("type into client %d: %v", c.pid, err)
		}
		if vsiWaitFor(time.Second, ahead) {
			return
		}
	}
	t.Fatalf("client %d never became the most recently active on %s: %v", c.pid, socket, vsiList(socket, "#{client_activity}"))
}

func vsiWaitSession(t *testing.T, socket string, pid int, want string) {
	t.Helper()
	if !vsiWaitFor(5*time.Second, func() bool { return vsiSessions(socket)[pid] == want }) {
		t.Fatalf("client %d views %q on %s, want %q (clients: %v)", pid, vsiSessions(socket)[pid], socket, want, vsiSessions(socket))
	}
}

func vsiWaitGone(t *testing.T, socket string, pid int) {
	t.Helper()
	if !vsiWaitFor(5*time.Second, func() bool { _, ok := vsiSessions(socket)[pid]; return !ok }) {
		t.Fatalf("client %d is still on %s: %v", pid, socket, vsiSessions(socket))
	}
}

// vsiAssertStays checks for a short while that each client keeps its session.
func vsiAssertStays(t *testing.T, socket string, want map[int]string) {
	t.Helper()
	deadline := time.Now().Add(300 * time.Millisecond)
	for {
		got := vsiSessions(socket)
		for pid, sess := range want {
			if got[pid] != sess {
				t.Fatalf("client %d views %q on %s, want %q (clients: %v)", pid, got[pid], socket, sess, got)
			}
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func vsiUser(t *testing.T) string {
	t.Helper()
	me, err := currentUserName()
	if err != nil {
		t.Fatal(err)
	}
	return me
}

// vsiRequest is a request to show X (on targetSocket) in the terminal that
// views S (on viewerSocket).
func vsiRequest(t *testing.T, viewerSocket, s, targetSocket, x string) viewerSwitchRequest {
	return viewerSwitchRequest{
		ViewerSocket:  viewerSocket,
		ViewerSession: s,
		TargetID:      "target-id-" + x,
		TargetSocket:  targetSocket,
		TargetSession: x,
		User:          vsiUser(t),
		WriteAttachRequest: func() error {
			t.Error("WriteAttachRequest called on a path that must not write it")
			return nil
		},
		AttachArgv: []string{"tmux", "-L", targetSocket, "attach-session", "-t", x},
	}
}

func TestViewerSwitchReal_MovesOnlyTheViewerOfS(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	for _, s := range []string{"O1", "O2", "X"} {
		vsiNewSession(t, sock, s)
	}
	o1 := vsiAttach(t, sock, "O1")
	o2 := vsiAttach(t, sock, "O2")
	s := vsiAttach(t, sock, "S")
	vsiMakeMostRecent(t, sock, o1) // server-wide recency must not matter

	out, err := switchViewer(vsiRequest(t, sock, "S", sock, "X"), tmuxViewerDriver{})
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if out.Status != viewerStatusSwitched || out.Via != viewerViaTerminal || out.Client != s.tty {
		t.Fatalf("outcome = %+v, want switched via terminal on %s", out, s.tty)
	}
	vsiWaitSession(t, sock, s.pid, "X")
	vsiAssertStays(t, sock, map[int]string{o1.pid: "O1", o2.pid: "O2", s.pid: "X"})
}

func TestViewerSwitchReal_NoViewerMovesNothing(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	for _, s := range []string{"O1", "O2", "X"} {
		vsiNewSession(t, sock, s)
	}
	o1 := vsiAttach(t, sock, "O1")
	o2 := vsiAttach(t, sock, "O2")

	out, err := switchViewer(vsiRequest(t, sock, "S", sock, "X"), tmuxViewerDriver{})
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if out.Status != viewerStatusNoViewer || out.Via != switchViaNone {
		t.Fatalf("outcome = %+v, want no_viewer via none", out)
	}
	vsiAssertStays(t, sock, map[int]string{o1.pid: "O1", o2.pid: "O2"})

	// A stopped S has no viewer either, and nothing is even listed.
	req := vsiRequest(t, sock, "", sock, "X")
	req.ViewerStopped = true
	out, err = switchViewer(req, tmuxViewerDriver{})
	if err != nil || out.Status != viewerStatusNoViewer {
		t.Fatalf("stopped viewer session: %+v, %v; want no_viewer", out, err)
	}
	vsiAssertStays(t, sock, map[int]string{o1.pid: "O1", o2.pid: "O2"})
}

func TestViewerSwitchReal_TwoViewersOnlyMostRecentMoves(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	vsiNewSession(t, sock, "X")
	recent := vsiAttach(t, sock, "S")
	older := vsiAttach(t, sock, "S")
	vsiMakeMostRecent(t, sock, recent)

	out, err := switchViewer(vsiRequest(t, sock, "S", sock, "X"), tmuxViewerDriver{})
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if out.Status != viewerStatusSwitched || out.Client != recent.tty {
		t.Fatalf("outcome = %+v, want switched on %s", out, recent.tty)
	}
	vsiWaitSession(t, sock, recent.pid, "X")
	vsiAssertStays(t, sock, map[int]string{older.pid: "S", recent.pid: "X"})
}

// ViewerSession "" (no scope): the most recently active client anywhere on
// the server moves, no other.
func TestViewerSwitchReal_NoScopeMostRecentOnServer(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	vsiNewSession(t, sock, "O1")
	vsiNewSession(t, sock, "X")
	o1 := vsiAttach(t, sock, "O1")
	s := vsiAttach(t, sock, "S")
	vsiMakeMostRecent(t, sock, o1)

	out, err := switchViewer(vsiRequest(t, sock, "", sock, "X"), tmuxViewerDriver{})
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if out.Status != viewerStatusSwitched || out.Client != o1.tty {
		t.Fatalf("outcome = %+v, want switched on %s", out, o1.tty)
	}
	vsiWaitSession(t, sock, o1.pid, "X")
	vsiAssertStays(t, sock, map[int]string{s.pid: "S", o1.pid: "X"})
}

// The TUI's recorded client viewing S on the same server is switched with
// switch-client; nothing is written for the TUI and no client is detached.
func TestViewerSwitchReal_TUISameSocket(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	vsiNewSession(t, sock, "O1")
	vsiNewSession(t, sock, "X")
	o1 := vsiAttach(t, sock, "O1")
	tui := vsiAttach(t, sock, "S")

	db := newTempStateDB(t)
	if err := session.WriteTUIAttach(db, session.TUIAttach{Socket: sock, ClientPID: tui.pid}); err != nil {
		t.Fatalf("WriteTUIAttach: %v", err)
	}
	req := vsiRequest(t, sock, "S", sock, "X")
	req.TUI, req.HasTUI = session.ReadTUIAttach(db)
	if !req.HasTUI {
		t.Fatal("ReadTUIAttach found no record")
	}

	out, err := switchViewer(req, tmuxViewerDriver{})
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if out.Status != viewerStatusSwitched || out.Via != viewerViaTUI || out.Client != tui.tty {
		t.Fatalf("outcome = %+v, want switched via tui on %s", out, tui.tty)
	}
	vsiWaitSession(t, sock, tui.pid, "X")
	vsiAssertStays(t, sock, map[int]string{o1.pid: "O1", tui.pid: "X"})
	if raw, _ := session.ReadFocusRequest(db); raw != "" {
		t.Fatalf("focus_request = %q, want none on the same-socket path", raw)
	}
}

// S on server A, X on server B: the TUI's client on A is detached (the TUI
// then attaches X itself) after the attach request is stored; the other
// clients on A stay, and nothing appears on B.
func TestViewerSwitchReal_TUICrossSocket(t *testing.T) {
	a := multiclienttmux.NewNamed(t, "S")
	b := multiclienttmux.NewNamed(t, "X")
	vsiNewSession(t, a.SocketName, "O1")
	o1 := vsiAttach(t, a.SocketName, "O1")
	tui := vsiAttach(t, a.SocketName, "S")
	plainOnS := vsiAttach(t, a.SocketName, "S")
	vsiMakeMostRecent(t, a.SocketName, tui)

	db := newTempStateDB(t)
	if err := session.WriteTUIAttach(db, session.TUIAttach{Socket: a.SocketName, ClientPID: tui.pid}); err != nil {
		t.Fatalf("WriteTUIAttach: %v", err)
	}
	req := vsiRequest(t, a.SocketName, "S", b.SocketName, "X")
	req.TUI, req.HasTUI = session.ReadTUIAttach(db)
	now := time.Now().UnixNano()
	stillAttachedAtWrite := false
	req.WriteAttachRequest = func() error {
		_, stillAttachedAtWrite = vsiSessions(a.SocketName)[tui.pid]
		return session.WriteFocusRequestAttach(db, req.TargetID, now, true)
	}

	out, err := switchViewer(req, tmuxViewerDriver{})
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if out.Status != viewerStatusSwitched || out.Via != viewerViaTUI || out.Client != tui.tty {
		t.Fatalf("outcome = %+v, want switched via tui on %s", out, tui.tty)
	}
	if !stillAttachedAtWrite {
		t.Fatal("the attach request was written after the TUI client was detached")
	}
	vsiWaitGone(t, a.SocketName, tui.pid)
	vsiAssertStays(t, a.SocketName, map[int]string{o1.pid: "O1", plainOnS.pid: "S"})

	raw, err := session.ReadFocusRequest(db)
	if err != nil {
		t.Fatalf("ReadFocusRequest: %v", err)
	}
	id, attach, fresh := session.DecodeFocusRequestAttach(raw, now, session.FocusRequestTTL)
	if id != req.TargetID || !attach || !fresh {
		t.Fatalf("focus_request = (%q, attach=%v, fresh=%v), want (%q, true, true)", id, attach, fresh, req.TargetID)
	}
	if got := vsiTTYSessions(b.SocketName); len(got) != 0 {
		t.Fatalf("clients appeared on server B: %v", got)
	}
}

// S on server A, X on server B, a plain terminal: its client is replaced by
// AttachArgv, so the same terminal shows X on B; other clients stay on A.
func TestViewerSwitchReal_PlainTerminalCrossSocket(t *testing.T) {
	a := multiclienttmux.NewNamed(t, "S")
	b := multiclienttmux.NewNamed(t, "X")
	vsiNewSession(t, a.SocketName, "O1")
	o1 := vsiAttach(t, a.SocketName, "O1")
	older := vsiAttach(t, a.SocketName, "S")
	c := vsiAttach(t, a.SocketName, "S")
	vsiMakeMostRecent(t, a.SocketName, c)

	// A TUI record for another client must not turn this into the TUI path.
	db := newTempStateDB(t)
	if err := session.WriteTUIAttach(db, session.TUIAttach{Socket: a.SocketName, ClientPID: older.pid}); err != nil {
		t.Fatalf("WriteTUIAttach: %v", err)
	}
	req := vsiRequest(t, a.SocketName, "S", b.SocketName, "X")
	req.TUI, req.HasTUI = session.ReadTUIAttach(db)

	out, err := switchViewer(req, tmuxViewerDriver{})
	if err != nil {
		t.Fatalf("switchViewer: %v", err)
	}
	if out.Status != viewerStatusSwitched || out.Via != viewerViaTerminal || out.Client != c.tty {
		t.Fatalf("outcome = %+v, want switched via terminal on %s", out, c.tty)
	}
	vsiWaitGone(t, a.SocketName, c.pid)
	if !vsiWaitFor(5*time.Second, func() bool { return vsiTTYSessions(b.SocketName)[c.tty] == "X" }) {
		t.Fatalf("terminal %s never showed X on server B: %v", c.tty, vsiTTYSessions(b.SocketName))
	}
	vsiAssertStays(t, a.SocketName, map[int]string{o1.pid: "O1", older.pid: "S"})
	if raw, _ := session.ReadFocusRequest(db); raw != "" {
		t.Fatalf("focus_request = %q, want none for a plain terminal", raw)
	}
}
