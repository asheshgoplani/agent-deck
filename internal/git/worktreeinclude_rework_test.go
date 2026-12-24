package git

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openTestRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func includeRepo(t *testing.T, pattern string, files map[string]string) string {
	t.Helper()
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)
	writeFile(t, filepath.Join(repoDir, ".gitignore"), pattern+"\n")
	writeFile(t, filepath.Join(repoDir, ".worktreeinclude"), pattern+"\n")
	gitAdd(t, repoDir, ".gitignore")
	gitAdd(t, repoDir, ".worktreeinclude")
	gitCommit(t, repoDir, "setup")
	for name, content := range files {
		writeFile(t, filepath.Join(repoDir, name), content)
	}
	return repoDir
}

// A copy that fails part way does not leave a file behind, because a later run
// would keep it as already present.
func TestCopyFile_RemovesPartialCopyOnError(t *testing.T) {
	worktreeDir := t.TempDir()
	root := openTestRoot(t, worktreeDir)

	// Opening a directory succeeds, reading from it fails, so the destination
	// is created and the copy then fails.
	srcDir := t.TempDir()
	if err := copyFile(root, srcDir, "partial.env", 0o600); err == nil {
		t.Fatal("expected the copy to fail")
	}
	if _, err := os.Lstat(filepath.Join(worktreeDir, "partial.env")); !os.IsNotExist(err) {
		t.Errorf("failed copy left partial.env behind (err=%v)", err)
	}
}

// A destination whose parent is a regular file in the worktree is not written,
// and the run reports it instead of failing.
func TestProcessWorktreeInclude_RegularFileParentIsNotWrittenThrough(t *testing.T) {
	repoDir := includeRepo(t, "conf/secret.env", map[string]string{"conf/secret.env": "S=1"})
	worktreeDir := t.TempDir()
	writeFile(t, filepath.Join(worktreeDir, "conf"), "tracked")

	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(worktreeDir, "conf"))
	if err != nil || string(got) != "tracked" {
		t.Errorf("conf changed: %q, %v", got, err)
	}
	if !strings.Contains(stderr.String(), "conf/secret.env") {
		t.Errorf("expected a warning for conf/secret.env, got %q", stderr.String())
	}
}

// An existing destination that is a hard link to a file elsewhere is left as
// it is, for a single file and for a file inside a copied directory.
func TestProcessWorktreeInclude_LeavesExistingHardLinkedDestinations(t *testing.T) {
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "f")
	outsideNested := filepath.Join(outsideDir, "n")
	writeFile(t, outsideFile, "ORIGINAL")
	writeFile(t, outsideNested, "ORIGINAL")

	repoDir := includeRepo(t, ".env\n.claude/", map[string]string{
		".env":                        "NEW",
		".claude/settings.local.json": "NEW",
	})
	worktreeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(worktreeDir, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outsideFile, filepath.Join(worktreeDir, ".env")); err != nil {
		t.Skipf("cannot create hard link: %v", err)
	}
	if err := os.Link(outsideNested, filepath.Join(worktreeDir, ".claude", "settings.local.json")); err != nil {
		t.Skipf("cannot create hard link: %v", err)
	}

	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, p := range []string{outsideFile, outsideNested} {
		if got, _ := os.ReadFile(p); string(got) != "ORIGINAL" {
			t.Errorf("%s was written through a hard link: %q", p, got)
		}
	}
}

// Even when a parent component turns into a link after the checks ran, the
// writes cannot leave the worktree: they all go through os.Root.
func TestCopyHelpers_StayInsideRootWhenParentIsLink(t *testing.T) {
	outsideDir := t.TempDir()
	worktreeDir := t.TempDir()
	if err := os.Symlink(outsideDir, filepath.Join(worktreeDir, "lnk")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	root := openTestRoot(t, worktreeDir)

	srcFile := filepath.Join(t.TempDir(), "s")
	writeFile(t, srcFile, "DATA")
	if err := copyFile(root, srcFile, "lnk/x", 0o600); err == nil {
		t.Error("expected copyFile through a link that leaves the root to fail")
	}

	srcDir := t.TempDir()
	writeFile(t, filepath.Join(srcDir, "lnk/sub/a"), "DATA")
	var stderr bytes.Buffer
	_ = copyDir(root, srcDir, "lnk/sub", &stderr)

	assertNoEntries(t, outsideDir)
}

// A link in the main checkout is copied as the regular file it names, as
// before this change: the worktree gets a plain file, never a link, and its
// mode is no wider than the file's.
func TestProcessWorktreeInclude_SourceLinkCopiedAsPlainFile(t *testing.T) {
	shared := filepath.Join(t.TempDir(), "shared.env")
	writeFile(t, shared, "SHARED=1")
	if err := os.Chmod(shared, 0o600); err != nil {
		t.Fatal(err)
	}
	repoDir := includeRepo(t, ".env", nil)
	if err := os.Symlink(shared, filepath.Join(repoDir, ".env")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	worktreeDir := t.TempDir()

	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	info, err := os.Lstat(filepath.Join(worktreeDir, ".env"))
	if err != nil {
		t.Fatalf("expected .env to be copied: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Errorf("copied .env is not a regular file: %v", info.Mode())
	}
	if perm := info.Mode().Perm(); perm&^0o600 != 0 {
		t.Errorf("copied mode %o is wider than the source 0600", perm)
	}
	if got, _ := os.ReadFile(filepath.Join(worktreeDir, ".env")); string(got) != "SHARED=1" {
		t.Errorf("content = %q", got)
	}
}

func TestProcessWorktreeInclude_SourceWarnings(t *testing.T) {
	for _, tc := range []struct {
		name, pattern, entry string
		outside              bool
	}{
		{"direct outside", ".env", ".env", true},
		{"nested outside", "config/", "config/local.env", true},
		{"direct inside", ".env", ".env", false},
		{"nested inside", "config/", "config/local.env", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := includeRepo(t, tc.pattern+"\nplain.txt", map[string]string{"plain.txt": "plain"})
			target := filepath.Join(repo, "shared")
			if tc.outside {
				target = filepath.Join(t.TempDir(), "shared")
			}
			writeFile(t, target, "shared data")
			// Reach the checkout through an alias and resolve a two-hop link.
			alias := filepath.Join(t.TempDir(), "checkout")
			if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, tc.entry)), 0o755); err != nil {
				t.Fatal(err)
			}
			for link, dest := range map[string]string{
				alias:                         repo,
				filepath.Join(repo, "hop"):    target,
				filepath.Join(repo, tc.entry): filepath.Join(repo, "hop"),
			} {
				if err := os.Symlink(dest, link); err != nil {
					t.Skipf("cannot create symlink: %v", err)
				}
			}

			worktree := t.TempDir()
			var stderr bytes.Buffer
			if err := ProcessWorktreeInclude(alias, worktree, &stderr); err != nil {
				t.Fatal(err)
			}
			for rel, want := range map[string]string{tc.entry: "shared data", "plain.txt": "plain"} {
				path := filepath.Join(worktree, rel)
				if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("%s: expected a regular file, got %v, %v", rel, info, err)
				}
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Errorf("%s: got %q, %v, want %q", rel, got, err, want)
				}
			}
			want := ""
			if tc.outside {
				want = "worktreeinclude: warning: \"" + tc.entry + "\" resolves outside the repository\n"
			}
			if got := stderr.String(); got != want {
				t.Errorf("stderr = %q, want %q", got, want)
			}
			if tc.outside && strings.Contains(stderr.String(), target) {
				t.Errorf("warning leaked private target path %q: %q", target, stderr.String())
			}
		})
	}
}

func TestCreateWorktreeWithStateAndSetup_SourceWarnings(t *testing.T) {
	parent := t.TempDir()
	createTestRepo(t, parent)
	outside := filepath.Join(t.TempDir(), "shared")
	writeFile(t, outside, "shared data")
	for link, target := range map[string]string{"external": outside, "internal": "README.md"} {
		if err := os.Symlink(target, filepath.Join(parent, link)); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
	}
	child := filepath.Join(t.TempDir(), "child")
	var stdout, stderr bytes.Buffer
	setupErr, err := CreateWorktreeWithStateAndSetup(parent, child, "fork-warnings",
		WorktreeStateOptions{WithState: true}, &stdout, &stderr, 0)
	if err != nil || setupErr != nil {
		t.Fatalf("create worktree: %v, setup: %v", err, setupErr)
	}
	if got, err := os.Readlink(filepath.Join(child, "external")); err != nil || got != outside {
		t.Errorf("external link = %q, %v, want %q", got, err, outside)
	}
	const want = "worktree state: warning: \"external\" resolves outside the repository\n"
	if got := stderr.String(); got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestOutsideSourceWarningDisplayWidth(t *testing.T) {
	entry := strings.Repeat("界", 60)
	repo := includeRepo(t, entry, nil)
	target := filepath.Join(t.TempDir(), "shared")
	writeFile(t, target, "data")
	if err := os.Symlink(target, filepath.Join(repo, entry)); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	var stderr bytes.Buffer
	worktree := t.TempDir()
	if err := ProcessWorktreeInclude(repo, worktree, &stderr); err != nil {
		t.Fatal(err)
	}
	// The quoted entry has 80 display cells, including the ellipsis.
	want := "worktreeinclude: warning: \"" + strings.Repeat("界", 38) + "…\" resolves outside the repository\n"
	if got := stderr.String(); got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
	if data, err := os.ReadFile(filepath.Join(worktree, entry)); err != nil || string(data) != "data" {
		t.Fatalf("copy under original name = %q, %v", data, err)
	}
}

func TestOutsideSourceWarningControlCharsAndNilStderr(t *testing.T) {
	repo := includeRepo(t, "config", nil)
	target := filepath.Join(t.TempDir(), "shared")
	writeFile(t, target, "data")
	if err := os.MkdirAll(filepath.Join(repo, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	evilName := "line1\n\x1b[31mline2"
	if err := os.Symlink(target, filepath.Join(repo, "config", evilName)); err != nil {
		t.Skipf("cannot create symlink with control chars: %v", err)
	}

	var stderr bytes.Buffer
	worktree := t.TempDir()
	if err := ProcessWorktreeInclude(repo, worktree, &stderr); err != nil {
		t.Fatal(err)
	}
	got := stderr.String()
	const want = "worktreeinclude: warning: \"config/line1\\n\\x1b[31mline2\" resolves outside the repository\n"
	if got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
	if strings.Count(got, "\n") != 1 || strings.Contains(got, "\x1b") {
		t.Errorf("warning must be a single sanitized line, got %q", got)
	}

	// Nil stderr must not panic.
	worktreeNil := t.TempDir()
	if err := ProcessWorktreeInclude(repo, worktreeNil, nil); err != nil {
		t.Fatalf("ProcessWorktreeInclude with nil stderr: %v", err)
	}
}

// Destination directory creation falls between source inspection and copying.
// Replacing a regular file there must never copy outside bytes silently or
// give them the old file's more permissive mode.
func TestProcessWorktreeInclude_SourceSwapWarning(t *testing.T) {
	const entry = "config/local.env"
	repo := includeRepo(t, entry, map[string]string{entry: "original"})
	source := filepath.Join(repo, entry)
	if err := os.Chmod(source, 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "shared")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	swapped := false
	testHookBeforeOpenDir = func(rel string) {
		if rel != "config" || swapped {
			return
		}
		swapped = true
		if err := os.Rename(source, source+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, source); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { testHookBeforeOpenDir = nil })
	var stderr bytes.Buffer
	dst := t.TempDir()
	if err := ProcessWorktreeInclude(repo, dst, &stderr); err != nil {
		t.Fatal(err)
	}
	if !swapped {
		t.Fatal("source swap was not injected")
	}
	copied := filepath.Join(dst, entry)
	data, err := os.ReadFile(copied)
	if err != nil {
		t.Fatal(err)
	}
	switch string(data) {
	case "original":
		if stderr.Len() != 0 {
			t.Errorf("original file got the replacement's warning: %q", stderr.String())
		}
	case "outside":
		if !strings.Contains(stderr.String(), `"config/local.env" resolves outside the repository`) {
			t.Errorf("outside copy missing warning: %q", stderr.String())
		}
		if info, err := os.Stat(copied); err != nil || info.Mode().Perm()&^0o600 != 0 {
			t.Errorf("outside copy has stale permissions: %v, %v", info, err)
		}
	default:
		t.Fatalf("unexpected contents: %q", data)
	}
}

// A resolved path is a snapshot. Once classified, neither its leaf nor
// its parents may be redirected through a new link before the file opens.
func TestCopyFile_RejectsSymlinkSwapAfterResolution(t *testing.T) {
	for _, swap := range []string{"leaf", "parent"} {
		t.Run(swap, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "config")
			src := filepath.Join(dir, "local.env")
			writeFile(t, src, "original")
			outside := t.TempDir()
			writeFile(t, filepath.Join(outside, "local.env"), "replacement")
			resolved, err := filepath.EvalSymlinks(src)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(resolved)
			if err != nil {
				t.Fatal(err)
			}
			from, to := dir, outside
			if swap == "leaf" {
				from, to = src, filepath.Join(outside, "local.env")
			}
			if err := os.Rename(from, from+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(to, from); err != nil {
				t.Fatal(err)
			}
			dst := t.TempDir()
			if err := copyFile(openTestRoot(t, dst), resolved, "local.env", info.Mode()); err == nil {
				t.Error("followed a link inserted after source resolution")
			}
			if _, err := os.Lstat(filepath.Join(dst, "local.env")); !os.IsNotExist(err) {
				t.Errorf("unexpected destination after swap: %v", err)
			}
		})
	}
}
