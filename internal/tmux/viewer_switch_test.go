package tmux

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/asheshgoplani/agent-deck/internal/testutil/multiclienttmux"
)

// Integration tests for viewer targeting (#3653) against real tmux servers
// on private -L sockets (under the test binary's isolated TMUX_TMPDIR): the
// pick, switch, detach and replace of exactly one client.

// vsClient is a real tmux client attached in a pty.
type vsClient struct {
	pid int
	tty string
	pty *os.File
}

// vsEnvWithoutTMUX is the test environment minus TMUX, so a client started
// from a test run inside tmux is not refused as a nested attach.
func vsEnvWithoutTMUX() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TMUX=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "TERM=xterm-256color")
}

// vsNewSession creates another detached session on socket's server.
func vsNewSession(t *testing.T, socket, name string) {
	t.Helper()
	out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-s", name, "-x", "100", "-y", "30").CombinedOutput()
	if err != nil {
		t.Fatalf("new-session %s on %s: %v\n%s", name, socket, err, out)
	}
}

// vsAttach attaches a pty client to session on socket and returns it once
// the server lists it.
func vsAttach(t *testing.T, socket, session string) *vsClient {
	t.Helper()
	cmd := exec.Command("tmux", "-u", "-L", socket, "attach-session", "-t", session)
	cmd.Env = vsEnvWithoutTMUX()
	p, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatalf("attach client to %s: %v", session, err)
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
	c := &vsClient{pid: cmd.Process.Pid, pty: p}
	if !waitFor(5*time.Second, func() bool {
		if vsClientSessions(socket)[c.pid] != session {
			return false
		}
		c.tty = vsClientTTYs(socket)[c.pid]
		return c.tty != ""
	}) {
		t.Fatalf("client pid %d never showed up viewing %s on %s", c.pid, session, socket)
	}
	return c
}

// vsListClients returns pid -> the value of format for every client on socket.
func vsListClients(socket, format string) map[int]string {
	out, err := exec.Command("tmux", "-L", socket, "list-clients", "-F", "#{client_pid} "+format).Output()
	m := map[int]string{}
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

func vsClientSessions(socket string) map[int]string { return vsListClients(socket, "#{session_name}") }
func vsClientTTYs(socket string) map[int]string     { return vsListClients(socket, "#{client_tty}") }

// vsTTYSessions returns tty -> session for every client on socket.
func vsTTYSessions(socket string) map[string]string {
	out, err := exec.Command("tmux", "-L", socket, "list-clients", "-F", "#{client_tty} #{session_name}").Output()
	m := map[string]string{}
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

// vsMakeMostRecent makes c the most recently active client on socket:
// client_activity has a one-second resolution, so wait past the others'
// second and type a key (a space) into c's terminal, then poll until tmux
// reports c strictly ahead of every other client.
func vsMakeMostRecent(t *testing.T, socket string, c *vsClient) {
	t.Helper()
	ahead := func() bool {
		acts := vsListClients(socket, "#{client_activity}")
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
		if waitFor(time.Second, ahead) {
			return
		}
	}
	t.Fatalf("client %d never became the most recently active on %s: %v", c.pid, socket, vsListClients(socket, "#{client_activity}"))
}

// vsWaitSession waits until client pid views want on socket.
func vsWaitSession(t *testing.T, socket string, pid int, want string) {
	t.Helper()
	if !waitFor(5*time.Second, func() bool { return vsClientSessions(socket)[pid] == want }) {
		t.Fatalf("client %d views %q on %s, want %q (clients: %v)", pid, vsClientSessions(socket)[pid], socket, want, vsClientSessions(socket))
	}
}

// vsAssertStays checks, for a short while, that each client keeps viewing
// its session (a wrong switch would show up within that window).
func vsAssertStays(t *testing.T, socket string, want map[int]string) {
	t.Helper()
	deadline := time.Now().Add(300 * time.Millisecond)
	for {
		got := vsClientSessions(socket)
		for pid, sess := range want {
			if got[pid] != sess {
				t.Fatalf("client %d views %q on %s, want it left on %q (clients: %v)", pid, got[pid], socket, sess, got)
			}
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func vsMe(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatalf("current user: %v", err)
	}
	return u.Username
}

func vsPick(t *testing.T, socket, session string) (Viewer, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	viewers, err := ListViewersWithPID(ctx, socket, session)
	if err != nil {
		t.Fatalf("ListViewersWithPID(%s, %s): %v", socket, session, err)
	}
	return PickViewer(viewers, vsMe(t))
}

// Three clients, one of them on S: only the S viewer moves to X.
func TestViewerSwitch_Real_MovesOnlyTheViewerOfS(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	for _, s := range []string{"O1", "O2", "X"} {
		vsNewSession(t, sock, s)
	}
	o1 := vsAttach(t, sock, "O1")
	o2 := vsAttach(t, sock, "O2")
	s := vsAttach(t, sock, "S")
	// The other two are more recent than the S viewer: recency across the
	// server must not matter, only who views S.
	vsMakeMostRecent(t, sock, o2)

	v, ok := vsPick(t, sock, "S")
	if !ok {
		t.Fatal("PickViewer found no viewer of S")
	}
	if v.PID != s.pid || v.TTY != s.tty {
		t.Fatalf("picked pid=%d tty=%s, want the S viewer pid=%d tty=%s", v.PID, v.TTY, s.pid, s.tty)
	}
	if err := SwitchClient(sock, v.Name, "X"); err != nil {
		t.Fatalf("SwitchClient: %v", err)
	}
	vsWaitSession(t, sock, s.pid, "X")
	vsAssertStays(t, sock, map[int]string{o1.pid: "O1", o2.pid: "O2", s.pid: "X"})
}

// Nobody views S: there is nothing to pick and every client stays put.
func TestViewerSwitch_Real_NoViewerOfS(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	for _, s := range []string{"O1", "O2", "X"} {
		vsNewSession(t, sock, s)
	}
	o1 := vsAttach(t, sock, "O1")
	o2 := vsAttach(t, sock, "O2")

	if v, ok := vsPick(t, sock, "S"); ok {
		t.Fatalf("PickViewer picked %+v for a session nobody views", v)
	}
	// A session that does not exist is the same answer: nobody views it.
	if v, ok := vsPick(t, sock, "no-such-session"); ok {
		t.Fatalf("PickViewer picked %+v for a missing session", v)
	}
	vsAssertStays(t, sock, map[int]string{o1.pid: "O1", o2.pid: "O2"})
}

// Two viewers of S: only the most recently active one moves; the first
// attached is made the recent one so the pick is not just "last attached".
func TestViewerSwitch_Real_TwoViewersMostRecentMoves(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	vsNewSession(t, sock, "X")
	recent := vsAttach(t, sock, "S")
	older := vsAttach(t, sock, "S")
	vsMakeMostRecent(t, sock, recent)

	v, ok := vsPick(t, sock, "S")
	if !ok {
		t.Fatal("PickViewer found no viewer of S")
	}
	if v.PID != recent.pid {
		t.Fatalf("picked pid %d, want the most recently active %d (older %d)", v.PID, recent.pid, older.pid)
	}
	if err := SwitchClient(sock, v.Name, "X"); err != nil {
		t.Fatalf("SwitchClient: %v", err)
	}
	vsWaitSession(t, sock, recent.pid, "X")
	vsAssertStays(t, sock, map[int]string{older.pid: "S", recent.pid: "X"})

	// The server-wide listing orders by activity too.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	all, err := ListServerViewersWithPID(ctx, sock)
	if err != nil {
		t.Fatalf("ListServerViewersWithPID: %v", err)
	}
	if len(all) != 2 || all[0].PID != recent.pid {
		t.Fatalf("server viewers = %+v, want 2 with pid %d first", all, recent.pid)
	}
}

// A viewer of another account is never picked, even the only one.
func TestViewerSwitch_Real_OtherUserNeverPicked(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	vsAttach(t, sock, "S")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	viewers, err := ListViewersWithPID(ctx, sock, "S")
	if err != nil || len(viewers) != 1 {
		t.Fatalf("ListViewersWithPID = %+v, %v; want one viewer", viewers, err)
	}
	if viewers[0].User != vsMe(t) {
		t.Fatalf("viewer user = %q, want %q", viewers[0].User, vsMe(t))
	}
	if v, ok := PickViewer(viewers, "someone-else-"+strconv.Itoa(os.Getpid())); ok {
		t.Fatalf("picked %+v for another user", v)
	}
	if v, ok := PickViewer(viewers, ""); ok {
		t.Fatalf("picked %+v for an unknown user", v)
	}
}

// DetachClient detaches exactly the named client.
func TestViewerSwitch_Real_DetachClientOnlyThatOne(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	a := vsAttach(t, sock, "S")
	b := vsAttach(t, sock, "S")
	if err := DetachClient(sock, a.tty); err != nil {
		t.Fatalf("DetachClient: %v", err)
	}
	if !waitFor(5*time.Second, func() bool { _, ok := vsClientSessions(sock)[a.pid]; return !ok }) {
		t.Fatalf("client %d still attached after DetachClient", a.pid)
	}
	vsAssertStays(t, sock, map[int]string{b.pid: "S"})
}

// ReplaceClient turns a client on server A into an attach of X on server B
// (the same terminal, now on B); another client on A is untouched.
func TestViewerSwitch_Real_ReplaceClientCrossSocket(t *testing.T) {
	a := multiclienttmux.NewNamed(t, "S")
	b := multiclienttmux.NewNamed(t, "X")
	vsNewSession(t, a.SocketName, "S2")
	c := vsAttach(t, a.SocketName, "S")
	other := vsAttach(t, a.SocketName, "S2")

	v, ok := vsPick(t, a.SocketName, "S")
	if !ok || v.PID != c.pid {
		t.Fatalf("pick = %+v, %v; want pid %d", v, ok, c.pid)
	}
	if err := ReplaceClient(a.SocketName, v.Name, []string{"tmux", "-L", b.SocketName, "attach-session", "-t", "X"}); err != nil {
		t.Fatalf("ReplaceClient: %v", err)
	}
	if !waitFor(5*time.Second, func() bool { _, ok := vsClientSessions(a.SocketName)[c.pid]; return !ok }) {
		t.Fatalf("client %d still on server A: %v", c.pid, vsClientSessions(a.SocketName))
	}
	if !waitFor(5*time.Second, func() bool { return vsTTYSessions(b.SocketName)[c.tty] == "X" }) {
		t.Fatalf("terminal %s never showed X on server B: %v", c.tty, vsTTYSessions(b.SocketName))
	}
	vsAssertStays(t, a.SocketName, map[int]string{other.pid: "S2"})
}

// The replacement command reaches the shell with every argument intact,
// quotes and shell syntax included.
func TestViewerSwitch_Real_ReplaceClientQuotesArgv(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "S")
	sock := h.SocketName
	c := vsAttach(t, sock, "S")
	out := filepath.Join(t.TempDir(), "argv")
	tricky := `it's $HOME ` + "`id`" + ` ; "x" \ *`
	argv := []string{"sh", "-c", `printf '%s' "$1" > "$2"`, "sh", tricky, out}
	if err := ReplaceClient(sock, c.tty, argv); err != nil {
		t.Fatalf("ReplaceClient: %v", err)
	}
	var got []byte
	if !waitFor(5*time.Second, func() bool {
		var err error
		got, err = os.ReadFile(out)
		return err == nil && len(got) > 0
	}) {
		t.Fatalf("replacement command never wrote %s", out)
	}
	if string(got) != tricky {
		t.Fatalf("argument = %q, want %q", got, tricky)
	}
	if !waitFor(5*time.Second, func() bool { _, ok := vsClientSessions(sock)[c.pid]; return !ok }) {
		t.Fatalf("client %d still attached after ReplaceClient", c.pid)
	}
}
