package session

// Issue #3264: after a fleet refresh (an idle build refresh, which is a
// restart) a healthy Claude session sitting at its prompt read
// status: error with substate: idle-at-empty-prompt.
//
// restart() takes the spawn lock first and only then kills the old Claude
// (respawn-pane -k, then the ownership reap). The old process writes its
// SessionEnd ("dead") while it exits, so that record is always dated after the
// new spawn began, and the #2853 rule (HookDeadFromEarlierSpawn) keeps it as
// the new process's own exit. When it lands after the new process's
// SessionStart it is the last record in the hook file, and the hook fast path
// read "dead" as error for the whole freshness window, although the resumed
// process is alive at its prompt. The transition daemon already holds the
// notice back while the restart token lives (judgeRestart, restartOldExit);
// the status itself had no such rule, and once the daemon spends the token on
// the boot, its notice goes out as well.

import (
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// deadPID returns the pid of a process that has already exited and been
// reaped.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	require.NoError(t, cmd.Run())
	return cmd.Process.Pid
}

func TestIssue3264_RestartOldSessionEndDoesNotReadError(t *testing.T) {
	skipIfNoTmuxBinary(t)
	t.Setenv("TMUX", "")
	const profile = "_test-issue3264"
	d, storage := bootstrapDaemonProfile(t, profile)
	t.Cleanup(d.Flush)

	inst := NewInstanceWithTool("child", t.TempDir(), "claude")
	inst.CreatedAt = time.Now().Add(-time.Hour)
	inst.TmuxSocketName = "issue3264-" + inst.ID
	inst.tmuxSession.SocketName = inst.TmuxSocketName
	t.Cleanup(func() { _ = inst.Kill() })
	inst.Status = StatusWaiting
	require.NoError(t, storage.SaveWithGroups([]*Instance{inst}, nil))

	sample := func() Status {
		t.Helper()
		loaded, err := storage.Load()
		require.NoError(t, err)
		require.Len(t, loaded, 1)
		require.NoError(t, loaded[0].UpdateStatus())
		return loaded[0].GetStatusThreadSafe()
	}

	const stubPane = `sh -c 'printf "Claude Code stub\n> "; exec sleep 3600'`
	now := time.Now()
	tokAt := now.Add(-10 * time.Second)

	// The restart of the child idle at its prompt: the token names the pane
	// pid it kills (gone by now), the spawn began under the lock, the resumed
	// process runs in the pane, and the restart records its pid.
	oldPID := deadPID(t)
	writeRestartFile(inst.ID, ".json", restartToken{At: tokAt, Tool: "claude", OldPID: oldPID, Signal: "turn-before-restart"})
	require.NoError(t, inst.tmuxSession.Start(stubPane))
	MarkInstanceSpawnedForTest(inst.ID, tokAt.Add(time.Second))
	markRestartSpawned(inst, tokAt.Add(2*time.Second))
	recordRestartSwap(inst, oldPID, tokAt)
	tok, ok := readRestartToken(inst.ID)
	require.True(t, ok)
	require.Greater(t, tok.NewPID, 0, "the restart recorded the resumed process")
	require.True(t, restartPIDAlive(tok.NewPID))

	// The resumed process's SessionStart, then the old process's SessionEnd
	// landing over it.
	writeIssue2853Hook(t, inst.ID, "waiting", "SessionStart", tokAt.Add(3*time.Second))
	require.NotEqual(t, StatusError, sample(), "resumed process at its prompt")
	writeIssue2853Hook(t, inst.ID, "dead", "SessionEnd", tokAt.Add(4*time.Second))
	got := sample()
	require.NotEqual(t, StatusError, got, "the old process's SessionEnd read as an error of the resumed process (token live)")

	// The daemon judged the boot and spent the token; the same SessionEnd is
	// still the old process's.
	clearRestartToken(inst.ID)
	// The daemon's token sweep runs on every pass and must leave the swap
	// record alone.
	d.sweepRestartTokens(profile, map[string]*Instance{}, map[string]string{}, time.Now())
	got = sample()
	require.NotEqual(t, StatusError, got, "the old process's SessionEnd read as an error of the resumed process (token spent)")
	require.Contains(t, []Status{StatusWaiting, StatusIdle}, got)

	// The process the restart started is gone (the pane runs another one
	// now): a SessionEnd is no longer provably the old process's, and reads
	// error as before (#2853).
	require.NoError(t, inst.tmuxSession.RespawnPane(stubPane))
	require.Eventually(t, func() bool { return !restartPIDAlive(tok.NewPID) }, 5*time.Second, 50*time.Millisecond)
	writeIssue2853Hook(t, inst.ID, "dead", "SessionEnd", time.Now())
	require.Equal(t, StatusError, sample(), "a SessionEnd once the restarted process is gone still reads error")
}
