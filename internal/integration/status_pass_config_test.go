package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/stretchr/testify/require"
)

// A status pass reads config.toml once and answers every session from that
// read. It used to read it again for each session (several times each:
// IsClaudeCompatible, IsCodexCompatible, HookStatusTool, the shell running
// indicator), about a fifth of the pass's own CPU with hundreds of sessions.
// So an edit made while a pass runs is seen by the next pass, not by the rest
// of the running one; the next pass sees it, as every pass did before.
//
// Only exported, pre-existing API is used here, so this test also runs (and
// fails) on a base that read the config per session: there the second
// session of the pass saw the edited flag mid-pass.
func TestStatusUpdatePass_ConfigReadOncePerPassAndEditSeenNextPass(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	path, err := session.GetUserConfigPath()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	writeIndicator := func(on bool, bump time.Duration) {
		t.Helper()
		body := "[status]\nshell_running_indicator = false\n"
		if on {
			body = "[status]\nshell_running_indicator = true\n"
		}
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		// Move the mtime forward so the config cache sees the edit even on
		// a filesystem with coarse mtimes.
		at := time.Now().Add(bump)
		require.NoError(t, os.Chtimes(path, at, at))
	}
	writeIndicator(false, 0)

	// Two quiet shell sessions whose pane reports a non-interactive
	// foreground command: running when the indicator is on, idle when off.
	prefix := "inttest-" + sanitizeName(t.Name()) + "-"
	var insts []*session.Instance
	for _, name := range []string{"a", "b"} {
		inst := session.NewInstance(prefix+name, "/tmp")
		inst.Tool = "shell"
		inst.Command = "sleep 60"
		require.NoError(t, inst.Start())
		t.Cleanup(func() { _ = inst.Kill() })
		insts = append(insts, inst)
	}
	a, b := insts[0], insts[1]
	time.Sleep(2 * time.Second) // past the 1.5s grace period: real detection
	seed := map[string]tmux.PaneInfo{}
	for _, inst := range insts {
		tmux.ExpireStartupWindowForTest(t, inst.GetTmuxSession())
		seed[inst.GetTmuxSession().Name] = tmux.PaneInfo{CurrentCommand: "node"}
	}
	tmux.SeedPaneInfoCacheForTest(t, seed)

	var pass session.StatusUpdatePass
	require.NoError(t, pass.UpdateStatus(a))
	require.Equal(t, session.StatusIdle, a.GetStatusThreadSafe(), "indicator off: a stays idle")

	// Turn the indicator on while the pass is still running.
	writeIndicator(true, 2*time.Second)
	require.NoError(t, pass.UpdateStatus(b))
	if got := b.GetStatusThreadSafe(); got != session.StatusIdle {
		t.Errorf("session b in the same pass = %q, want %q: the pass re-read config.toml for b "+
			"instead of answering from the read it made once for the pass", got, session.StatusIdle)
	}

	// The next pass reads the edited file: both sessions now promote.
	var next session.StatusUpdatePass
	for _, inst := range insts {
		require.NoError(t, next.UpdateStatus(inst))
		if got := inst.GetStatusThreadSafe(); got != session.StatusRunning {
			t.Errorf("next pass: %s = %q, want %q after the indicator was turned on", inst.Title, got, session.StatusRunning)
		}
	}
}
