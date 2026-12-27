package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// unknownServerInstance sits on the leftover socket of a server that may be
// dead or busy: this process has no way to tell (#3634).
func unknownServerInstance(t *testing.T) *session.Instance {
	t.Helper()
	// A line break makes the kernel socket listing inconclusive on Linux too.
	tmp, err := os.MkdirTemp("", "ad\n3634c")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	dir := filepath.Join(tmp, fmt.Sprintf("tmux-%d", os.Getuid()))
	require.NoError(t, os.Mkdir(dir, 0o700))
	t.Setenv("TMUX_TMPDIR", tmp)
	t.Setenv("TMUX", "")
	const socket = "i3634c"
	l, err := net.Listen("unix", filepath.Join(dir, socket))
	require.NoError(t, err)
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()

	inst := session.NewInstanceWithTool("unknown-server", t.TempDir(), "claude")
	ts := tmux.NewSession("unknown-server", inst.ProjectPath)
	ts.SocketName = socket
	inst.TmuxSocketName = socket
	inst.SetTmuxSessionForTest(ts)
	return inst
}

func TestIssue3634_UnknownServer_CLIAttachNamesTheRestartCommand(t *testing.T) {
	inst := unknownServerInstance(t)
	assert.Equal(t, "tmux isn't answering right now, it may just be busy. Try again; if it stays that way, run: agent-deck session restart "+inst.ID,
		cannotAttachReason(inst))
}

// What removes, archives or ends processes leaves such a session alone.
func TestIssue3634_UnknownServer_NothingDestructive(t *testing.T) {
	inst := unknownServerInstance(t)
	assert.False(t, newTmuxLivenessProbe([]*session.Instance{inst})(inst), "session cleanup would purge it")
	_, err := goneArchiveProbeSession(inst.GetTmuxSession())
	assert.Error(t, err, "a conditional archive would take it for gone")
	status := session.OwnershipStatus{InstanceID: inst.ID, Survivors: []procowner.Member{{PID: 4242}}}
	assert.NotEmpty(t, unverifiedPaneReason(inst, status), "ownership reconcile would end its processes without asking")
}

// With no socket file (after a reboot) all of them decide as before.
func TestIssue3634_NoSocketFile_DecidesAsBefore(t *testing.T) {
	inst := unknownServerInstance(t)
	require.NoError(t, os.Remove(tmux.SocketPathFor(inst.TmuxSocketName)))
	// An ENOENT listing is inconclusive on some tmux versions. As before,
	// cleanup may only purge after a successful listing proves absence.
	names, listErr := tmux.ListSessionNamesOnSocket(inst.TmuxSocketName)
	_, listed := names[inst.GetTmuxSession().Name]
	assert.False(t, tmux.SocketOwnerUnknown(inst.TmuxSocketName))
	assert.Equal(t, listErr == nil && !listed, newTmuxLivenessProbe([]*session.Instance{inst})(inst))
	exists, err := goneArchiveProbeSession(inst.GetTmuxSession())
	assert.NoError(t, err)
	assert.False(t, exists)
	assert.Contains(t, cannotAttachReason(inst), "is not running")
	assert.Empty(t, unverifiedPaneReason(inst, session.OwnershipStatus{InstanceID: inst.ID, Survivors: []procowner.Member{{PID: 4242}}}))
}
