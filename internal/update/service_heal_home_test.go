package update

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The installed notify daemon, heartbeat and standing-orders units serve
// the default deck. Under AGENT_DECK_HOME the off-mode heal leaves them as
// found: no step, no backup, no init-system call.
func TestWithServiceHealWhenOff_NoOpUnderAgentDeckHome(t *testing.T) {
	c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
	c.ConfigOff = neverOff
	unit := filepath.Join(c.SystemdUserDir, "agent-deck-transition-notifier.service")
	require.NoError(t, os.MkdirAll(c.SystemdUserDir, 0o755))
	old := "[Service]\nExecStart=/bin/agent-deck notify-daemon\nEnvironment=\"HOME=/home/me\"\n\n[Install]\nWantedBy=default.target\n"
	require.NoError(t, os.WriteFile(unit, []byte(old), 0o644))
	t.Setenv(agentpaths.HomeEnv, t.TempDir())

	r := newFakeRunner()
	in := TimerEnsurePlan{Result: TimerEnsureResult{Action: TimerActionSkipped}}
	p := WithServiceHealWhenOff(c, r, in, []ServiceFile{{What: "notify daemon", Path: unit, Unit: "agent-deck-transition-notifier.service"}})
	assert.Empty(t, p.Steps)
	assert.Empty(t, p.Result.Services)
	assert.Empty(t, p.Result.Backups)
	assert.Empty(t, r.calls)
	_, err := RunEnsurePlan(c, r, p, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, old, readFile(t, unit))
	assert.Empty(t, mutating(r))
}
