package update

import (
	"bytes"
	"encoding/xml"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The daily timer runs `update --unattended` in a fresh environment. When
// this run uses a custom XDG_CONFIG_HOME, the timer must use it too, or it
// reads ~/.config/agent-deck/config.toml and misses
// [updates] check_enabled = false.

const xdgUnset = "\x00unset"

// xdgTimerConfig resolves the timer config the way the binary does, with
// XDG_CONFIG_HOME set to xdg (or unset for xdgUnset), then points every
// path at a fresh temp dir so tests never share unit files.
func xdgTimerConfig(t *testing.T, goos, xdg string) TimerConfig {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", "")
	if xdg == xdgUnset {
		require.NoError(t, os.Unsetenv("XDG_CONFIG_HOME"))
	} else {
		t.Setenv("XDG_CONFIG_HOME", xdg)
	}
	c, err := DefaultTimerConfig()
	require.NoError(t, err)
	base := darwinTimerConfig(t)
	c.GOOS = goos
	c.Exe = base.Exe
	c.UID = base.UID
	c.Home = base.Home
	c.LogDir = base.LogDir
	c.LaunchAgentsDir = base.LaunchAgentsDir
	c.SystemdUserDir = base.SystemdUserDir
	c.Minute = base.Minute
	c.Unpinnable = ""
	if goos == "linux" {
		c.Exe = "/home/me/.local/bin/agent-deck"
		c.UID = 1000
	}
	return c
}

// plistEnv parses the EnvironmentVariables dict out of a rendered plist.
func plistEnv(t *testing.T, data []byte) map[string]any {
	t.Helper()
	root, err := plistRootDict(xml.NewDecoder(bytes.NewReader(data)))
	require.NoError(t, err)
	env, ok := root["EnvironmentVariables"].(map[string]any)
	require.True(t, ok, "plist has an EnvironmentVariables dict")
	return env
}

// serviceLinesWith returns the service lines that mention s.
func serviceLinesWith(data []byte, s string) []string {
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, s) {
			out = append(out, line)
		}
	}
	return out
}

// The service as it was before XDG_CONFIG_HOME was carried; an unset
// XDG_CONFIG_HOME must keep rendering exactly this.
const serviceWithoutXDG = `[Unit]
Description=agent-deck unattended update
After=network-online.target

[Service]
Type=oneshot
Environment=AGENTDECK_UPDATE_TRIGGER=timer
ExecStart=/home/me/.local/bin/agent-deck update --unattended --trigger timer
`

func TestTimerUnits_CarryCustomXDGConfigHome(t *testing.T) {
	linux := xdgTimerConfig(t, "linux", "/srv/me/cfg")
	svc := linux.SystemdService()
	assert.Equal(t, []string{`Environment="XDG_CONFIG_HOME=/srv/me/cfg"`}, serviceLinesWith(svc, "XDG_CONFIG_HOME"))
	assert.Contains(t, string(svc), "Environment=AGENTDECK_UPDATE_TRIGGER=timer\n")
	assert.Contains(t, string(svc), "ExecStart=/home/me/.local/bin/agent-deck update --unattended --trigger timer\n")

	darwin := xdgTimerConfig(t, "darwin", "/Users/me/cfg")
	env := plistEnv(t, darwin.LaunchdPlist())
	assert.Equal(t, "/Users/me/cfg", env["XDG_CONFIG_HOME"])
	assert.Equal(t, "timer", env[TriggerEnv])
	assert.Equal(t, darwin.Home, env["HOME"])
}

func TestTimerUnits_UnsetXDGConfigHomeKeepsUnitsAsTheyAre(t *testing.T) {
	for _, xdg := range []string{xdgUnset, "", "relative/cfg"} {
		linux := xdgTimerConfig(t, "linux", xdg)
		assert.Equal(t, serviceWithoutXDG, string(linux.SystemdService()), "xdg=%q", xdg)

		darwin := xdgTimerConfig(t, "darwin", xdg)
		env := plistEnv(t, darwin.LaunchdPlist())
		assert.Len(t, env, 3, "xdg=%q: only PATH, HOME and the trigger", xdg)
		assert.NotContains(t, env, "XDG_CONFIG_HOME", "xdg=%q", xdg)
	}

	// An installed unit stays untouched by both the explicit and the
	// automatic run.
	for _, auto := range []bool{false, true} {
		c := xdgTimerConfig(t, "linux", xdgUnset)
		r := fakeSystemctl(t, c, shapeCanonicalActive)
		res, err := EnsureTimer(c, r, auto, discardLogger())
		require.NoError(t, err)
		assert.Equal(t, TimerActionNone, res.Action, "auto=%v", auto)
		assert.Empty(t, mutating(r), "auto=%v", auto)
		assert.Equal(t, serviceWithoutXDG, readFile(t, c.ServicePath()))
		assert.Empty(t, backupsIn(t, c.SystemdUserDir))
	}
}

func TestTimerUnits_HostileXDGConfigHomeIsEscaped(t *testing.T) {
	value := `/srv/a "b" \c %h $HOME 'q' <x>&y`
	linux := xdgTimerConfig(t, "linux", value)
	svc := linux.SystemdService()
	// One quoted word: quote and backslash escaped, % doubled so no
	// specifier expands, everything else literal.
	assert.Equal(t, []string{`Environment="XDG_CONFIG_HOME=/srv/a \"b\" \\c %%h $HOME 'q' <x>&y"`}, serviceLinesWith(svc, "XDG_CONFIG_HOME"))

	darwin := xdgTimerConfig(t, "darwin", value)
	assert.Equal(t, value, plistEnv(t, darwin.LaunchdPlist())["XDG_CONFIG_HOME"])
	_, err := ParseLaunchAgentPlist(darwin.LaunchdPlist())
	require.NoError(t, err)
}

func TestTimerUnits_XDGConfigHomeWithANewlineIsRefused(t *testing.T) {
	value := "/srv/cfg\nExecStartPre=/bin/false"
	for _, goos := range []string{"linux", "darwin"} {
		c := xdgTimerConfig(t, goos, value)
		_, err := InstallTimerPlan(c)
		require.Error(t, err, goos)
		assert.Contains(t, err.Error(), "XDG_CONFIG_HOME", goos)
		for _, auto := range []bool{false, true} {
			r := newFakeRunner()
			_, err := EnsureTimer(c, r, auto, discardLogger())
			require.Error(t, err, "%s auto=%v", goos, auto)
			assert.Empty(t, mutating(r), "%s auto=%v", goos, auto)
		}
		assert.NoFileExists(t, c.ServicePath())
		assert.NoFileExists(t, c.PlistPath())
	}

	// Rendered anyway, the value can never start a line of its own.
	c := xdgTimerConfig(t, "linux", value)
	for _, line := range strings.Split(string(c.SystemdService()), "\n") {
		assert.False(t, strings.HasPrefix(line, "ExecStartPre"), "injected line: %q", line)
	}
	assert.Len(t, serviceLinesWith(c.SystemdService(), "XDG_CONFIG_HOME"), 1)
}

// The explicit --install-timer rewrites a unit without this run's
// XDG_CONFIG_HOME; the automatic heal's narrower rules are in
// timer_repoint_test.go.
func TestEnsureTimer_SystemdUnitWithoutXDGIsRewritten(t *testing.T) {
	for _, auto := range []bool{false} {
		old := xdgTimerConfig(t, "linux", xdgUnset)
		r := fakeSystemctl(t, old, shapeCanonicalActive)
		c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
		c.SystemdUserDir = old.SystemdUserDir

		res, err := EnsureTimer(c, r, auto, discardLogger())
		require.NoError(t, err, "auto=%v", auto)
		assert.Equal(t, TimerActionInstalled, res.Action, "auto=%v", auto)
		assert.Equal(t, string(c.SystemdService()), readFile(t, c.ServicePath()), "auto=%v", auto)
		assert.Contains(t, readFile(t, c.ServicePath()), `Environment="XDG_CONFIG_HOME=/srv/me/cfg"`)
		require.Len(t, res.Backups, 1, "auto=%v: the replaced service is kept", auto)
		assert.Equal(t, serviceWithoutXDG, readFile(t, res.Backups[0]))
		assert.Contains(t, mutating(r), "systemctl --user daemon-reload")

		// The next run finds it current and leaves it alone.
		r2 := fakeSystemctl(t, c, shapeCanonicalActive)
		res, err = EnsureTimer(c, r2, auto, discardLogger())
		require.NoError(t, err)
		assert.Equal(t, TimerActionNone, res.Action, "auto=%v", auto)
		assert.Empty(t, mutating(r2), "auto=%v", auto)
	}
}

func TestEnsureTimer_LaunchdPlistWithoutXDGIsRewritten(t *testing.T) {
	for _, auto := range []bool{false} {
		old := xdgTimerConfig(t, "darwin", xdgUnset)
		require.NoError(t, os.MkdirAll(old.LaunchAgentsDir, 0o755))
		require.NoError(t, os.WriteFile(old.PlistPath(), old.LaunchdPlist(), 0o644))

		c := xdgTimerConfig(t, "darwin", "/Users/me/cfg")
		c.LaunchAgentsDir = old.LaunchAgentsDir
		c.Minute = 41 // the installed schedule (07:23) is kept
		r := newFakeRunner()
		res, err := EnsureTimer(c, r, auto, discardLogger())
		require.NoError(t, err, "auto=%v", auto)
		assert.Equal(t, TimerActionInstalled, res.Action, "auto=%v", auto)
		data := []byte(readFile(t, c.PlistPath()))
		assert.Equal(t, "/Users/me/cfg", plistEnv(t, data)["XDG_CONFIG_HOME"], "auto=%v", auto)
		assert.Equal(t, "daily at 07:23 local time", launchdScheduleDetail(data))
		assert.Contains(t, mutating(r), "launchctl bootstrap gui/501 "+c.PlistPath())

		r = newFakeRunner()
		res, err = EnsureTimer(c, r, auto, discardLogger())
		require.NoError(t, err)
		assert.Equal(t, TimerActionNone, res.Action, "auto=%v: current now", auto)
		assert.Empty(t, mutating(r))
	}
}

// Inside the timer's own launchd job the automatic run never boots the
// job out from under itself.
func TestEnsureTimer_LaunchdInsideTheTimerJobIsNotRewritten(t *testing.T) {
	t.Setenv(TriggerEnv, "timer")
	old := xdgTimerConfig(t, "darwin", xdgUnset)
	require.NoError(t, os.MkdirAll(old.LaunchAgentsDir, 0o755))
	require.NoError(t, os.WriteFile(old.PlistPath(), old.LaunchdPlist(), 0o644))
	c := xdgTimerConfig(t, "darwin", "/Users/me/cfg")
	c.LaunchAgentsDir = old.LaunchAgentsDir
	c.ConfigOff = neverOff // outside its own job this run would rewrite it
	r := newFakeRunner()
	res, err := EnsureTimer(c, r, true, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, TimerActionNone, res.Action)
	assert.Empty(t, mutating(r))
	assert.Equal(t, string(old.LaunchdPlist()), readFile(t, c.PlistPath()))
}
