package git

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// symlinkBranchWorktree builds a repository whose main checkout holds the
// ignored files named in .worktreeinclude, and a branch that commits the given
// symbolic links at those same paths. It returns the repository and a worktree
// checked out on that branch, the shape a new agent-deck worktree has.
func symlinkBranchWorktree(t *testing.T, gitignore, include string, links map[string]string, files map[string]string) (string, string) {
	t.Helper()
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	writeFile(t, filepath.Join(repoDir, ".gitignore"), gitignore)
	writeFile(t, filepath.Join(repoDir, ".worktreeinclude"), include)
	gitAdd(t, repoDir, ".gitignore")
	gitAdd(t, repoDir, ".worktreeinclude")
	gitCommit(t, repoDir, "setup")
	runGit("branch", "-M", "main")

	runGit("checkout", "-q", "-b", "linked")
	for name, target := range links {
		full := filepath.Join(repoDir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, full); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		runGit("add", "-f", name)
	}
	gitCommit(t, repoDir, "commit links")
	runGit("checkout", "-q", "main")

	for name, content := range files {
		writeFile(t, filepath.Join(repoDir, name), content)
	}

	worktreeDir := filepath.Join(t.TempDir(), "wt")
	runGit("worktree", "add", "-q", worktreeDir, "linked")
	return repoDir, worktreeDir
}

func assertNoEntries(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("files were written outside the worktree into %s: %q", dir, names)
	}
}

// A file whose destination in the new worktree is a committed symbolic link
// is skipped with a warning; nothing is written where the link points.
func TestProcessWorktreeInclude_SkipsSymlinkedFileDestination(t *testing.T) {
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside")
	repoDir, worktreeDir := symlinkBranchWorktree(t,
		".env\nlocal.json\n",
		".env\nlocal.json\n",
		map[string]string{".env": outside},
		map[string]string{".env": "SECRET=hunter2", "local.json": `{"ok":true}`},
	)

	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Errorf("copy followed the destination link to %s (err=%v)", outside, err)
	}
	assertNoEntries(t, outsideDir)
	if !strings.Contains(stderr.String(), ".env") || !strings.Contains(stderr.String(), "symlink") {
		t.Errorf("expected a symlink warning for .env, got %q", stderr.String())
	}
	got, err := os.ReadFile(filepath.Join(worktreeDir, "local.json"))
	if err != nil || string(got) != `{"ok":true}` {
		t.Errorf("normal include not copied: %q, %v", got, err)
	}
}

// A directory whose destination is a committed symbolic link is skipped with
// a warning; the linked directory stays empty.
func TestProcessWorktreeInclude_SkipsSymlinkedDirectoryDestination(t *testing.T) {
	outsideDir := t.TempDir()
	repoDir, worktreeDir := symlinkBranchWorktree(t,
		".claude/\n",
		".claude/\n",
		map[string]string{".claude": outsideDir},
		map[string]string{".claude/settings.local.json": `{"k":"v"}`},
	)

	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertNoEntries(t, outsideDir)
	if !strings.Contains(stderr.String(), ".claude") || !strings.Contains(stderr.String(), "symlink") {
		t.Errorf("expected a symlink warning for .claude, got %q", stderr.String())
	}
}

// A file under a destination directory that is a committed symbolic link is
// skipped: the parent link is not followed either.
func TestProcessWorktreeInclude_SkipsDestinationUnderSymlinkedParent(t *testing.T) {
	outsideDir := t.TempDir()
	repoDir, worktreeDir := symlinkBranchWorktree(t,
		".claude/settings.local.json\n",
		".claude/settings.local.json\n",
		map[string]string{".claude": outsideDir},
		map[string]string{".claude/settings.local.json": `{"k":"v"}`},
	)

	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertNoEntries(t, outsideDir)
	if !strings.Contains(stderr.String(), "symlink") {
		t.Errorf("expected a symlink warning, got %q", stderr.String())
	}
}

// Inside a copied directory, an entry whose destination is a committed
// symbolic link is skipped with a warning and the other entries still copy.
func TestProcessWorktreeInclude_SkipsSymlinkInsideCopiedDirectory(t *testing.T) {
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "key")
	repoDir, worktreeDir := symlinkBranchWorktree(t,
		".secrets/\n",
		".secrets/\n",
		map[string]string{".secrets/key.pem": outside},
		map[string]string{".secrets/key.pem": "PRIVATE", ".secrets/other.pem": "OTHER"},
	)

	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Errorf("copy followed the destination link to %s (err=%v)", outside, err)
	}
	assertNoEntries(t, outsideDir)
	if !strings.Contains(stderr.String(), "key.pem") || !strings.Contains(stderr.String(), "symlink") {
		t.Errorf("expected a symlink warning for key.pem, got %q", stderr.String())
	}
	got, err := os.ReadFile(filepath.Join(worktreeDir, ".secrets", "other.pem"))
	if err != nil || string(got) != "OTHER" {
		t.Errorf("sibling file not copied: %q, %v", got, err)
	}
}

// A copied file is never wider than its source.
func TestProcessWorktreeInclude_CopyKeepsSourceMode(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)
	writeFile(t, filepath.Join(repoDir, ".gitignore"), ".env\n")
	writeFile(t, filepath.Join(repoDir, ".worktreeinclude"), ".env\n")
	gitAdd(t, repoDir, ".gitignore")
	gitAdd(t, repoDir, ".worktreeinclude")
	gitCommit(t, repoDir, "setup")
	writeFile(t, filepath.Join(repoDir, ".env"), "SECRET=1")
	if err := os.Chmod(filepath.Join(repoDir, ".env"), 0o600); err != nil {
		t.Fatal(err)
	}

	worktreeDir := t.TempDir()
	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	info, err := os.Stat(filepath.Join(worktreeDir, ".env"))
	if err != nil {
		t.Fatalf("expected .env to be copied: %v", err)
	}
	if perm := info.Mode().Perm(); perm&^0o600 != 0 {
		t.Errorf("copied mode %o is wider than the source 0600", perm)
	}
}
