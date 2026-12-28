//go:build linux

package session

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A real tmux client is refused by a socket that is still bound (bound, not
// accepting: what a full accept queue looks like on macOS). `ownership
// reconcile` asks for --yes only if PaneAttached or PaneCheckErr is set.
func TestIssue3634_RefusedPaneCheckNeedsConfirmation(t *testing.T) {
	skipIfNoTmuxBinary(t)
	base, err := os.MkdirTemp("", "ad3634")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	dir := filepath.Join(base, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", base)
	t.Setenv("TMUX", "")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: filepath.Join(dir, "busy")}); err != nil {
		t.Fatal(err)
	}
	const pid = 5291
	prober := newSessionFakeProber()
	prober.alive(pid, "pane-leader", 1000)
	t.Cleanup(swapOwnershipProbe(t, prober, ownershipSignaler))
	inst := &Instance{ID: sanitizeTestID(t.Name()), tmuxSession: tmux.NewSession("refused", t.TempDir())}
	inst.tmuxSession.SocketName = "busy"
	writeTestReceipt(t, inst.ID, procowner.Member{PID: pid, StartID: "pane-leader", UID: 1000})
	state := inst.ExistsState()
	st := inst.OwnershipStatus()
	if state != tmux.LivenessIndeterminate {
		t.Fatalf("the setup is no refusal: %v", state)
	}
	if !st.PaneAttached && st.PaneCheckErr == nil {
		t.Errorf("reconcile would end the recorded processes without asking, though the server only refused (survivors=%d, reason %q)", len(st.Survivors), st.Reason())
	}
}
