package main

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/testutil/multiclienttmux"
)

func listedClientPIDs(socket string) string {
	out, _ := exec.Command("tmux", "-L", socket, "list-clients", "-F", "#{client_pid}").Output()
	return string(out)
}

// #3526: `session focus --remote <r> <id> --attach` with the TUI paused in a
// local attach on an isolated socket ([tmux] socket_name = "agent-deck"
// style, no default server). The production detacher must detach the
// recorded client and the command must succeed.
func TestRouteRemoteFocus_AttachDetachesTUIClientOnNamedSocket_Issue3526(t *testing.T) {
	h := multiclienttmux.NewNamed(t, "agentdeck_local")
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
	t.Cleanup(func() { _ = p.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pid := strconv.Itoa(cmd.Process.Pid)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(listedClientPIDs(h.SocketName), pid) {
		if time.Now().After(deadline) {
			t.Fatalf("client %s never attached", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}

	db := newTempStateDB(t)
	_ = session.WriteTUIAttach(db, session.TUIAttach{Socket: h.SocketName, ClientPID: cmd.Process.Pid})
	if err := routeRemoteFocus(db, "box", "r-1", time.Now().UnixNano(), true, fakeRemotes("box"), tmuxPIDDetacher{}); err != nil {
		t.Fatalf("routeRemoteFocus --attach: %v", err)
	}
	if raw, _ := session.ReadFocusRequest(db); raw == "" {
		t.Fatal("the request must be written")
	}
	deadline = time.Now().Add(5 * time.Second)
	for strings.Contains(listedClientPIDs(h.SocketName), pid) {
		if time.Now().After(deadline) {
			t.Fatalf("TUI client %s is still attached", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type failingPIDDetacher struct{ err error }

func (f failingPIDDetacher) detachClient(string, int) (bool, error) { return false, f.err }

// When the detach does fail, the CLI error says the request was saved and
// what to do, and keeps the tmux cause, instead of a bare "exit status 1".
func TestRouteRemoteFocus_DetachFailureNamesCause_Issue3526(t *testing.T) {
	db := newTempStateDB(t)
	_ = session.WriteTUIAttach(db, session.TUIAttach{Socket: "agent-deck", ClientPID: 42})
	cause := errors.New("tmux -L agent-deck detach-client -t /dev/ttys003: exit status 1: can't find client")
	err := routeRemoteFocus(db, "box", "r-1", time.Now().UnixNano(), true, fakeRemotes("box"), failingPIDDetacher{err: cause})
	if err == nil {
		t.Fatal("want an error")
	}
	if !errors.Is(err, cause) {
		t.Fatalf("error %v does not wrap the tmux cause", err)
	}
	for _, want := range []string{"box", "r-1", "saved", "agent-deck", "42"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err.Error(), want)
		}
	}
	if raw, _ := session.ReadFocusRequest(db); raw == "" {
		t.Fatal("the request must still be written")
	}
}
