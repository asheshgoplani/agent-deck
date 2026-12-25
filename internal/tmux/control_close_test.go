package tmux

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stdinLog records what is written to a control client and whether the client
// had already left when its stdin was closed.
type stdinLog struct {
	io.WriteCloser
	pid int

	mu            sync.Mutex
	writes        []string
	closed        bool
	closedAfterIt bool // the client was gone before stdin was closed
}

func (l *stdinLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	l.writes = append(l.writes, strings.TrimSpace(string(b)))
	l.mu.Unlock()
	return l.WriteCloser.Write(b)
}

func (l *stdinLog) Close() error {
	l.mu.Lock()
	if !l.closed {
		l.closed = true
		// A zombie counts as gone: the client itself has exited.
		state := procState(l.pid)
		l.closedAfterIt = state == "" || state == "Z"
	}
	l.mu.Unlock()
	return l.WriteCloser.Close()
}

// procState returns ps's state letter for pid, or "" when it is gone.
func procState(pid int) string {
	out, err := exec.Command("ps", "-o", "stat=", "-p", fmt.Sprint(pid)).Output()
	if s := strings.TrimSpace(string(out)); err == nil && s != "" {
		return s[:1]
	}
	return ""
}

func isolatedTmux(t *testing.T, socket string, args ...string) string {
	t.Helper()
	out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput()
	require.NoError(t, err, "tmux %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func clientNames(t *testing.T, socket string) []string {
	t.Helper()
	names := strings.Fields(isolatedTmux(t, socket, "list-clients", "-F", "#{client_name}"))
	sort.Strings(names)
	return names
}

func serverPID(t *testing.T, socket string) int {
	t.Helper()
	var pid int
	_, err := fmt.Sscan(isolatedTmux(t, socket, "display-message", "-p", "#{pid}"), &pid)
	require.NoError(t, err)
	require.Greater(t, pid, 1)
	return pid
}

// Closing stdin while output is queued for the client can abort the whole
// tmux server (#3783): the client has to leave by command first.
func TestControlPipeClose_LeavesByCommandBeforeStdinCloses(t *testing.T) {
	requireTmux(t)
	socket, target := makeIsolatedServer(t)
	checkLeavesByCommand(t, func() (int, *stdinLog, func()) {
		cp, err := NewControlPipe(target, socket)
		require.NoError(t, err)
		pid := cp.cmd.Process.Pid
		log := &stdinLog{WriteCloser: cp.stdin, pid: pid}
		cp.stdin = log
		return pid, log, cp.Close
	})
	assert.Empty(t, clientNames(t, socket))
}

func TestKeySenderClose_LeavesByCommandBeforeStdinCloses(t *testing.T) {
	requireTmux(t)
	socket, target := makeIsolatedServer(t)
	checkLeavesByCommand(t, func() (int, *stdinLog, func()) {
		ks, err := OpenKeySender(socket, target)
		require.NoError(t, err)
		k := ks.(*localKeySender)
		pid := k.cmd.Process.Pid
		log := &stdinLog{WriteCloser: k.stdin, pid: pid}
		k.stdin = log
		return pid, log, func() {
			require.NoError(t, k.Close())
			require.Error(t, k.SendEnter(), "no key may follow the detach")
		}
	})
	assert.Empty(t, clientNames(t, socket))
}

// checkLeavesByCommand closes a control client and wants it gone before its
// stdin is closed. On a machine so busy that one try takes longer than the
// grace, the client is allowed another try.
func checkLeavesByCommand(t *testing.T, open func() (pid int, log *stdinLog, closeIt func())) {
	t.Helper()
	for try := 1; ; try++ {
		pid, log, closeIt := open()
		start := time.Now()
		closeIt()
		slow := time.Since(start) >= 150*time.Millisecond
		require.Equal(t, []string{fmt.Sprintf("detach-client -t client-%d", pid)}, log.writes)
		if log.closedAfterIt {
			return
		}
		if !slow || try == 5 {
			t.Fatal("stdin was closed while the client was still attached")
		}
	}
}

// A person's terminal and the other pipes on the same session stay.
func TestControlPipeClose_DetachesOnlyItself(t *testing.T) {
	requireTmux(t)
	socket, target := makeIsolatedServer(t)

	person := exec.Command("tmux", "-L", socket, "attach-session", "-t", target)
	person.Env = append(os.Environ(), "TERM=xterm-256color")
	term, err := pty.Start(person)
	require.NoError(t, err)
	go func() { _, _ = io.Copy(io.Discard, term) }()
	t.Cleanup(func() {
		_ = person.Process.Kill()
		_ = person.Wait()
		_ = term.Close()
	})
	require.Eventually(t, func() bool { return len(clientNames(t, socket)) == 1 }, 5*time.Second, 20*time.Millisecond)

	var pipes []*ControlPipe
	for range 4 {
		cp, err := NewControlPipe(target, socket)
		require.NoError(t, err)
		t.Cleanup(cp.Close)
		pipes = append(pipes, cp)
	}
	before := clientNames(t, socket)
	require.Len(t, before, 5)
	// The person typed last: an unnamed detach would pick their terminal.
	_, _ = term.WriteString("x")
	time.Sleep(50 * time.Millisecond)

	mine := fmt.Sprintf("client-%d", pipes[1].cmd.Process.Pid)
	pipes[1].Close()

	want := make([]string, 0, 4)
	for _, n := range before {
		if n != mine {
			want = append(want, n)
		}
	}
	assert.Equal(t, want, clientNames(t, socket))
	for i, cp := range pipes {
		if i == 1 {
			continue
		}
		_, err := cp.SendCommand("display-message -p ok")
		assert.NoError(t, err, "pipe %d must still work", i)
	}
}

// A command waiting for its reply gets an error as soon as the pipe closes,
// and none is written after the detach.
func TestControlPipeClose_EndsPendingCommandAndRefusesNewOnes(t *testing.T) {
	requireTmux(t)
	socket, target := makeIsolatedServer(t)
	cp, err := NewControlPipe(target, socket)
	require.NoError(t, err)
	pid := cp.cmd.Process.Pid
	log := &stdinLog{WriteCloser: cp.stdin, pid: pid}
	cp.stdin = log
	server := serverPID(t, socket)
	require.NoError(t, syscall.Kill(server, syscall.SIGSTOP))
	t.Cleanup(func() { _ = syscall.Kill(server, syscall.SIGCONT) })

	// One command waits for its reply, five more wait for their turn.
	errs := make(chan error, 6)
	for range 6 {
		go func() { _, err := cp.SendCommand("display-message -p late"); errs <- err }()
	}
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	closed := make(chan struct{})
	go func() { cp.Close(); close(closed) }()
	for range 6 {
		select {
		case err := <-errs:
			assert.Error(t, err)
		case <-time.After(time.Second):
			t.Fatal("a pending command still hangs after Close")
		}
	}
	assert.Less(t, time.Since(start), 300*time.Millisecond, "pending commands must end at once")
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("Close hangs on a server that does not answer")
	}
	assert.Less(t, time.Since(start), 1500*time.Millisecond)

	log.mu.Lock()
	defer log.mu.Unlock()
	require.NotEmpty(t, log.writes)
	assert.Equal(t, fmt.Sprintf("detach-client -t client-%d", pid), log.writes[len(log.writes)-1], "the detach must be the last thing written")
	assert.Len(t, log.writes, 2, "one pending command, then the detach: %v", log.writes)
}

// A full stdin (tmux reads nothing any more) must not hold Close up.
func TestControlPipeClose_BlockedWriteDoesNotHang(t *testing.T) {
	requireTmux(t)
	socket, target := makeIsolatedServer(t)
	cp, err := NewControlPipe(target, socket)
	require.NoError(t, err)
	pid := cp.cmd.Process.Pid
	// The server reads the client's stdin itself; stopped, the pipe fills up.
	server := serverPID(t, socket)
	require.NoError(t, syscall.Kill(server, syscall.SIGSTOP))
	t.Cleanup(func() { _ = syscall.Kill(server, syscall.SIGCONT) })
	blocked := make(chan error, 1)
	go func() {
		_, err := cp.SendCommand("display-message -p " + strings.Repeat("x", 1<<20))
		blocked <- err
	}()
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	done := make(chan struct{})
	go func() { cp.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close hangs behind a blocked write")
	}
	assert.Less(t, time.Since(start), 1500*time.Millisecond)
	assert.Error(t, <-blocked)
	assert.Contains(t, []string{"", "Z"}, procState(pid))
}

// The reader takes everything tmux still sends before Close returns.
func TestControlPipeClose_ReadsToTheEnd(t *testing.T) {
	requireTmux(t)
	socket, target := makeIsolatedServer(t)
	cp, err := NewControlPipe(target, socket)
	require.NoError(t, err)
	cp.Close()
	select {
	case <-cp.Done():
	default:
		t.Fatal("Close returned before the reader had finished")
	}
}

func openPipes(t *testing.T, n int) (*PipeManager, string) {
	t.Helper()
	requireTmux(t)
	socket, _ := makeIsolatedServer(t)
	pm := NewPipeManager(context.Background(), nil)
	t.Cleanup(pm.Close)
	for i := range n {
		name := fmt.Sprintf("s%d", i)
		isolatedTmux(t, socket, "new-session", "-d", "-s", name, "sleep 600")
		require.NoError(t, pm.Connect(name, socket))
	}
	require.Len(t, clientNames(t, socket), n)
	return pm, socket
}

// Quitting with many pipes and a server that does not answer takes as long as
// one pipe, not as long as all of them.
func TestPipeManagerClose_ClosesAtTheSameTime(t *testing.T) {
	pm, socket := openPipes(t, 20)
	server := serverPID(t, socket)
	require.NoError(t, syscall.Kill(server, syscall.SIGSTOP))
	t.Cleanup(func() { _ = syscall.Kill(server, syscall.SIGCONT) })
	start := time.Now()
	pm.Close()
	took := time.Since(start)
	t.Logf("20 pipes, stopped server: %v", took)
	assert.Less(t, took, controlCloseLimit+500*time.Millisecond)
}

func TestPipeManagerClose_ConnectAfterwardsStartsNothing(t *testing.T) {
	pm, socket := openPipes(t, 1)
	pm.Close()
	require.Error(t, pm.Connect("s0", socket))
	assert.Empty(t, clientNames(t, socket))
}

// CloseControlClients takes every control client of this process, whoever
// opened it, starts none until reopen, and then lets them come back.
func TestCloseControlClients_ClosesAllAndHoldsNewOnes(t *testing.T) {
	pm, socket := openPipes(t, 3)
	ks, err := OpenKeySender(socket, "s0")
	require.NoError(t, err)
	loose, err := NewControlPipe("s1", socket)
	require.NoError(t, err)
	require.Len(t, clientNames(t, socket), 5)

	isolatedTmux(t, socket, "new-session", "-d", "-s", "fresh", "sleep 600")
	reopen := CloseControlClients()
	t.Cleanup(reopen)

	assert.Empty(t, clientNames(t, socket))
	assert.False(t, loose.IsAlive())
	assert.Error(t, ks.SendEnter())
	require.ErrorIs(t, pm.Connect("fresh", socket), errControlClientsHeld)
	_, err = OpenKeySender(socket, "s0")
	require.ErrorIs(t, err, errControlClientsHeld)
	assert.Empty(t, clientNames(t, socket))

	reopen()
	require.NoError(t, pm.Connect("fresh", socket), "a hold must not count as a failed connect")
	assert.True(t, pm.IsConnected("fresh"))
}

// A pipe that is still connecting when the process leaves is closed too.
func TestCloseControlClients_TakesOneThatIsStillConnecting(t *testing.T) {
	requireTmux(t)
	socket, target := makeIsolatedServer(t)
	server := serverPID(t, socket)
	require.NoError(t, syscall.Kill(server, syscall.SIGSTOP))
	cont := func() { _ = syscall.Kill(server, syscall.SIGCONT) }
	t.Cleanup(cont)
	opened := make(chan error, 1)
	go func() {
		cp, err := NewControlPipe(target, socket)
		if err == nil {
			cp.Close()
		}
		opened <- err
	}()
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	t.Cleanup(CloseControlClients())
	assert.Less(t, time.Since(start), controlCloseLimit+500*time.Millisecond)
	select {
	case err := <-opened:
		assert.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("the connecting pipe was left open")
	}
	cont()
	assert.Empty(t, clientNames(t, socket))
}
