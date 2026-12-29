package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Issue #3634: on macOS a connect to a Unix socket is refused when the
// server's accept queue is full. attach-session and new-session may start a
// tmux server, and for such a command tmux reads a refused connection as "no
// server": it unlinks the socket file and starts a new server there. The real
// server keeps running with every session, but nothing can reach it any more,
// so agent-deck shows its sessions as stopped and refuses `session send`.
//
// Linux does not refuse a connect to a busy socket (it waits), so these tests
// put the refusal in place the way Linux does produce it: the live server's
// socket file is moved aside and a socket file that refuses every connection
// stands at its path. tmux cannot tell the two apart, and a client that
// unlinks it shows exactly what it would do to the busy server's socket.
// Each test runs its own server on its own socket under a private
// TMUX_TMPDIR.
//
// These tests use only APIs that also exist before the fix, so they build
// (and fail) on the base.

// refusingLiveServer starts a private tmux server with one session, then
// moves its socket file aside and leaves a refusing socket file at the
// socket's path. restore puts the live socket back.
func refusingLiveServer(t *testing.T) (socket, session, path string, restore func()) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	if v := socketTmuxVersionString(""); v == "" {
		t.Skip("tmux version unknown")
	} else if major, minor, _, ok := splitTmuxVersion(v); !ok || major < 3 || (major == 3 && minor < 2) {
		t.Skipf("tmux %s has no -N (needs 3.2+)", v)
	}
	tmp, err := os.MkdirTemp("", "ad3634")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(tmp, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", tmp)
	socket = "i3634"
	session = "work"
	path = filepath.Join(dir, socket)

	if out, err := tmuxExec(socket, "-f", "/dev/null", "new-session", "-d", "-s", session, "sleep 300").CombinedOutput(); err != nil {
		t.Fatalf("starting the private tmux server: %v: %s", err, out)
	}
	pidOut, err := tmuxExec(socket, "display-message", "-p", "#{pid}").Output()
	if err != nil {
		t.Fatalf("reading the private server's pid: %v", err)
	}
	serverPID, err := strconv.Atoi(strings.TrimSpace(string(pidOut)))
	if err != nil {
		t.Fatalf("server pid %q: %v", pidOut, err)
	}

	live := path + ".live"
	if err := os.Rename(path, live); err != nil {
		t.Fatal(err)
	}
	refusingSocketFile(t, path)

	restored := false
	restore = func() {
		if restored {
			return
		}
		restored = true
		// Rename replaces whatever is at path now: the refusing file, or a
		// socket a fallback server created over it.
		if err := os.Rename(live, path); err != nil {
			t.Errorf("restoring the live socket: %v", err)
		}
	}
	t.Cleanup(func() {
		restore()
		// Only this test's private server. Ending its last session lets it
		// exit on its own; the SIGTERM covers a session that would not die.
		_ = tmuxExec(socket, "kill-session", "-t", session).Run()
		if p, err := os.FindProcess(serverPID); err == nil {
			_ = p.Signal(syscall.SIGTERM)
		}
		ResetSocketSessionCacheForTest()
		_ = os.RemoveAll(tmp)
	})
	return socket, session, path, restore
}

// refusingSocketFile binds a unix socket at path that never listens, so
// every connect to it is refused (ECONNREFUSED, as macOS answers a busy
// server). Its descriptor stays open until the test ends, which keeps the
// inode allocated: a socket a tmux client creates after unlinking this one
// cannot reuse its inode number and pass for it.
func refusingSocketFile(t *testing.T, path string) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
		t.Fatal(err)
	}
}

// assertSocketFileKept fails when the file at path is no longer the one
// before was taken from: the client unlinked it and (as tmux does) started
// a server of its own there.
func assertSocketFileKept(t *testing.T, path string, before os.FileInfo, who string) {
	t.Helper()
	now, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("%s removed the socket file of the (busy) live server: %v (#3634)", who, err)
	}
	if !os.SameFile(before, now) {
		t.Fatalf("%s unlinked the socket file of the (busy) live server and started a "+
			"server of its own over it; its sessions are now unreachable (#3634)", who)
	}
}

// TestIssue3634_RefusedControlPipeAttachKeepsLiveSocket is the call site the
// report singles out: the control pipe is how agent-deck reconnects to its
// sessions. A refused attach must fail (and be retried later), never unlink
// the socket, and must not read as "no server" for the session's status.
func TestIssue3634_RefusedControlPipeAttachKeepsLiveSocket(t *testing.T) {
	socket, session, path, restore := refusingLiveServer(t)
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	pipe, err := NewControlPipe(session, socket)
	if err == nil {
		pipe.Close()
		t.Fatal("control pipe attached through a socket that refuses every connection")
	}
	assertSocketFileKept(t, path, before, "the control pipe's attach-session")
	if socketProvenServerless(socket) {
		t.Fatal("a refused attach was recorded as proof that the server is gone: " +
			"status probes would show live sessions as stopped (#3634)")
	}

	// Once the server accepts again, its session is right where it was.
	restore()
	ok, err := ProbeSessionOnSocket(socket, session)
	if err != nil || !ok {
		t.Fatalf("session %q after the refused attach: exists=%v err=%v; want it alive", session, ok, err)
	}
	pipe, err = NewControlPipe(session, socket)
	if err != nil {
		t.Fatalf("control pipe after the server accepts again: %v", err)
	}
	pipe.Close()
}

// TestIssue3634_RefusedKeySenderAttachKeepsLiveSocket covers the key sender's
// control-mode attach (insert mode, session send).
func TestIssue3634_RefusedKeySenderAttachKeepsLiveSocket(t *testing.T) {
	socket, session, path, _ := refusingLiveServer(t)
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	ks, err := OpenKeySender(socket, session)
	if err == nil {
		// A slow handshake is not an error for the key sender; give the
		// client time to exit on its own before judging the socket.
		time.Sleep(500 * time.Millisecond)
		_ = ks.Close()
	}
	assertSocketFileKept(t, path, before, "the key sender's attach-session")
}

// TestIssue3634_InteractiveAttachKeepsLiveSocket covers the interactive
// attach (the TUI's Enter, `session attach`): it is built by attachCmd and
// run on a PTY; here it runs without one, which fails only after tmux has
// connected, so the socket outcome is the same.
func TestIssue3634_InteractiveAttachKeepsLiveSocket(t *testing.T) {
	socket, session, path, _ := refusingLiveServer(t)
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{Name: session, SocketName: socket}
	for _, build := range []func() *exec.Cmd{
		func() *exec.Cmd { return s.attachCmd(t.Context()) },
		func() *exec.Cmd { return s.attachReadOnlyCmd(t.Context()) },
	} {
		cmd := build()
		_ = cmd.Run()
		assertSocketFileKept(t, path, before, strings.Join(cmd.Args, " "))
	}
}

// TestIssue3634_NewSessionOnBusyKnownServerKeepsLiveSocket: when agent-deck
// knows a server is running on the socket (a fresh listing named sessions
// there), Start's new-session must not unlink that server's socket either. It
// fails the start instead; the caller can try again.
func TestIssue3634_NewSessionOnBusyKnownServerKeepsLiveSocket(t *testing.T) {
	socket, session, path, _ := refusingLiveServer(t)
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	ResetSocketSessionCacheForTest()
	// A status pass listed the server a moment ago.
	refreshSocketSessionCache(socket, func(string) (map[string]struct{}, error) {
		return map[string]struct{}{session: {}}, nil
	})

	s := NewSession("issue3634-new", t.TempDir())
	s.SocketName = socket
	startErr := s.Start("")
	// Where the bug is present (the base), Start started a server of its own
	// over the socket path, holding this session; end it so it cannot
	// outlive the test. Where it is fixed, this reaches the refusing socket
	// and fails harmlessly.
	t.Cleanup(func() { _ = tmuxExec(socket, "kill-session", "-t", s.Name).Run() })
	assertSocketFileKept(t, path, before, "Session.Start's new-session")
	if startErr == nil {
		t.Fatal("Start reported success through a socket that refuses every connection")
	}
}

// TestIssue3634_NewSessionStartsFirstServer: without a running server the
// first new-session must still start one (no -N), or no session could ever
// be created.
func TestIssue3634_NewSessionStartsFirstServer(t *testing.T) {
	socket, path := serverlessSocket(t, false)
	ResetSocketSessionCacheForTest()
	t.Cleanup(ResetSocketSessionCacheForTest)
	s := NewSession("issue3634-first", t.TempDir())
	s.SocketName = socket
	if err := s.Start(""); err != nil {
		t.Fatalf("first Start on a socket with no server: %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("no server socket after the first Start: %v", err)
	}
	if ok, err := ProbeSessionOnSocket(socket, s.Name); err != nil || !ok {
		t.Fatalf("session after the first Start: exists=%v err=%v", ok, err)
	}
}

// TestIssue3634_NewSessionAfterKnownServerExited: the listing said a server
// was running, but it has since exited and its socket file is gone. The -N
// new-session fails with "error connecting to ... (No such file or
// directory)"; there is nothing to unlink, so Start retries without -N and
// starts the server.
func TestIssue3634_NewSessionAfterKnownServerExited(t *testing.T) {
	socket, path := serverlessSocket(t, false)
	ResetSocketSessionCacheForTest()
	t.Cleanup(ResetSocketSessionCacheForTest)
	refreshSocketSessionCache(socket, func(string) (map[string]struct{}, error) {
		return map[string]struct{}{"gone": {}}, nil
	})
	calls := logTmuxCalls(t)
	defer func() { assertGuardedThenPlainStart(t, calls) }()
	s := NewSession("issue3634-after", t.TempDir())
	s.SocketName = socket
	if err := s.Start(""); err != nil {
		t.Fatalf("Start after the known server exited: %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("no server socket after Start: %v", err)
	}
	if ok, err := ProbeSessionOnSocket(socket, s.Name); err != nil || !ok {
		t.Fatalf("session after Start: exists=%v err=%v", ok, err)
	}
}
