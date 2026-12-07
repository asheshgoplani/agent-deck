package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The off-mode heal of background services other than the update timer
// (WithServiceHealWhenOff): the cases the session-level tests do not
// reach.

const oldServicePlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.agentdeck.transition-notifier</string>
    <key>EnvironmentVariables</key>
    <dict>
        <key>HOME</key>
        <string>/Users/me</string>
    </dict>
</dict>
</plist>
`

func servicePlist(t *testing.T, c TimerConfig, body string) ServiceFile {
	t.Helper()
	p := filepath.Join(c.LaunchAgentsDir, "com.agentdeck.transition-notifier.plist")
	require.NoError(t, os.MkdirAll(c.LaunchAgentsDir, 0o755))
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	return ServiceFile{What: "notify daemon", Path: p, Label: "com.agentdeck.transition-notifier"}
}

// macOS: the heal never touches the plist of the job it runs in (the next
// run outside it does).
func TestWithServiceHealWhenOff_LaunchdInsideItsOwnJobIsLeftAlone(t *testing.T) {
	c := xdgTimerConfig(t, "darwin", "/Users/me/cfg")
	c.ConfigOff = neverOff
	c.LaunchdJob = "com.agentdeck.transition-notifier"
	s := servicePlist(t, c, oldServicePlist)
	r := newFakeRunner()
	p := WithServiceHealWhenOff(c, r, TimerEnsurePlan{Result: TimerEnsureResult{Action: TimerActionSkipped}}, []ServiceFile{s})
	assert.Empty(t, p.Steps)
	assert.Empty(t, p.Result.Services)
	assert.Contains(t, p.Result.Note, "own job")
	assert.Equal(t, oldServicePlist, readFile(t, s.Path))

	// Outside it, the same plist gets the entry, nothing else changes.
	c.LaunchdJob = ""
	p = WithServiceHealWhenOff(c, r, TimerEnsurePlan{Result: TimerEnsureResult{Action: TimerActionSkipped}}, []ServiceFile{s})
	_, err := RunEnsurePlan(c, r, p, discardLogger())
	require.NoError(t, err)
	want := strings.Replace(oldServicePlist, "<string>/Users/me</string>", "<string>/Users/me</string>\n        <key>XDG_CONFIG_HOME</key>\n        <string>/Users/me/cfg</string>", 1)
	assert.Equal(t, want, readFile(t, s.Path))
	assert.Equal(t, []string{s.Path}, p.Result.Services)
}

// A plist that already passes another XDG_CONFIG_HOME (whose config.toml
// allows updates) gets this run's value in place of it.
func TestWithServiceHealWhenOff_LaunchdReplacesAnotherValue(t *testing.T) {
	c := xdgTimerConfig(t, "darwin", "/Users/me/cfg & co")
	c.ConfigOff = offFor("/Users/me/off-cfg")
	body := strings.Replace(oldServicePlist, "<string>/Users/me</string>", "<string>/Users/me</string>\n        <key>XDG_CONFIG_HOME</key>\n        <string>/Users/me/on-cfg</string>", 1)
	s := servicePlist(t, c, body)
	r := newFakeRunner()
	p := WithServiceHealWhenOff(c, r, TimerEnsurePlan{Result: TimerEnsureResult{Action: TimerActionSkipped}}, []ServiceFile{s})
	_, err := RunEnsurePlan(c, r, p, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(body, "/Users/me/on-cfg", "/Users/me/cfg &amp; co", 1), readFile(t, s.Path))

	// One that reads an off config.toml stays.
	off := strings.Replace(body, "/Users/me/on-cfg", "/Users/me/off-cfg", 1)
	s = servicePlist(t, c, off)
	p = WithServiceHealWhenOff(c, r, TimerEnsurePlan{Result: TimerEnsureResult{Action: TimerActionSkipped}}, []ServiceFile{s})
	assert.Empty(t, p.Steps)
}

// A file the edit cannot point here (no EnvironmentVariables dict, no
// [Service] section) is left as found and named in the note.
func TestWithServiceHealWhenOff_UneditableFileIsLeftAsFound(t *testing.T) {
	c := xdgTimerConfig(t, "darwin", "/Users/me/cfg")
	c.ConfigOff = neverOff
	noEnv := strings.Replace(oldServicePlist, "    <key>EnvironmentVariables</key>\n    <dict>\n        <key>HOME</key>\n        <string>/Users/me</string>\n    </dict>\n", "", 1)
	s := servicePlist(t, c, noEnv)
	p := WithServiceHealWhenOff(c, newFakeRunner(), TimerEnsurePlan{Result: TimerEnsureResult{Action: TimerActionSkipped}}, []ServiceFile{s})
	assert.Empty(t, p.Steps)
	assert.Contains(t, p.Result.Note, s.Path)

	l := xdgTimerConfig(t, "linux", "/srv/me/cfg")
	l.ConfigOff = neverOff
	unit := filepath.Join(l.SystemdUserDir, "agent-deck-orders.service")
	require.NoError(t, os.MkdirAll(l.SystemdUserDir, 0o755))
	require.NoError(t, os.WriteFile(unit, []byte("[Unit]\nDescription=x\n"), 0o644))
	lr := newFakeRunner()
	p = WithServiceHealWhenOff(l, lr, TimerEnsurePlan{Result: TimerEnsureResult{Action: TimerActionSkipped}}, []ServiceFile{{What: "standing-orders tick", Path: unit, Unit: "agent-deck-orders.service"}})
	assert.Empty(t, p.Steps)
	assert.Contains(t, p.Result.Note, unit)
	assert.Empty(t, lr.calls)
}

// Linux: a drop-in of the service that points it elsewhere is moved to a
// backup with the rewrite, and without a user manager the files are
// rewritten but nothing is run.
func TestWithServiceHealWhenOff_SystemdDropInAndNoUserManager(t *testing.T) {
	c := xdgTimerConfig(t, "linux", "/srv/me/cfg")
	c.ConfigOff = neverOff
	unit := filepath.Join(c.SystemdUserDir, "agent-deck-transition-notifier.service")
	require.NoError(t, os.MkdirAll(unit+".d", 0o755))
	old := "[Service]\nExecStart=/bin/agent-deck notify-daemon\nEnvironment=\"HOME=/home/me\"\n\n[Install]\nWantedBy=default.target\n"
	require.NoError(t, os.WriteFile(unit, []byte(old), 0o644))
	dropIn := filepath.Join(unit+".d", "override.conf")
	require.NoError(t, os.WriteFile(dropIn, []byte("[Service]\nEnvironment=XDG_CONFIG_HOME=/srv/other\n"), 0o644))
	r := newFakeRunner()
	r.on("systemctl --user is-system-running", fakeReply{out: "offline\n", err: exitErr(1)})
	r.on("systemctl --user is-system-running", fakeReply{out: "Failed to connect to bus: No medium found\n", err: exitErr(1)})
	p := WithServiceHealWhenOff(c, r, TimerEnsurePlan{Result: TimerEnsureResult{Action: TimerActionSkipped}}, []ServiceFile{{What: "notify daemon", Path: unit, Unit: "agent-deck-transition-notifier.service"}})
	_, err := RunEnsurePlan(c, r, p, discardLogger())
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(old, "Environment=\"HOME=/home/me\"\n", "Environment=\"HOME=/home/me\"\nEnvironment=\"XDG_CONFIG_HOME=/srv/me/cfg\"\n", 1), readFile(t, unit))
	assert.NoFileExists(t, dropIn)
	assert.Len(t, backupsIn(t, unit+".d"), 1)
	assert.Empty(t, mutating(r), "no user manager: nothing is run")
}
