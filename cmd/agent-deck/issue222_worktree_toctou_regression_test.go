package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression for #222: `agent-deck add -w` checked whether the worktree path
// existed with os.Stat and only then asked git to create it. Anything that
// made the path appear between the check and the create (the TOCTOU window)
// slipped past the friendly "worktree already exists" refusal and surfaced as
// a raw git failure. The fix lets git do the existence check atomically and
// maps git's "already exists" error to the friendly refusal.
//
// A dangling symlink at the worktree path reproduces that window
// deterministically: os.Stat follows the link and reports "not there", while
// git lstat()s the path and refuses because it exists. Every case must end in
// the friendly refusal, whatever the existence check in front of git says.
func TestRegression_Issue222_AddWorktreePathTakenIsRefusedByGit(t *testing.T) {
	cases := []struct {
		name  string
		block func(t *testing.T, path string)
	}{
		{
			// Path appears after a stat-based check would have passed.
			name: "dangling_symlink_race_window",
			block: func(t *testing.T, path string) {
				if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), path); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			// Path already present (non-empty directory).
			name: "non_empty_directory",
			block: func(t *testing.T, path string) {
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "keep.txt"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			repo := filepath.Join(home, "project")
			if err := os.MkdirAll(repo, 0o755); err != nil {
				t.Fatal(err)
			}
			runFixtureGit(t, repo, "init")
			runFixtureGit(t, repo, "config", "user.name", "Fixture")
			runFixtureGit(t, repo, "config", "user.email", "fixture@example.invalid")
			runFixtureGit(t, repo, "commit", "--allow-empty", "-m", "init")

			// Already carries the default "feature/" branch prefix, so the
			// prefix is not applied again and the path is known up front.
			const branch = "feature/race-branch"
			wtPath := filepath.Join(repo, ".worktrees", "feature-race-branch")
			if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
				t.Fatal(err)
			}
			tc.block(t, wtPath)

			stdout, stderr, code := runAgentDeck(t, home,
				"add", repo, "--title", "racer", "--no-parent", "-c", "shell",
				"--worktree", branch, "--new-branch", "--location", "subdirectory")
			if code == 0 {
				t.Fatalf("add into a taken worktree path succeeded\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
			}
			if !strings.Contains(stderr, "Error: worktree already exists at "+wtPath) {
				t.Errorf("stderr lacks the friendly refusal for %s; got:\n%s", wtPath, stderr)
			}
			if !strings.Contains(stderr, "Tip: Use 'agent-deck add "+wtPath+"'") {
				t.Errorf("stderr lacks the reuse tip; got:\n%s", stderr)
			}
			if strings.Contains(stderr, "failed to create worktree") {
				t.Errorf("git's existence refusal leaked as a raw creation failure:\n%s", stderr)
			}
		})
	}
}
