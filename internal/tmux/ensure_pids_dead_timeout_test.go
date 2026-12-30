package tmux

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A probe that cannot answer is not evidence that the process is gone. If
// EnsurePIDsDead treated the timeout as "not ours", it would drop a live pid
// and return success — the exact silent-survivor failure the package exists to
// prevent.
func TestEnsurePIDsDead_ProbeTimeoutIsUnverifiedAndUnsignalled(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ps"),
		[]byte("#!/bin/sh\nexec sleep 30\n"), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	stopAllEscalations()
	previous := procProbeTimeout
	procProbeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { procProbeTimeout = previous })

	err := EnsurePIDsDead([]int{cmd.Process.Pid}, 400*time.Millisecond)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "death unverified",
		"a timed-out probe must not be reported as a successful reap")
	assert.NoError(t, cmd.Process.Signal(syscall.Signal(0)),
		"nothing may be signalled on the strength of an unanswered probe")
}

// Once the walk budget is spent there is no time for a ps probe, but a cheap
// signal-0 check is still enough to tell a dead pid from a live one: a dead pid
// must not inflate the "unverified" list and keep a receipt open.
func TestFilterAliveOurProcesses_PastDeadlineSeparatesDeadFromLive(t *testing.T) {
	dead := exec.Command("/bin/true")
	require.NoError(t, dead.Run())
	deadPID := dead.Process.Pid

	live := exec.Command("/bin/sleep", "30")
	require.NoError(t, live.Start())
	t.Cleanup(func() {
		_ = live.Process.Kill()
		_, _ = live.Process.Wait()
	})

	alive, unverified := filterAliveOurProcesses([]int{deadPID, live.Process.Pid}, time.Now().Add(-time.Second))
	assert.Empty(t, alive)
	assert.NotContains(t, unverified, deadPID, "a dead pid is not unverified")
	assert.Contains(t, unverified, live.Process.Pid, "a live pid with no probe budget is unverified")
}

// kill(pid, 0) has three outcomes, not two. EPERM means the process EXISTS but
// belongs to another UID, and Go preserves that errno; reading it as "gone" is
// how a reap reports success while a captured descendant still runs.
func TestPIDLiveness_ClassifiesSignalZeroOutcomes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want pidLivenessState
	}{
		{"alive", nil, livenessAlive},
		{"gone", syscall.ESRCH, livenessDead},
		{"already reaped", os.ErrProcessDone, livenessDead},
		{"other uid", syscall.EPERM, livenessUnknown},
		{"permission", os.ErrPermission, livenessUnknown},
		{"unrecognised errno", syscall.EIO, livenessUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stopAllEscalations()
			previous := pidSignalZero
			pidSignalZero = func(int) error { return tc.err }
			t.Cleanup(func() { pidSignalZero = previous })

			assert.Equal(t, tc.want, pidLivenessOf(4242))
		})
	}
}

// A captured descendant that runs under another UID is alive and stays alive:
// it may not be signalled, but it also may not be counted as dead.
func TestEnsurePIDsDead_PermissionDeniedIsUnverifiedAndUnsignalled(t *testing.T) {
	child := exec.Command("/bin/sleep", "30")
	require.NoError(t, child.Start())
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_, _ = child.Process.Wait()
	})

	stopAllEscalations()
	previous := pidSignalZero
	pidSignalZero = func(int) error { return syscall.EPERM } // kill(pid, 0) on another UID
	t.Cleanup(func() { pidSignalZero = previous })

	err := EnsurePIDsDead([]int{child.Process.Pid}, 400*time.Millisecond)
	require.Error(t, err, "an EPERM probe disproves nothing, so death is unverified")
	assert.Contains(t, err.Error(), "death unverified")
	assert.Contains(t, err.Error(), strconv.Itoa(child.Process.Pid))
	assert.True(t, pidIsAlive(child.Process.Pid),
		"nothing may be signalled on the strength of an EPERM probe")
}

// The no-budget-left branch does the same classification: an established
// absence is dropped, an unanswerable probe is kept as unverified.
func TestFilterAliveOurProcesses_PastDeadlineKeepsPermissionDeniedPIDs(t *testing.T) {
	stopAllEscalations()
	previous := pidSignalZero
	pidSignalZero = func(pid int) error {
		if pid == 4242 {
			return syscall.EPERM
		}
		return syscall.ESRCH
	}
	t.Cleanup(func() { pidSignalZero = previous })

	alive, unverified := filterAliveOurProcesses([]int{4242, 4343}, time.Now().Add(-time.Second))
	assert.Empty(t, alive)
	assert.Equal(t, []int{4242}, unverified,
		"EPERM must stay unverified; only an established absence may be dropped")
}

// stubbedPaneTreeSession returns a Session whose `list-panes` reports panePID
// and whose `pgrep` never answers, with the probe bounds shortened so the walk
// times out in a test rather than in three seconds.
func stubbedPaneTreeSession(t *testing.T, panePID int) *Session {
	t.Helper()

	dir := t.TempDir()
	writeFakeTmux(t, dir, fmt.Sprintf(`case "$*" in
  *list-panes*) printf '%%s\n' %d ;;
esac
exit 0
`, panePID))
	if err := os.WriteFile(filepath.Join(dir, "pgrep"),
		[]byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatalf("write blocking pgrep: %v", err)
	}

	stopAllEscalations()
	previousTimeout, previousBudget := procProbeTimeout, procProbeBudget
	procProbeTimeout = 100 * time.Millisecond
	procProbeBudget = 300 * time.Millisecond
	t.Cleanup(func() {
		procProbeTimeout = previousTimeout
		procProbeBudget = previousBudget
	})

	return &Session{Name: "agentdeck-pane-tree-stall", SocketName: DefaultSocketName()}
}

// The pids found before the walk timed out must be kept, and the incomplete
// discovery must be reported — not swallowed as if the tree were fully known.
func TestPaneProcessTree_ReportsIncompleteWalk(t *testing.T) {
	const panePID = 4242
	s := stubbedPaneTreeSession(t, panePID)

	gotPane, gotPIDs, err := s.paneProcessTree()
	require.Error(t, err)
	assert.ErrorIs(t, err, errPaneTreeIncomplete)
	assert.Equal(t, panePID, gotPane)
	assert.Contains(t, gotPIDs, panePID, "the pids discovered before the timeout must be kept")
}

// The synchronous teardown result must carry an incomplete discovery: the pids
// it found are escalated, but a descendant the walk never saw was never
// signalled, so the teardown cannot be reported as clean.
func TestKillAndWait_ReportsIncompleteTreeDiscovery(t *testing.T) {
	child := exec.Command("/bin/sleep", "30")
	require.NoError(t, child.Start())
	reaped := make(chan struct{})
	go func() {
		_, _ = child.Process.Wait()
		close(reaped)
	}()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		<-reaped
	})

	s := stubbedPaneTreeSession(t, child.Process.Pid)

	err := s.KillAndWait()
	require.Error(t, err, "a partial tree must not read as a clean teardown")
	assert.ErrorIs(t, err, errPaneTreeIncomplete)
	assert.True(t, waitForDeath(child.Process.Pid, survivalGrace),
		"the pids the walk did find must still be escalated")
}

// A failed initial discovery is not fatal — there is nothing to escalate — but
// it may not be silent either: a descendant the probe never saw survives the
// teardown, and a successful kill-session must not be the only record of it.
func TestKillAndWait_LogsFailedInitialDiscovery(t *testing.T) {
	dir := t.TempDir()
	writeFakeTmux(t, dir, `case "$*" in
  *list-panes*) echo "can't find session" >&2; exit 1 ;;
esac
exit 0
`)

	stopAllEscalations()
	buf := &bytes.Buffer{}
	previous := respawnLog
	respawnLog = slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { respawnLog = previous })

	s := &Session{Name: "agentdeck-discovery-failed", SocketName: DefaultSocketName()}
	if err := s.KillAndWait(); err != nil {
		t.Fatalf("an unenumerable tree is not a teardown failure on its own: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "pane_process_tree_probe_failed") {
		t.Fatalf("failed discovery was not logged; log:\n%s", out)
	}
	if !strings.Contains(out, "agentdeck-discovery-failed") {
		t.Fatalf("the warning must name the session; log:\n%s", out)
	}
}
