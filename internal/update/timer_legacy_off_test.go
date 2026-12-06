package update

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// legacyOnlyRunner lays out a hand-made agentdeck-autoupdate pair whose
// service runs with service (no canonical timer) and returns a fake
// systemctl that reports the legacy timer active or not.
func legacyOnlyRunner(t *testing.T, c TimerConfig, service string, active bool) *fakeRunner {
	t.Helper()
	require.NoError(t, os.MkdirAll(c.SystemdUserDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(c.SystemdUserDir, LegacySystemdTimerTimer), []byte(legacyTimerUnit), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(c.SystemdUserDir, LegacySystemdTimerService), []byte(service), 0o644))
	r := newFakeRunner()
	state := fakeReply{out: "inactive\n", err: exitErr(3)}
	if active {
		state = fakeReply{out: "active\n"}
	}
	r.on("systemctl --user is-active "+LegacySystemdTimerTimer, state, state, state, state)
	r.on("systemctl --user is-system-running", fakeReply{out: "running\n"})
	return r
}

// Fable r6 F2: with updates off, a hand-made legacy timer that reads
// another config.toml (one that allows updates) is stopped, and nothing
// else happens: no canonical timer is installed, no file is moved.
func TestPlanRepointWhenOff_StopsALegacyTimerReadingAnotherConfig(t *testing.T) {
	c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
	c.ConfigOff = neverOff
	r := legacyOnlyRunner(t, c, legacyServiceUnit, true)

	p, err := PlanRepointWhenOff(c, r)
	require.NoError(t, err)
	res, err := RunEnsurePlan(c, r, p, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, TimerActionStopped, res.Action)
	assert.True(t, res.Changed())
	assert.Contains(t, res.Line(), "stopped legacy timer "+LegacySystemdTimerTimer)
	assert.Contains(t, res.Line(), "automatic updates are off")
	assert.Equal(t, []string{"systemctl --user disable --now " + LegacySystemdTimerTimer}, mutating(r))
	assert.Equal(t, legacyTimerUnit, readFile(t, filepath.Join(c.SystemdUserDir, LegacySystemdTimerTimer)), "its files are kept")
	assert.Equal(t, legacyServiceUnit, readFile(t, filepath.Join(c.SystemdUserDir, LegacySystemdTimerService)))
	assert.NoFileExists(t, c.ServicePath(), "no canonical timer is installed while updates are off")
	assert.NoFileExists(t, c.TimerPath())
}

func TestPlanRepointWhenOff_LeavesAnOffOrStoppedLegacyTimerAlone(t *testing.T) {
	cases := map[string]struct {
		service string
		active  bool
		off     func(string) bool
	}{
		"legacy timer not active":                 {legacyServiceUnit, false, neverOff},
		"legacy service reads this config.toml":   {"[Service]\nEnvironment=\"XDG_CONFIG_HOME=/srv/me/cfg\"\n" + legacyServiceUnit[len("[Service]\n"):], true, neverOff},
		"legacy service reads an off config.toml": {"[Service]\nEnvironment=\"XDG_CONFIG_HOME=/srv/off-cfg\"\n" + legacyServiceUnit[len("[Service]\n"):], true, offFor("/srv/off-cfg")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
			c.ConfigOff = tc.off
			r := legacyOnlyRunner(t, c, tc.service, tc.active)
			p, err := PlanRepointWhenOff(c, r)
			require.NoError(t, err)
			res, err := RunEnsurePlan(c, r, p, discardLogger())
			require.NoError(t, err)
			assert.Equal(t, TimerActionSkipped, res.Action)
			assert.Empty(t, mutating(r))
		})
	}
}

// Fable r6 F3: the updates-on automatic heal that reinstalls a service
// whose pinned binary is gone keeps the XDG_CONFIG_HOME the old service
// passed when that config.toml turns updates off; it never points the
// timer away from it.
func TestEnsureTimer_AutoReinstallKeepsAnOffConfigHome(t *testing.T) {
	for _, tc := range []struct {
		name    string
		off     func(string) bool
		carried string
	}{
		{"old service reads an off config.toml", offFor("/srv/off-cfg"), "/srv/off-cfg"},
		{"old service reads an updates-on config.toml", neverOff, "/srv/me/cfg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
			c.ConfigOff = tc.off
			r := installSystemdUnits(t, c, "/srv/off-cfg", true)
			gone := c
			gone.ConfigHome = "/srv/off-cfg"
			gone.Exe = filepath.Join(t.TempDir(), "gone", "agent-deck")
			require.NoError(t, os.WriteFile(c.ServicePath(), gone.SystemdService(), 0o644))

			res, err := EnsureTimer(c, r, true, discardLogger())
			require.NoError(t, err)
			assert.Equal(t, TimerActionInstalled, res.Action)
			carried, err := InstalledTimerConfigHome(c)
			require.NoError(t, err)
			assert.Equal(t, tc.carried, carried)
			assert.Equal(t, c.Exe, execStartBinary(readFile(t, c.ServicePath())), "the pin is repaired either way")
		})
	}
}
