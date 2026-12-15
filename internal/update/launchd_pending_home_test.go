package update

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// The com.agentdeck.* launch agents are host-wide and run the one shared
// binary, so the marker listing the ones a run left pending is host-wide
// too: it stays in the default deck's cache dir even while AGENT_DECK_HOME
// points elsewhere. A run from a custom deck that replaced the binary and
// deferred (or failed to bring back) an agent must leave the record where
// the default deck's next run looks for it, and must not rewrite the plist
// or leave anything of the agent in the custom home.
func TestPendingMarker_StaysInDefaultDeckCacheUnderHomeOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	xdgCache := filepath.Join(home, "xdg-cache")
	t.Setenv("XDG_CACHE_HOME", xdgCache)
	custom := t.TempDir()
	t.Setenv(agentpaths.HomeEnv, custom)

	want := filepath.Join(xdgCache, agentpaths.AppDirName, PendingRebootstrapFileName)
	assert.Equal(t, want, defaultPendingPath(), "the pending marker must not follow AGENT_DECK_HOME")

	binDir := filepath.Join(home, ".local", "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	exe := filepath.Join(binDir, "agent-deck")
	require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755))
	agents := filepath.Join(home, "Library", "LaunchAgents")
	require.NoError(t, os.MkdirAll(agents, 0o755))
	plist := filepath.Join(agents, "com.agentdeck.web.plist")
	plistBytes := []byte(fmt.Sprintf(webPlist, exe))
	require.NoError(t, os.WriteFile(plist, plistBytes, 0o644))

	// This run is inside com.agentdeck.web, so it defers the agent to the
	// marker; PendingPath is left to its default.
	var out bytes.Buffer
	res, err := RebootstrapLaunchAgents(RebootstrapOptions{
		GOOS: "darwin", ExePath: exe, LaunchAgentsDir: agents, UID: 501,
		Runner: newFakeRunner(), Sleep: func(time.Duration) {}, Out: &out, Logger: discardLogger(),
		ServiceLabel: "com.agentdeck.web",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"com.agentdeck.web"}, res.Deferred)

	labels, err := PendingRebootstrap(want)
	require.NoError(t, err)
	assert.Equal(t, []string{"com.agentdeck.web"}, labels, "the default deck's marker must name the deferred agent")
	_, err = os.Stat(filepath.Join(custom, PendingRebootstrapFileName))
	assert.True(t, os.IsNotExist(err), "no pending marker may land in the custom home")

	got, err := os.ReadFile(plist)
	require.NoError(t, err)
	assert.Equal(t, plistBytes, got, "re-registration must never rewrite a plist")
}
