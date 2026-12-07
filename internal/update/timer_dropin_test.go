package update

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// systemd applies every <unit>.d/*.conf drop-in after the unit, in file
// name order, so a drop-in can set (or clear) the XDG_CONFIG_HOME the
// update timer's run sees. The timer check reads the effective value.

func writeDropIn(t *testing.T, c TimerConfig, name, body string) string {
	t.Helper()
	dir := filepath.Join(c.SystemdUserDir, SystemdTimerService+".d")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	return p
}

func TestInstalledTimerConfigHome_ReadsDropIns(t *testing.T) {
	cases := []struct {
		name    string
		carried string
		dropIns map[string]string
		want    string
		unknown bool
	}{
		{name: "drop-in sets it", dropIns: map[string]string{"10-cfg.conf": "[Service]\nEnvironment=XDG_CONFIG_HOME=/srv/dropin\n"}, want: "/srv/dropin"},
		{name: "drop-in overrides the unit", carried: "/srv/unit", dropIns: map[string]string{"10-cfg.conf": "[Service]\nEnvironment=\"XDG_CONFIG_HOME=/srv/dropin\"\n"}, want: "/srv/dropin"},
		{name: "file name order, the last wins", dropIns: map[string]string{
			"20-late.conf":  "[Service]\nEnvironment=XDG_CONFIG_HOME=/srv/late\n",
			"05-early.conf": "[Service]\nEnvironment=XDG_CONFIG_HOME=/srv/early\n",
		}, want: "/srv/late"},
		{name: "only .conf files count", dropIns: map[string]string{"10-cfg.conf.disabled": "[Service]\nEnvironment=XDG_CONFIG_HOME=/srv/off\n"}, carried: "/srv/unit", want: "/srv/unit"},
		{name: "a drop-in that does not touch it keeps the unit's", carried: "/srv/unit", dropIns: map[string]string{"10-nice.conf": "[Service]\nNice=5\n"}, want: "/srv/unit"},
		{name: "an empty Environment= resets it", carried: "/srv/unit", dropIns: map[string]string{"10-reset.conf": "[Service]\nEnvironment=\n"}, want: ""},
		{name: "another section does not count", dropIns: map[string]string{"10-unit.conf": "[Unit]\nEnvironment=XDG_CONFIG_HOME=/srv/x\n"}, want: ""},
		{name: "EnvironmentFile in a drop-in cannot be told", carried: "/srv/unit", dropIns: map[string]string{"10-file.conf": "[Service]\nEnvironmentFile=/etc/x.env\n"}, unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := xdgTimerConfig(t, "linux", xdgUnset)
			installSystemdUnits(t, c, tc.carried, true)
			for name, body := range tc.dropIns {
				writeDropIn(t, c, name, body)
			}
			got, err := InstalledTimerConfigHome(c)
			if tc.unknown {
				assert.True(t, errors.Is(err, ErrTimerConfigHomeUnknown), "err=%v", err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// With updates off here, a timer whose service passes this run's
// XDG_CONFIG_HOME but a drop-in points elsewhere reads another config.toml:
// it is repointed, and the drop-in that overrides the value is moved to a
// backup (so the rewrite takes effect); other drop-ins stay.
func TestPlanRepointWhenOff_DropInOverridingXDGIsRepointed(t *testing.T) {
	c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
	c.ConfigOff = neverOff
	r := installSystemdUnits(t, c, "/srv/me/cfg", true)
	override := "[Service]\nEnvironment=XDG_CONFIG_HOME=/srv/other-cfg\n"
	overridePath := writeDropIn(t, c, "50-cfg.conf", override)
	nicePath := writeDropIn(t, c, "10-nice.conf", "[Service]\nNice=5\n")

	p, err := PlanRepointWhenOff(c, r)
	require.NoError(t, err)
	res, err := RunEnsurePlan(c, r, p, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, TimerActionRepointed, res.Action)
	assert.NoFileExists(t, overridePath)
	assert.FileExists(t, nicePath, "a drop-in that does not touch XDG_CONFIG_HOME stays")
	var dropInBackup string
	for _, b := range res.Backups {
		if filepath.Dir(b) == filepath.Dir(overridePath) {
			dropInBackup = b
		}
	}
	require.NotEmpty(t, dropInBackup, "backups %v", res.Backups)
	assert.Equal(t, override, readFile(t, dropInBackup))
	got, err := InstalledTimerConfigHome(c)
	require.NoError(t, err)
	assert.Equal(t, "/srv/me/cfg", got)
	assert.Equal(t, []string{"systemctl --user daemon-reload"}, mutating(r))

	// It reads this config.toml now: nothing more to do.
	p, err = PlanRepointWhenOff(c, r)
	require.NoError(t, err)
	assert.Equal(t, TimerActionSkipped, p.Result.Action)
	assert.Empty(t, p.Steps)
}

// A drop-in that already points the timer here: nothing to do, and with
// no timer installed a drop-in dir alone asks no init system anything.
func TestPlanRepointWhenOff_DropInPointingHereIsLeftAlone(t *testing.T) {
	c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
	c.ConfigOff = neverOff
	r := installSystemdUnits(t, c, "", true)
	writeDropIn(t, c, "50-cfg.conf", "[Service]\nEnvironment=XDG_CONFIG_HOME=/srv/me/cfg\n")
	p, err := PlanRepointWhenOff(c, r)
	require.NoError(t, err)
	assert.Equal(t, TimerActionSkipped, p.Result.Action)
	assert.Empty(t, p.Steps)

	bare := xdgTimerConfig(t, "linux", "/srv/me/cfg")
	bare.ConfigOff = neverOff
	writeDropIn(t, bare, "50-cfg.conf", "[Service]\nEnvironment=XDG_CONFIG_HOME=/srv/other\n")
	br := newFakeRunner()
	p, err = PlanRepointWhenOff(bare, br)
	require.NoError(t, err)
	assert.Empty(t, p.Steps)
	assert.Empty(t, br.calls, "no timer: no init-system call")
}
