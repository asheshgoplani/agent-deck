package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func creationGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}
func creationRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	creationGit(t, repo, "init")
	creationGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	return repo
}
func TestCreationWorktreeFailureRefusesFallbackAndCleansPartial(t *testing.T) {
	t.Run("branch occupied", func(t *testing.T) { testCreationWorktreeFailure(t, false) })
	t.Run("post-create error", func(t *testing.T) { testCreationWorktreeFailure(t, true) })
}

func testCreationWorktreeFailure(t *testing.T, postCreate bool) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	repoA, repoB := creationRepo(t), creationRepo(t)
	settings := session.GetWorktreeSettings()
	branch := settings.ApplyBranchPrefix("r1-isolation")
	if postCreate {
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		script := "#!/bin/sh\ncase \"$*\" in *\"worktree add\"*) \"" + realGit + "\" \"$@\"; exit 1;; esac\nexec \"" + realGit + "\" \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	} else {
		creationGit(t, repoB, "checkout", "-b", branch)
	}
	beforeA := creationGit(t, repoA, "worktree", "list", "--porcelain")
	beforeB := creationGit(t, repoB, "worktree", "list", "--porcelain")
	inst := &session.Instance{ID: "r1-worktree-failure", Tool: "shell", ProjectPath: repoA}
	err := applyCreationExtras(inst, "", []string{repoB}, "r1-isolation", false, "")
	if err == nil {
		t.Fatal("requested isolation silently fell back to original repository")
	}
	if !strings.Contains(err.Error(), "worktree") {
		t.Fatalf("missing worktree diagnostic: %v", err)
	}
	if got := creationGit(t, repoA, "worktree", "list", "--porcelain"); got != beforeA {
		t.Fatalf("partial worktree remains: %s", got)
	}
	if got := creationGit(t, repoB, "worktree", "list", "--porcelain"); got != beforeB {
		t.Fatalf("original worktree changed: %s", got)
	}
	if _, err := os.Stat(inst.MultiRepoTempDir); !os.IsNotExist(err) {
		t.Fatalf("owned workspace remains: %v", err)
	}
	for _, repo := range []string{repoA, repoB} {
		if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
			t.Fatalf("original repository damaged: %v", err)
		}
	}
}

func TestOutsideSourceWarningStrictCreation(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	repo := creationRepo(t)
	target := filepath.Join(t.TempDir(), "outside")
	for path, content := range map[string]string{
		target:                                  "fixture",
		filepath.Join(repo, ".gitignore"):       ".env\n",
		filepath.Join(repo, ".worktreeinclude"): ".env\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(repo, ".env")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	inst := &session.Instance{ID: "outside-warning", Tool: "shell", ProjectPath: repo}
	additional := []string{creationRepo(t)}
	var err error
	stderr := captureStderr(t, func() {
		err = applyCreationExtras(inst, "", additional, "feature", false, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(stderr, `worktreeinclude: warning: ".env" resolves outside the repository`) != 1 {
		t.Fatalf("missing or duplicate outside-source warning on stderr: %q", stderr)
	}
}

func TestWorktreeWarningCreationJSON(t *testing.T) {
	for _, mode := range []string{"single", "multi", "launch", "launch-multi"} {
		t.Run(mode, func(t *testing.T) {
			home, env := installDefaultsCLIHome(t)
			repo := creationRepo(t)
			for _, name := range []string{".gitignore", ".worktreeinclude"} {
				if err := os.WriteFile(filepath.Join(repo, name), []byte(".env\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(target, []byte("data"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(repo, ".env")); err != nil {
				t.Fatal(err)
			}
			verb := "add"
			if strings.HasPrefix(mode, "launch") {
				verb = "launch"
				t.Cleanup(func() { runAgentDeckEnv(t, home, "", env, "session", "stop", "warning") })
			}
			args := []string{verb, "--json", "--no-parent", "-t", "warning", "-c", "shell", "-w", "warning-test"}
			if verb == "launch" {
				args = append(args, "--no-wait")
			}
			if strings.HasSuffix(mode, "multi") {
				args = append(args, "--additional-path", creationRepo(t))
			}
			stdout, stderr, code := runAgentDeckEnv(t, home, "", env, append(args, repo)...)
			if code != 0 {
				t.Fatalf("%s exited %d: %s", verb, code, stderr)
			}
			var result struct {
				ID       string   `json:"id"`
				Warnings []string `json:"worktree_warnings"`
			}
			if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.ID == "" {
				t.Fatalf("creation JSON: %q, %v", stdout, err)
			}
			if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], `".env" resolves outside`) || strings.Count(stderr, "resolves outside") != 1 {
				t.Fatalf("warnings = %q, stderr = %q", result.Warnings, stderr)
			}
		})
	}
}
