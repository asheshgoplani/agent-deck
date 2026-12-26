package session

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

// Cache the pane tree, then replace agy in-place with a different process
// holding a different lock at the same PID. A stale snapshot alone would
// identify its lock as agy's.
func TestAntigravityRechecksLockOwner(t *testing.T) {
	_, i := startLiveAgy(t)
	pass := &StatusUpdatePass{}
	require.NoError(t, pass.processes().err)
	switchLiveAgy(t, i, "replaced")
	i.mu.Lock()
	i.syncHookFastPathMetadataLocked(pass)
	i.mu.Unlock()
	require.Equal(t, "conv-old", i.AntigravitySessionID)
}

func TestAntigravityPresenceLocks(t *testing.T) {
	s, i := startLiveAgy(t)
	switchLiveAgy(t, i, "bad id")
	require.Equal(t, "conv-old", i.SyncAntigravitySessionID())
	switchLiveAgy(t, i, "deleted")
	require.Equal(t, "conv-old", i.SyncAntigravitySessionID())
	switchLiveAgy(t, i, "unrelated")
	switchLiveAgy(t, i, "conv-new")
	i.UpdateAntigravitySession()
	require.Equal(t, "conv-new", i.AntigravitySessionID)
	require.Equal(t, "conv-new", reloadLiveAgy(t, s).AntigravitySessionID)
	switchLiveAgy(t, i, "conv-next")
	i.UpdateAntigravitySession()
	require.Equal(t, "conv-new", i.AntigravitySessionID, "immediate ticks back off")
	require.Equal(t, "conv-next", i.SyncAntigravitySessionID())
	switchLiveAgy(t, i, "ambiguous")
	switchLiveAgy(t, i, "conv-other")
	require.Equal(t, "conv-next", i.SyncAntigravitySessionID())
}

func TestAntigravitySwitchAfterExplicitChoice(t *testing.T) {
	_, i := startLiveAgy(t)
	_, post, err := SetField(i, FieldAntigravitySessionID, "chosen", nil)
	require.NoError(t, err)
	if post != nil {
		post()
	}
	require.Equal(t, "chosen", i.SyncAntigravitySessionID())
	switchLiveAgy(t, i, "conv-later")
	require.Equal(t, "conv-later", i.SyncAntigravitySessionID())
}

func TestAntigravityLockScope(t *testing.T) {
	_, i := startLiveAgy(t)
	switchLiveAgy(t, i, "parent")
	i.antigravityForkParentID = "parent"
	require.Equal(t, "conv-old", i.SyncAntigravitySessionID())
	switchLiveAgy(t, i, "child")
	i.SSHHost = "remote"
	require.Equal(t, "conv-old", i.SyncAntigravitySessionID())
	i.SSHHost = ""
	i.Sandbox = &SandboxConfig{Enabled: true}
	require.Equal(t, "conv-old", i.SyncAntigravitySessionID())
	i.Sandbox = nil
	require.Equal(t, "child", i.SyncAntigravitySessionID())
}

func BenchmarkUpdateAntigravitySession_BoundSteadyState(b *testing.B) {
	inst := NewInstanceWithTool("agy-bench", b.TempDir(), "antigravity")
	inst.AntigravitySessionID = "conv-old"
	inst.tmuxSession = &tmux.Session{Name: "bench-agy"}
	inst.UpdateAntigravitySession()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		inst.UpdateAntigravitySession()
	}
}
