package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Regression for #1396: `worktree finish` on the LAST remaining session must
// delete the session row (targeted delete). Persisting the removal through
// SaveWithGroups(remaining=[]) either trips the empty-sweep guard or, since
// #1550 made saves upsert-only, silently leaves an orphan row pointing at a
// deleted worktree.
func TestRegression_Issue1396_WorktreeFinishLastSessionRemovesRow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("AGENT_DECK_HOME", "")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	const profile = "wtfinish_1396"
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "init")
	wtPath := filepath.Join(home, "wt-1396")
	git("worktree", "add", wtPath, "-b", "wt-branch-1396")

	inst := session.NewInstance("wt-finish-1396", wtPath)
	inst.WorktreePath = wtPath
	inst.WorktreeRepoRoot = repo
	inst.WorktreeBranch = "wt-branch-1396"

	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)); err != nil {
		t.Fatal(err)
	}
	_ = storage.Close()

	handleWorktreeFinish(profile, []string{"wt-finish-1396", "--no-merge", "--force", "--keep-branch"})

	after, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer after.Close()
	exists, err := after.InstanceExists(inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Errorf("#1396: finished last worktree session %s still has a row (orphaned)", inst.ID)
	}
	if _, statErr := os.Stat(wtPath); !os.IsNotExist(statErr) {
		t.Errorf("worktree should have been removed, stat err=%v", statErr)
	}
}
