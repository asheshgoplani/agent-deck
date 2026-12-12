package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/asheshgoplani/agent-deck/internal/testutil/multiclienttmux"
)

// attachTestClient attaches a real tmux client to the harness session in a
// pty, the way the TUI's local attach does, and returns its pid once the
// server lists it.
func attachTestClient(t *testing.T, h *multiclienttmux.Harness) int {
	t.Helper()
	cmd := exec.Command("tmux", "-u", "-L", h.SocketName, "attach-session", "-t", h.SessionName)
	cmd.Env = append(cmd.Environ(), "TERM=xterm-256color")
	p, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatalf("attach client: %v", err)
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
	pid := cmd.Process.Pid
	if !waitFor(5*time.Second, func() bool { return clientListed(h.SocketName, pid) }) {
		t.Fatalf("client pid %d never showed up in list-clients", pid)
	}
	return pid
}

func clientListed(socket string, pid int) bool {
	out, err := exec.Command("tmux", "-L", socket, "list-clients", "-F", "#{client_pid}").Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == strconv.Itoa(pid) {
			return true
		}
	}
	return false
}

// #3526: `session focus --remote <r> <id> --attach` detaches the TUI's own
// client by pid on the socket the TUI recorded. With an isolated
// [tmux] socket_name (and no server on the default socket) that detach
// failed with a bare "exit status 1": the argv was `detach-client -c <name>`,
// and detach-client has no -c flag (its target client is -t).
func TestDetachClientByPID_NamedSocket_Issue3526(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "agentdeck_3526")
	pid := attachTestClient(t, h)

	detached, err := DetachClientByPID(h.SocketName, pid)
	if err != nil {
		t.Fatalf("DetachClientByPID(%q, %d) error: %v", h.SocketName, pid, err)
	}
	if !detached {
		t.Fatalf("DetachClientByPID(%q, %d) = false, want true", h.SocketName, pid)
	}
	if !waitFor(5*time.Second, func() bool { return !clientListed(h.SocketName, pid) }) {
		t.Fatalf("client %d is still attached after the detach", pid)
	}
}

// The local cross-socket path (`session focus <id> --attach` when the target
// lives on another socket) used the same `detach-client -c` argv. A socket
// with no server (the reporter's default socket, or a stale one) is skipped,
// not an error.
func TestDetachClientsOnSockets_NamedSocketAndDeadSocket_Issue3526(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "agentdeck_3526_sweep")
	pid := attachTestClient(t, h)

	dead := "ad-3526-no-server-" + strconv.Itoa(os.Getpid())
	detached, err := DetachClientsOnSockets(dead, h.SocketName)
	if err != nil {
		t.Fatalf("DetachClientsOnSockets error: %v", err)
	}
	if !detached {
		t.Fatal("DetachClientsOnSockets = false, want true")
	}
	if !waitFor(5*time.Second, func() bool { return !clientListed(h.SocketName, pid) }) {
		t.Fatalf("client %d is still attached after the sweep", pid)
	}
}

// When tmux does refuse the detach, the error must say which tmux command
// failed on which socket and what tmux printed, not a bare "exit status 1".
// A fake tmux binary for the socket lists one client and fails the detach.
func TestDetachClientByPID_ErrorNamesCommandSocketAndStderr_Issue3526(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv")
	fake := filepath.Join(dir, "faketmux")
	script := "#!/bin/sh\n" +
		"echo \"$*\" >> '" + argvLog + "'\n" +
		"for a in \"$@\"; do\n" +
		"  case \"$a\" in\n" +
		"    list-clients) echo '0|4242|/dev/pts/9'; exit 0 ;;\n" +
		"    detach-client) echo \"can't find client: /dev/pts/9\" >&2; exit 1 ;;\n" +
		"  esac\n" +
		"done\n" +
		"exit 0\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	const socket = "ad-3526-fake"
	SetSocketBinaries(map[string]string{socket: fake})
	t.Cleanup(func() { SetSocketBinaries(nil) })

	detached, err := DetachClientByPID(socket, 4242)
	if err == nil {
		t.Fatal("want an error from the failing detach")
	}
	if detached {
		t.Fatal("detached = true on a failed detach")
	}
	msg := err.Error()
	for _, want := range []string{"detach-client", "-L " + socket, "/dev/pts/9", "can't find client"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not mention %q", msg, want)
		}
	}
	logged, _ := os.ReadFile(argvLog)
	if !strings.Contains(string(logged), "detach-client -t /dev/pts/9") {
		t.Errorf("detach argv = %q, want detach-client -t /dev/pts/9", logged)
	}
}
