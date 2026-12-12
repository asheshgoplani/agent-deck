package ui

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/menudata"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Regression for #1396 and #1576: the web FinishWorktree on the LAST session
// must delete its row (targeted delete; upsert-only SaveWithGroups([]) leaves
// an orphan) and sweep the transition-notifier ledger for it.
func TestRegression_Issue1396_1576_WebFinishLastWorktreeRemovesRowAndSweeps(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("AGENT_DECK_HOME", "")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	wt := filepath.Join(root, "wt-last")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", repo, "worktree", "add", "-q", "-b", "feat-last", wt},
	} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	h, storage := newHeadlessHomeForTest(t, "_test_web_finish_last")
	inst := &session.Instance{ID: "web-last-1", Title: "only", ProjectPath: wt, GroupPath: session.DefaultGroupPath,
		Tool: "bash", Command: "bash", Status: session.StatusStopped, CreatedAt: time.Now(),
		WorktreePath: wt, WorktreeRepoRoot: repo, WorktreeBranch: "feat-last"}
	all := []*session.Instance{inst}
	require.NoError(t, storage.SaveWithGroups(all, session.NewGroupTree(all)))
	h.instances = all
	h.instanceByID[inst.ID] = inst

	statePath, err := agentpaths.EffectiveDataPath(filepath.Join("runtime", "transition-notify-state.json"), "runtime")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o755))
	raw, _ := json.Marshal(map[string]any{"records": map[string]any{
		inst.ID:    map[string]any{"from": "running", "to": "waiting", "at": time.Now().Unix()},
		"survivor": map[string]any{"from": "running", "to": "idle", "at": time.Now().Unix()},
	}})
	require.NoError(t, os.WriteFile(statePath, raw, 0o644))

	_, err = NewWebMutator(h).FinishWorktree(inst.ID, menudata.WorktreeFinishOptions{NoMerge: true, Force: true, KeepBranch: true})
	require.NoError(t, err)

	exists, err := storage.InstanceExists(inst.ID)
	require.NoError(t, err)
	require.False(t, exists, "#1396: the finished last session's row must be deleted")

	got, err := os.ReadFile(statePath)
	require.NoError(t, err)
	var ledger struct {
		Records map[string]json.RawMessage `json:"records"`
	}
	require.NoError(t, json.Unmarshal(got, &ledger))
	require.NotContains(t, ledger.Records, inst.ID, "#1576: notify-state record must be swept")
	require.Contains(t, ledger.Records, "survivor")
}
