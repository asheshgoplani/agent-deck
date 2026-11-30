package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/menudata"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The web finish action's target branch is a bare positional to
// `git checkout` in the main repo; an option-shaped one is refused before
// any git command runs, so the main checkout's uncommitted work survives.
func TestWebFinishWorktree_RefusesOptionShapedTarget(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	t.Setenv("HOME", t.TempDir())
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	wt := filepath.Join(root, "wt-target")
	tracked := filepath.Join(repo, "tracked.txt")
	git := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	git("init", "-q", "-b", "main", repo)
	require.NoError(t, os.WriteFile(tracked, []byte("one\n"), 0o644))
	git("-C", repo, "add", "tracked.txt")
	git("-C", repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "init")
	git("-C", repo, "worktree", "add", "-q", "-b", "feat-target", wt)
	require.NoError(t, os.WriteFile(tracked, []byte("uncommitted\n"), 0o644))

	h, storage := newHeadlessHomeForTest(t, "_test_web_finish_target")
	inst := &session.Instance{ID: "web-wt-t", Title: "wt-target", ProjectPath: wt, GroupPath: session.DefaultGroupPath,
		Tool: "bash", Command: "bash", Status: session.StatusStopped, CreatedAt: time.Now(),
		WorktreePath: wt, WorktreeRepoRoot: repo, WorktreeBranch: "feat-target"}
	all := []*session.Instance{inst}
	require.NoError(t, storage.SaveWithGroups(all, session.NewGroupTree(all)))

	_, err := NewWebMutator(h).FinishWorktree("web-wt-t", menudata.WorktreeFinishOptions{Into: "-f"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid target branch")
	b, rErr := os.ReadFile(tracked)
	require.NoError(t, rErr)
	require.Equal(t, "uncommitted\n", string(b), "the main checkout's uncommitted change must survive")
	_, statErr := os.Stat(wt)
	require.NoError(t, statErr, "the refused finish must keep the worktree")
}
