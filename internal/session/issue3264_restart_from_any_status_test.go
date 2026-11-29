package session

// Issue #3264, review F1: the restart table in the issue restarts sessions
// that already read error (A and B), and a conductor following "restart an
// error session" does that every time. A restart from error (or from a busy
// session) leaves no restart token, because its boot is news to the parent.
// The process swap must still be recorded, or the old process's SessionEnd
// landing after the resumed one's SessionStart reads the healthy session as
// error again (session B).
//
// This drives the real Instance.Restart on a tmux pane running a stub claude.

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

func TestIssue3264_RestartFromAnyStatusOldSessionEndDoesNotReadError(t *testing.T) {
	for _, before := range []Status{StatusError, StatusRunning, StatusWaiting} {
		t.Run(string(before), func(t *testing.T) {
			testutil.RequireTmux(t)
			t.Setenv("TMUX", "")

			home := isolatedHomeDir(t)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
			t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			ClearUserConfigCache()

			// A stub claude that sits at its prompt.
			binDir := filepath.Join(home, "bin")
			require.NoError(t, os.MkdirAll(binDir, 0o755))
			stub := filepath.Join(binDir, "claude")
			require.NoError(t, os.WriteFile(stub,
				[]byte("#!/bin/sh\nprintf 'Claude Code stub\\n> '\nexec sleep 3600\n"), 0o755))
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			cfgPath, err := GetUserConfigPath()
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o755))
			require.NoError(t, os.WriteFile(cfgPath, []byte(fmt.Sprintf("[claude]\ncommand = %q\n", stub)), 0o644))
			ClearUserConfigCache()

			inst := NewInstanceWithTool("issue3264-"+string(before), t.TempDir(), "claude")
			t.Cleanup(func() { _ = inst.Kill() })
			require.NoError(t, inst.Start())
			require.Eventually(t, func() bool { return instancePanePID(inst) > 0 }, 10*time.Second, 50*time.Millisecond)
			oldPID := instancePanePID(inst)

			// The session reads `before` when the restart is asked for.
			inst.mu.Lock()
			inst.Status = before
			inst.mu.Unlock()
			require.NoError(t, inst.Restart())
			require.Eventually(t, func() bool {
				pid := instancePanePID(inst)
				return pid > 0 && pid != oldPID
			}, 10*time.Second, 50*time.Millisecond, "the restart started a new pane process")

			storage := newTestStorage(t)
			require.NoError(t, storage.SaveWithGroups([]*Instance{inst}, nil))
			sample := func() Status {
				t.Helper()
				loaded, err := storage.Load()
				require.NoError(t, err)
				require.Len(t, loaded, 1)
				require.NoError(t, loaded[0].UpdateStatus())
				return loaded[0].GetStatusThreadSafe()
			}

			// The resumed process's SessionStart, then the old process's
			// SessionEnd landing over it (dated after the spawn began, so the
			// #2853 rule keeps it).
			now := time.Now()
			writeIssue2853Hook(t, inst.ID, "waiting", "SessionStart", now)
			writeIssue2853Hook(t, inst.ID, "dead", "SessionEnd", now)
			require.NotEqual(t, StatusError, sample(),
				"restart from %s: the old process's SessionEnd read as an error of the resumed process", before)
		})
	}
}
