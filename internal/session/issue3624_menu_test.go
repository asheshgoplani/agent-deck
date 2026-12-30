package session

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

func TestIssue3624ExitedMenu(t *testing.T) {
	skipIfNoTmuxBinary(t)
	i := NewInstance("agy-exited-menu", t.TempDir())
	i.Tool = "antigravity"
	ts := tmux.NewSession(i.Title, i.ProjectPath)
	i.tmuxSession = ts
	ts.OptionOverrides = map[string]string{"remain-on-exit": "on", "remain-on-exit-format": ""}
	ts.RunCommandAsInitialProcess = true
	t.Cleanup(func() { _ = ts.Kill() })
	require.NoError(t, ts.Start("sleep 0.3; printf 'Trust this folder?\\n> Yes\\n  No\\n'; exit 0"))
	require.Eventually(t, ts.IsPaneDead, 5*time.Second, 50*time.Millisecond)
	raw, err := ts.CapturePane()
	require.NoError(t, err)
	require.Equal(t, tmux.SubstateInteractiveMenu, tmux.ClassifyAntigravitySubstate(raw), "%q", raw)
	i.mu.Lock()
	open, _ := i.antigravityMenuOnScreenLocked(nil)
	i.mu.Unlock()
	require.False(t, open, "dead pane retained a menu")
}
