package git

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// swapDirForLinkAt makes testHookBeforeOpenDir replace the worktree directory
// rel with a relative link to elsewhere (also inside the worktree) once, right
// after the copy has checked it. This is the window between the check and the use.
func swapDirForLinkAt(t *testing.T, worktreeDir, rel, elsewhere string) *bool {
	t.Helper()
	swapped := false
	testHookBeforeOpenDir = func(got string) {
		if got != rel || swapped {
			return
		}
		swapped = true
		full := filepath.Join(worktreeDir, filepath.FromSlash(rel))
		if err := os.Rename(full, full+".orig"); err != nil {
			t.Errorf("rename %s: %v", rel, err)
			return
		}
		target, err := filepath.Rel(filepath.Dir(full), filepath.Join(worktreeDir, filepath.FromSlash(elsewhere)))
		if err != nil {
			t.Errorf("rel: %v", err)
			return
		}
		if err := os.Symlink(target, full); err != nil {
			t.Errorf("symlink %s: %v", rel, err)
		}
	}
	t.Cleanup(func() { testHookBeforeOpenDir = nil })
	return &swapped
}

// assertNotWrittenThroughLink fails when dir, the target of the swapped-in
// link, received any entry.
func assertNotWrittenThroughLink(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	for _, e := range entries {
		t.Errorf("copy was written through the swapped-in link into %s: %s", dir, e.Name())
	}
}

// A parent directory that becomes a link after it was checked is refused, even
// though the link stays inside the worktree.
func TestProcessWorktreeInclude_ParentSwappedForLinkAfterCheck(t *testing.T) {
	repoDir := includeRepo(t, ".claude/settings.local.json", map[string]string{
		".claude/settings.local.json": "LOCAL",
	})
	worktreeDir := t.TempDir()
	for _, d := range []string{".claude", "elsewhere"} {
		if err := os.MkdirAll(filepath.Join(worktreeDir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	swapped := swapDirForLinkAt(t, worktreeDir, ".claude", "elsewhere")

	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !*swapped {
		t.Fatal("the check-to-use window for .claude was never reached")
	}
	assertNotWrittenThroughLink(t, filepath.Join(worktreeDir, "elsewhere"))
	if !strings.Contains(stderr.String(), ".claude") || !strings.Contains(stderr.String(), "symlink") {
		t.Errorf("expected a symlink warning for .claude, got %q", stderr.String())
	}
}

// A subdirectory inside a copied directory that becomes a link after it was
// checked is refused the same way.
func TestProcessWorktreeInclude_CopiedSubdirSwappedForLinkAfterCheck(t *testing.T) {
	repoDir := includeRepo(t, ".claude/", map[string]string{
		".claude/sub/deep/a.md": "A",
	})
	worktreeDir := t.TempDir()
	for _, d := range []string{".claude/sub/deep", ".claude/sub/elsewhere"} {
		if err := os.MkdirAll(filepath.Join(worktreeDir, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	swapped := swapDirForLinkAt(t, worktreeDir, ".claude/sub/deep", ".claude/sub/elsewhere")

	var stderr bytes.Buffer
	if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !*swapped {
		t.Fatal("the check-to-use window for .claude/sub/deep was never reached")
	}
	assertNotWrittenThroughLink(t, filepath.Join(worktreeDir, ".claude", "sub", "elsewhere"))
	if !strings.Contains(stderr.String(), ".claude/sub/deep") || !strings.Contains(stderr.String(), "symlink") {
		t.Errorf("expected a symlink warning for .claude/sub/deep, got %q", stderr.String())
	}
}
