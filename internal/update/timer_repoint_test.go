package update

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The update timer is one per user, whatever XDG_CONFIG_HOME a run has, so
// it reads one config.toml. These cover which runs may point it at another
// one: an automatic run never points it away from a config.toml that turns
// updates off, and a run whose own config.toml turns updates off points a
// timer that reads some other (updates-on) config.toml at its own.

// offFor returns a ConfigOff that reports the given carried values as off.
func offFor(values ...string) func(string) bool {
	return func(v string) bool {
		for _, o := range values {
			if v == o {
				return true
			}
		}
		return false
	}
}

func neverOff(string) bool { return false }

// installSystemdUnits writes the canonical pair rendered for carried (the
// XDG_CONFIG_HOME the installed service passes, "" for none) into c's unit
// dir and returns a fake systemctl that reports the timer active or not.
func installSystemdUnits(t *testing.T, c TimerConfig, carried string, active bool) *fakeRunner {
	t.Helper()
	old := c
	old.ConfigHome = carried
	require.NoError(t, os.MkdirAll(c.SystemdUserDir, 0o755))
	require.NoError(t, os.WriteFile(c.ServicePath(), old.SystemdService(), 0o644))
	require.NoError(t, os.WriteFile(c.TimerPath(), old.SystemdTimer(), 0o644))
	r := newFakeRunner()
	state := fakeReply{out: "inactive\n", err: exitErr(3)}
	if active {
		state = fakeReply{out: "active\n"}
	}
	r.on("systemctl --user is-active "+SystemdTimerTimer, state, state, state, state)
	r.on("systemctl --user is-system-running", fakeReply{out: "running\n"})
	r.on("systemctl --user cat "+LegacySystemdTimerTimer, fakeReply{out: "No files found.\n", err: exitErr(1)})
	return r
}

// installPlist writes the plist rendered for carried and returns a fake
// launchctl that reports it loaded or not.
func installPlist(t *testing.T, c TimerConfig, carried string, loaded bool) *fakeRunner {
	t.Helper()
	old := c
	old.ConfigHome = carried
	require.NoError(t, os.MkdirAll(c.LaunchAgentsDir, 0o755))
	require.NoError(t, os.WriteFile(c.PlistPath(), old.LaunchdPlist(), 0o644))
	r := newFakeRunner()
	if !loaded {
		r.on("launchctl print "+launchctlTarget(c.UID, AutoupdateLabel), fakeReply{out: "Could not find service", err: exitErr(113)})
	}
	return r
}

func TestInstalledTimerConfigHome_ReadsBackWhatTheUnitCarries(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		c := xdgTimerConfig(t, goos, xdgUnset)
		_, err := InstalledTimerConfigHome(c)
		assert.True(t, errors.Is(err, os.ErrNotExist), "%s: no timer installed: %v", goos, err)

		for _, v := range []string{"", "/srv/me/cfg", `/srv/a "b" \c %h $HOME 'q' <x>&y`, "/srv/ünï cødé/cfg"} {
			c := xdgTimerConfig(t, goos, xdgUnset)
			if goos == "linux" {
				installSystemdUnits(t, c, v, true)
			} else {
				installPlist(t, c, v, true)
			}
			got, err := InstalledTimerConfigHome(c)
			require.NoError(t, err, "%s %q", goos, v)
			assert.Equal(t, v, got, goos)
		}
	}

	// A service written by hand: the last assignment wins, systemd quoting
	// is undone, and what cannot be told is reported as unknown.
	c := xdgTimerConfig(t, "linux", xdgUnset)
	installSystemdUnits(t, c, "", true)
	for body, want := range map[string]string{
		"Environment=XDG_CONFIG_HOME=/x A=b\n":                              "/x",
		"Environment=XDG_CONFIG_HOME=/x\nEnvironment=XDG_CONFIG_HOME=/y\n":  "/y",
		"Environment='XDG_CONFIG_HOME=/y z'\n":                              "/y z",
		"Environment=\"XDG_CONFIG_HOME=/p%%q\"\n":                           "/p%q",
		"Environment=XDG_CONFIG_HOME=relative\n":                            "",
		"Environment=OTHER=1\n":                                             "",
		"Environment=XDG_CONFIG_HOME=/x\nEnvironment=\n":                    "",
		"[Install]\nEnvironment=XDG_CONFIG_HOME=/not-the-service-section\n": "",
	} {
		svc := "[Service]\nType=oneshot\n" + body
		require.NoError(t, os.WriteFile(c.ServicePath(), []byte(svc), 0o644))
		got, err := InstalledTimerConfigHome(c)
		require.NoError(t, err, "%q", body)
		assert.Equal(t, want, got, "%q", body)
	}
	for _, body := range []string{
		"EnvironmentFile=/etc/agent-deck.env\n",
		"Environment=\"XDG_CONFIG_HOME=%h/cfg\"\n",
		"Environment=\"XDG_CONFIG_HOME=/open\n",
		"UnsetEnvironment=XDG_CONFIG_HOME\n",
	} {
		require.NoError(t, os.WriteFile(c.ServicePath(), []byte("[Service]\n"+body), 0o644))
		_, err := InstalledTimerConfigHome(c)
		assert.True(t, errors.Is(err, ErrTimerConfigHomeUnknown), "%q: %v", body, err)
	}
}

// Fable F1: a run with another XDG_CONFIG_HOME, whose own config.toml
// allows updates, must not point the timer away from a config.toml that
// turns them off. Nor may it when it cannot tell (no ConfigOff).
func TestEnsureTimer_AutoNeverPointsTheTimerAwayFromAnOffConfig(t *testing.T) {
	for _, configOff := range []func(string) bool{offFor(""), nil} {
		c := xdgTimerConfig(t, "linux", "/srv/other-cfg")
		c.ConfigOff = configOff
		r := installSystemdUnits(t, c, "", true)
		res, err := EnsureTimer(c, r, true, discardLogger())
		require.NoError(t, err)
		assert.Equal(t, TimerActionNone, res.Action)
		assert.Empty(t, mutating(r))
		assert.Equal(t, serviceWithoutXDG, readFile(t, c.ServicePath()))
		assert.Empty(t, backupsIn(t, c.SystemdUserDir))

		d := xdgTimerConfig(t, "darwin", "/Users/me/other-cfg")
		d.ConfigOff = configOff
		dr := installPlist(t, d, "", true)
		before := readFile(t, d.PlistPath())
		res, err = EnsureTimer(d, dr, true, discardLogger())
		require.NoError(t, err)
		assert.Equal(t, TimerActionNone, res.Action)
		assert.Empty(t, mutating(dr))
		assert.Equal(t, before, readFile(t, d.PlistPath()))
	}
}

// Claude F4: the automatic heal adds a custom XDG_CONFIG_HOME only to a
// unit that carries none, rewrites only the service (the owner's timer and
// its schedule stay), and two runs with different values never rewrite the
// unit back and forth.
func TestEnsureTimer_AutoRepointsAUnitWithoutXDGOnlyOnce(t *testing.T) {
	c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
	c.ConfigOff = neverOff
	r := installSystemdUnits(t, c, "", true)
	customTimer := strings.Replace(string(c.SystemdTimer()), "OnCalendar=daily", "OnCalendar=*-*-* 03:00", 1)
	require.NoError(t, os.WriteFile(c.TimerPath(), []byte(customTimer), 0o644))

	res, err := EnsureTimer(c, r, true, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, TimerActionRepointed, res.Action)
	assert.True(t, res.Changed())
	assert.Equal(t, string(c.SystemdService()), readFile(t, c.ServicePath()))
	assert.Equal(t, customTimer, readFile(t, c.TimerPath()), "the timer unit and its schedule are kept")
	require.Len(t, res.Backups, 1)
	assert.Equal(t, serviceWithoutXDG, readFile(t, res.Backups[0]))
	assert.Equal(t, []string{"systemctl --user daemon-reload"}, mutating(r))

	// Another custom value: the unit already carries one, left alone.
	other := c
	other.ConfigHome = "/srv/other-cfg"
	r = installSystemdUnits(t, c, "/srv/me/cfg", true)
	res, err = EnsureTimer(other, r, true, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, TimerActionNone, res.Action)
	assert.Empty(t, mutating(r))
	assert.Contains(t, readFile(t, c.ServicePath()), `Environment="XDG_CONFIG_HOME=/srv/me/cfg"`)
}

// Claude F3: the macOS rewrite keeps a backup of the plist it replaces.
func TestEnsureTimer_AutoRepointKeepsAPlistBackup(t *testing.T) {
	c := xdgTimerConfig(t, "darwin", "/Users/me/cfg")
	c.ConfigOff = neverOff
	c.Minute = 41 // the installed schedule (07:23) is kept
	r := installPlist(t, c, "", true)
	c23 := c
	c23.Minute = 23
	old := c23
	old.ConfigHome = ""
	require.NoError(t, os.WriteFile(c.PlistPath(), old.LaunchdPlist(), 0o644))

	res, err := EnsureTimer(c, r, true, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, TimerActionRepointed, res.Action)
	data := []byte(readFile(t, c.PlistPath()))
	assert.Equal(t, "/Users/me/cfg", plistEnv(t, data)["XDG_CONFIG_HOME"])
	assert.Equal(t, "daily at 07:23 local time", launchdScheduleDetail(data))
	require.Len(t, res.Backups, 1)
	assert.Equal(t, string(old.LaunchdPlist()), readFile(t, res.Backups[0]))
	assert.Contains(t, mutating(r), "launchctl bootstrap gui/501 "+c.PlistPath())
}

// Claude F1 (MAJOR): with updates off here, a timer that reads another
// config.toml, one that does not turn updates off, is pointed at this one.
// That rewrite is all it does.
func TestPlanRepointWhenOff_PointsTheTimerAtThisConfig(t *testing.T) {
	for _, active := range []bool{true, false} {
		c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
		c.ConfigOff = neverOff
		r := installSystemdUnits(t, c, "", active)
		timerBefore := readFile(t, c.TimerPath())
		p, err := PlanRepointWhenOff(c, r)
		require.NoError(t, err)
		res, err := RunEnsurePlan(c, r, p, discardLogger())
		require.NoError(t, err)
		assert.Equal(t, TimerActionRepointed, res.Action, "active=%v", active)
		assert.Equal(t, string(c.SystemdService()), readFile(t, c.ServicePath()))
		assert.Equal(t, timerBefore, readFile(t, c.TimerPath()))
		require.Len(t, res.Backups, 1)
		assert.Equal(t, serviceWithoutXDG, readFile(t, res.Backups[0]))
		assert.Equal(t, []string{"systemctl --user daemon-reload"}, mutating(r), "active=%v: never enables or starts anything", active)

		// Now it reads this config.toml: nothing more to do.
		r = installSystemdUnits(t, c, "/srv/me/cfg", active)
		p, err = PlanRepointWhenOff(c, r)
		require.NoError(t, err)
		assert.Equal(t, TimerActionSkipped, p.Result.Action)
		assert.Empty(t, p.Steps)
	}

	// The default environment points a timer re-pointed elsewhere back.
	c := xdgTimerConfig(t, "linux", xdgUnset)
	c.ConfigOff = neverOff
	r := installSystemdUnits(t, c, "/srv/other-cfg", true)
	p, err := PlanRepointWhenOff(c, r)
	require.NoError(t, err)
	_, err = RunEnsurePlan(c, r, p, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, serviceWithoutXDG, readFile(t, c.ServicePath()))

	// A service it cannot read the value from is rewritten too.
	c = xdgTimerConfig(t, "linux", "/srv/me/cfg")
	c.ConfigOff = offFor("")
	r = installSystemdUnits(t, c, "", true)
	require.NoError(t, os.WriteFile(c.ServicePath(), []byte(serviceWithoutXDG+"EnvironmentFile=/etc/x.env\n"), 0o644))
	p, err = PlanRepointWhenOff(c, r)
	require.NoError(t, err)
	assert.Equal(t, TimerActionRepointed, p.Result.Action)
}

func TestPlanRepointWhenOff_LeavesEverythingElseAlone(t *testing.T) {
	cases := map[string]func(t *testing.T) (TimerConfig, *fakeRunner){
		"no timer installed": func(t *testing.T) (TimerConfig, *fakeRunner) {
			c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
			c.ConfigOff = neverOff
			return c, newFakeRunner()
		},
		"the timer's own config turns updates off too": func(t *testing.T) (TimerConfig, *fakeRunner) {
			c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
			c.ConfigOff = offFor("/srv/other-cfg")
			return c, installSystemdUnits(t, c, "/srv/other-cfg", true)
		},
		"unpinnable build": func(t *testing.T) (TimerConfig, *fakeRunner) {
			c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
			c.ConfigOff = neverOff
			c.Unpinnable = "binary outside an install directory"
			return c, installSystemdUnits(t, c, "", true)
		},
		"macOS, inside the timer's own job": func(t *testing.T) (TimerConfig, *fakeRunner) {
			c := xdgTimerConfig(t, "darwin", "/Users/me/cfg")
			c.ConfigOff = neverOff
			c.InTimer = true
			return c, installPlist(t, c, "", true)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			c, r := setup(t)
			var before string
			if data, err := os.ReadFile(c.ServicePath()); err == nil {
				before = string(data)
			}
			if data, err := os.ReadFile(c.PlistPath()); err == nil && c.GOOS == "darwin" {
				before = string(data)
			}
			p, err := PlanRepointWhenOff(c, r)
			require.NoError(t, err)
			res, err := RunEnsurePlan(c, r, p, discardLogger())
			require.NoError(t, err)
			assert.Equal(t, TimerActionSkipped, res.Action)
			assert.Empty(t, mutating(r))
			after := ""
			path := c.ServicePath()
			if c.GOOS == "darwin" {
				path = c.PlistPath()
			}
			if data, err := os.ReadFile(path); err == nil {
				after = string(data)
			}
			assert.Equal(t, before, after)
			assert.Empty(t, backupsIn(t, filepath.Dir(path)))
		})
	}

	// macOS, not loaded: the plist is rewritten (with a backup) but not
	// loaded.
	c := xdgTimerConfig(t, "darwin", "/Users/me/cfg")
	c.ConfigOff = neverOff
	r := installPlist(t, c, "", false)
	p, err := PlanRepointWhenOff(c, r)
	require.NoError(t, err)
	res, err := RunEnsurePlan(c, r, p, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, TimerActionRepointed, res.Action)
	assert.Equal(t, "/Users/me/cfg", plistEnv(t, []byte(readFile(t, c.PlistPath())))["XDG_CONFIG_HOME"])
	require.Len(t, res.Backups, 1)
	assert.Empty(t, mutating(r), "an unloaded timer stays unloaded")
}

// Fable F2: a value that is not valid UTF-8 cannot be written as itself.
func TestTimerUnits_NonUTF8XDGConfigHomeIsRefused(t *testing.T) {
	value := "/srv/caf\xe9/cfg"
	for _, goos := range []string{"linux", "darwin"} {
		c := xdgTimerConfig(t, goos, value)
		require.Equal(t, value, c.ConfigHome, "the raw value reaches the config")
		_, err := InstallTimerPlan(c)
		require.Error(t, err, goos)
		assert.Contains(t, err.Error(), "XDG_CONFIG_HOME", goos)
		for _, auto := range []bool{false, true} {
			r := newFakeRunner()
			_, err := EnsureTimer(c, r, auto, discardLogger())
			require.Error(t, err, "%s auto=%v", goos, auto)
			assert.Empty(t, mutating(r))
		}
		assert.NoFileExists(t, c.ServicePath())
		assert.NoFileExists(t, c.PlistPath())
	}
}
