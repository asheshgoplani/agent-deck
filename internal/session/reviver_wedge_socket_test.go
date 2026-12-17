package session

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// wedgeRemedyOnSocket drives two sessions on socketName into open circuits
// and returns the remedy of the reviver_tmux_wedge_suspected warning.
func wedgeRemedyOnSocket(t *testing.T, socketName string) string {
	t.Helper()
	b, _, h := newTestBreaker()
	calls := 0
	r := wedgedReviver(b, &calls)
	a := newReviverTestInstance("a", StatusError)
	c := newReviverTestInstance("c", StatusError)
	a.TmuxSocketName, c.TmuxSocketName = socketName, socketName
	for i := 0; i < 5; i++ {
		sweep(r, []*Instance{a, c})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	remedy, found := "", false
	for _, rec := range h.recs {
		if rec.Message != "reviver_tmux_wedge_suspected" {
			continue
		}
		found = true
		rec.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "remedy" {
				remedy = attr.Value.String()
			}
			return true
		})
	}
	if !found {
		t.Fatal("no reviver_tmux_wedge_suspected warning was logged")
	}
	return remedy
}

// wedgeSocketPath is where tmux resolves `-L name` under the test's
// TMUX_TMPDIR. The directory is created; the socket is not.
func wedgeSocketPath(t *testing.T, name string) string {
	t.Helper()
	tmp, err := os.MkdirTemp("", "wdg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	t.Setenv("TMUX_TMPDIR", tmp)
	dir := filepath.Join(tmp, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, name)
}

// assertNoDestructiveAdvice fails on any advice that ends a tmux server or
// picks processes by name.
func assertNoDestructiveAdvice(t *testing.T, remedy string) {
	t.Helper()
	for _, banned := range []string{"pkill", "killall", "kill-server", "kill -9", "kill -KILL", "pgrep", "grep", "ps -"} {
		if strings.Contains(remedy, banned) {
			t.Errorf("wedge remedy contains %q: %q", banned, remedy)
		}
	}
}

// TestWedgeRemedy_SocketPresent_AdvisesRetryOnly: the socket file is still
// there, so nothing proves it was lost. A busy server gives the same failed
// listing with its socket intact, and SIGUSR1 to a server whose path is still
// occupied re-creates (unlinks, then binds) the listener at that path. The
// advice must be wait and retry, with no signal at all (#3634 review).
func TestWedgeRemedy_SocketPresent_AdvisesRetryOnly(t *testing.T) {
	path := wedgeSocketPath(t, "wedge-present")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	tmux.RecordServerPID("wedge-present", os.Getpid())

	remedy := wedgeRemedyOnSocket(t, "wedge-present")
	assertNoDestructiveAdvice(t, remedy)
	for _, banned := range []string{"USR1", "kill -", "removed", "missing"} {
		if strings.Contains(remedy, banned) {
			t.Errorf("socket %s exists, but the remedy says %q: %q", path, banned, remedy)
		}
	}
	if !strings.Contains(remedy, "retry") || !strings.Contains(remedy, path) {
		t.Errorf("remedy for an existing socket should name it (%s) and advise waiting and retrying: %q", path, remedy)
	}
}

// TestWedgeRemedy_SocketMissingKnownServerPID_AdvisesUSR1ToThatPID: the
// socket file is verifiably gone and agent-deck recorded the pid of the tmux
// server that answered on that socket, so `kill -USR1 <that pid>` is the
// recovery: the server recreates its socket and every session comes back.
func TestWedgeRemedy_SocketMissingKnownServerPID_AdvisesUSR1ToThatPID(t *testing.T) {
	path := wedgeSocketPath(t, "wedge-missing-known")
	pid := os.Getpid() // a pid that is certainly running
	tmux.RecordServerPID("wedge-missing-known", pid)

	remedy := wedgeRemedyOnSocket(t, "wedge-missing-known")
	assertNoDestructiveAdvice(t, remedy)
	want := fmt.Sprintf("kill -USR1 %d", pid)
	if !strings.Contains(remedy, want) {
		t.Errorf("socket %s is missing and its server pid %d is known; remedy should say %q: %q", path, pid, want, remedy)
	}
	if !strings.Contains(remedy, "tmux server pid") {
		t.Errorf("remedy should say the pid is the tmux SERVER pid for that socket: %q", remedy)
	}
	if !strings.Contains(remedy, path) {
		t.Errorf("remedy should name the missing socket %s: %q", path, remedy)
	}
}

// TestWedgeRemedy_SocketMissingUnknownServerPID_NoKillCommand: the socket is
// gone but no server pid was ever recorded for it. Naming no pid, the remedy
// must not hand out any kill command (a guessed pid could be anything).
func TestWedgeRemedy_SocketMissingUnknownServerPID_NoKillCommand(t *testing.T) {
	path := wedgeSocketPath(t, "wedge-missing-unknown")

	remedy := wedgeRemedyOnSocket(t, "wedge-missing-unknown")
	assertNoDestructiveAdvice(t, remedy)
	for _, banned := range []string{"kill -", "USR1 <"} {
		if strings.Contains(remedy, banned) {
			t.Errorf("no server pid is known for %s, but the remedy says %q: %q", path, banned, remedy)
		}
	}
	if !strings.Contains(remedy, "unknown") || !strings.Contains(remedy, path) {
		t.Errorf("remedy should say the socket %s is missing and the server pid is unknown: %q", path, remedy)
	}
}

// TestWedgeRemedy_SocketMissingRecordedPIDGone_NoKillCommand: the recorded
// server pid no longer exists, so it is not that server any more and a
// signal to it could reach whatever reuses the number.
func TestWedgeRemedy_SocketMissingRecordedPIDGone_NoKillCommand(t *testing.T) {
	path := wedgeSocketPath(t, "wedge-missing-gone")
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot run true: %v", err)
	}
	tmux.RecordServerPID("wedge-missing-gone", cmd.ProcessState.Pid())

	remedy := wedgeRemedyOnSocket(t, "wedge-missing-gone")
	assertNoDestructiveAdvice(t, remedy)
	if strings.Contains(remedy, "kill -") {
		t.Errorf("the recorded server pid for %s is gone, but the remedy has a kill command: %q", path, remedy)
	}
}
