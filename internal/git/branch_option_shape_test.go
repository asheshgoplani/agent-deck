package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A branch name is a bare positional on git command lines (checkout,
// worktree add, merge), so one that starts with '-' is refused up front, as
// git itself refuses to create it.
func TestValidateBranchNameRefusesLeadingDash(t *testing.T) {
	for _, name := range []string{"-f", "--force", "-", "--orphan=x"} {
		if err := ValidateBranchName(name); err == nil {
			t.Errorf("ValidateBranchName(%q) = nil, want an error", name)
		}
	}
	for _, name := range []string{"main", "feat-x", "a/-b"} {
		if err := ValidateBranchName(name); err != nil {
			t.Errorf("ValidateBranchName(%q) = %v, want nil", name, err)
		}
	}
}

// MergeBack never hands an option-shaped target to `git checkout`: the main
// checkout's uncommitted change survives.
func TestMergeBackRefusesOptionShapedTarget(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", repo, "branch", "feat"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	f := filepath.Join(repo, "tracked.txt")
	if err := os.WriteFile(f, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", repo, "add", "tracked.txt"}, {"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "add"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(f, []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MergeBack(repo, "feat", "-f"); err == nil {
		t.Fatal("MergeBack into \"-f\" = nil, want a refusal")
	}
	if b, _ := os.ReadFile(f); string(b) != "uncommitted\n" {
		t.Fatalf("uncommitted change lost: %q", b)
	}
}
