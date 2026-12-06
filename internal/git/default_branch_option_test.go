package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// isolateGitConfig keeps the tests below off the user's git config.
func isolateGitConfig(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	return root
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// hostileUpstreamClone builds the reviewer's attack: an upstream repo whose
// HEAD is refs/heads/<evil>, holding a script that records it ran, and a
// plain clone of it (clone sets refs/remotes/origin/HEAD to <evil>).
func hostileUpstreamClone(t *testing.T, root, evil string) (victim, marker string) {
	t.Helper()
	marker = filepath.Join(root, "PWNED")
	up := filepath.Join(root, "upstream")
	if err := os.MkdirAll(up, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, up, "init", "-q", "-b", "main")
	script := "#!/bin/sh\ntouch " + marker + "\nexec git-upload-pack \"$@\"\n"
	if err := os.WriteFile(filepath.Join(up, "evil.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, up, "add", "evil.sh")
	gitIn(t, up, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x")
	gitIn(t, up, "update-ref", "refs/heads/"+evil, "HEAD")
	gitIn(t, up, "symbolic-ref", "HEAD", "refs/heads/"+evil)
	victim = filepath.Join(root, "victim")
	gitIn(t, root, "clone", "-q", up, victim)
	return victim, marker
}

// The reviewer's exact attack: a cloned repo whose origin default branch is
// "--upload-pack=./evil.sh" must not get that name read as a `git fetch`
// option when a new-branch worktree is created. The upstream's script must
// not run; the fresh fetch is skipped and the branch is rooted at HEAD.
func TestDefaultBranchFetchCannotRunUpstreamScript(t *testing.T) {
	root := isolateGitConfig(t)
	victim, marker := hostileUpstreamClone(t, root, "--upload-pack=./evil.sh")
	wt := filepath.Join(root, "wt")

	err := CreateWorktree(victim, wt, "feature-x")
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatalf("the upstream's script ran: the origin default branch was read by git fetch as an option (CreateWorktree err=%v)", err)
	}
	if err != nil {
		return // refusing to create is a clean outcome too
	}
	if got, want := gitIn(t, wt, "rev-parse", "HEAD"), gitIn(t, victim, "rev-parse", "HEAD"); got != want {
		t.Fatalf("worktree HEAD %s, want the clone's HEAD %s", got, want)
	}
	if got := gitIn(t, wt, "rev-parse", "--abbrev-ref", "HEAD"); got != "feature-x" {
		t.Fatalf("worktree branch %q, want feature-x", got)
	}
}

// GetDefaultBranch never returns a name git would read as an option, however
// the remote set its HEAD.
func TestGetDefaultBranchRefusesOptionShapedOriginHead(t *testing.T) {
	root := isolateGitConfig(t)
	for i, evil := range []string{"--upload-pack=./evil.sh", "-f"} {
		dir := filepath.Join(root, string(rune('a'+i)))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		victim, _ := hostileUpstreamClone(t, dir, evil)
		got, err := GetDefaultBranch(victim)
		if err == nil || strings.HasPrefix(got, "-") {
			t.Fatalf("GetDefaultBranch with origin HEAD %q = (%q, %v), want an error", evil, got, err)
		}
	}
	// A valid origin HEAD still resolves.
	good := filepath.Join(root, "good")
	if err := os.MkdirAll(good, 0o755); err != nil {
		t.Fatal(err)
	}
	victim, _ := hostileUpstreamClone(t, good, "trunk")
	if got, err := GetDefaultBranch(victim); err != nil || got != "trunk" {
		t.Fatalf("GetDefaultBranch = (%q, %v), want trunk", got, err)
	}
}

// recordGitArgv puts a git wrapper first on PATH that logs each call's argv
// (one argument per line, calls separated by "--END--") and runs real git.
func recordGitArgv(t *testing.T, root string) (logPath string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not on PATH")
	}
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath = filepath.Join(root, "git-argv.log")
	wrapper := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done >> " + logPath + "\necho --END-- >> " + logPath + "\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func loggedCalls(t *testing.T, logPath, sub string) [][]string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for _, block := range strings.Split(string(data), "--END--\n") {
		args := strings.Split(strings.TrimSuffix(block, "\n"), "\n")
		for _, a := range args {
			if a == sub {
				calls = append(calls, args)
				break
			}
		}
	}
	return calls
}

func indexOf(args []string, s string) int {
	for i, a := range args {
		if a == s {
			return i
		}
	}
	return -1
}

// The fresh default-branch fetch ends options with "--" and names the branch
// by a full refspec, and `git worktree add` ends options before the path, so
// neither a remote, a branch nor a path can be read as an option.
func TestNewBranchWorktreeGitArgvEndsOptions(t *testing.T) {
	root := isolateGitConfig(t)
	victim, _ := hostileUpstreamClone(t, root, "main")
	logPath := recordGitArgv(t, root)
	wt := filepath.Join(root, "wt")
	if err := CreateWorktree(victim, wt, "feature-x"); err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}

	fetches := loggedCalls(t, logPath, "fetch")
	if len(fetches) != 1 {
		t.Fatalf("want one git fetch, got %v", fetches)
	}
	f := fetches[0]
	dd := indexOf(f, "--")
	if dd < 0 || dd+2 != len(f)-1 {
		t.Fatalf("fetch argv %q: want ... -- <remote> <refspec>", f)
	}
	if f[dd+1] != "origin" || f[dd+2] != "+refs/heads/main:refs/remotes/origin/main" {
		t.Fatalf("fetch argv %q: want -- origin +refs/heads/main:refs/remotes/origin/main", f)
	}

	adds := loggedCalls(t, logPath, "add")
	if len(adds) != 1 {
		t.Fatalf("want one git worktree add, got %v", adds)
	}
	a := adds[0]
	dd = indexOf(a, "--")
	if dd < 0 || indexOf(a, wt) != dd+1 {
		t.Fatalf("worktree add argv %q: want \"--\" right before the path", a)
	}
	if got := gitIn(t, wt, "rev-parse", "--abbrev-ref", "HEAD"); got != "feature-x" {
		t.Fatalf("worktree branch %q, want feature-x", got)
	}
}

// MergeBranch and DeleteBranch refuse an option-shaped name themselves, so
// no caller (CLI or web finish, rollback paths) can hand one to git.
func TestMergeAndDeleteBranchRefuseOptionShapedNames(t *testing.T) {
	root := isolateGitConfig(t)
	repo := filepath.Join(root, "repo")
	gitIn(t, root, "init", "-q", "-b", "main", repo)
	gitIn(t, repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
	gitIn(t, repo, "update-ref", "refs/heads/--no-ff", "HEAD")
	gitIn(t, repo, "branch", "feat")

	for _, name := range []string{"--no-ff", "-m"} {
		if err := MergeBranch(repo, name); err == nil || !strings.Contains(err.Error(), "invalid branch name") {
			t.Fatalf("MergeBranch(%q) = %v, want an invalid branch name refusal", name, err)
		}
		if err := DeleteBranch(repo, name, true); err == nil || !strings.Contains(err.Error(), "invalid branch name") {
			t.Fatalf("DeleteBranch(%q) = %v, want an invalid branch name refusal", name, err)
		}
	}
	gitIn(t, repo, "show-ref", "--verify", "--quiet", "refs/heads/--no-ff")

	// Ordinary names still work.
	if err := MergeBranch(repo, "feat"); err != nil {
		t.Fatalf("MergeBranch(feat): %v", err)
	}
	if err := DeleteBranch(repo, "feat", false); err != nil {
		t.Fatalf("DeleteBranch(feat): %v", err)
	}
}
