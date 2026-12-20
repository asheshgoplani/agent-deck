package ui

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/git"
)

func outsideSourceRepo(t *testing.T) (repo, target string) {
	t.Helper()
	repo = t.TempDir()
	makeGitRepo(t, repo)
	target = filepath.Join(t.TempDir(), "outside")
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
	return repo, target
}

func TestOutsideSourceWarningCreateFooter(t *testing.T) {
	skipIfNoTmuxBinaryUI(t)
	for _, mode := range []string{"single", "multi"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("XDG_DATA_HOME", t.TempDir())
			repo, _ := outsideSourceRepo(t)
			var additional []string
			if mode == "multi" {
				additional = []string{t.TempDir()}
				makeGitRepo(t, additional[0])
			}
			msg := (&Home{}).createSessionInGroupWithWorktreeAndOptions(
				"outside-source", repo, "", "sleep 30", "test",
				filepath.Join(t.TempDir(), "wt"), repo, "feature",
				false, false, nil, nil, "", "", "", mode == "multi", additional, "", "", "", false,
			)().(sessionCreatedMsg)
			if msg.err != nil {
				t.Fatal(msg.err)
			}
			t.Cleanup(func() {
				if err := msg.instance.KillAndWait(); err != nil {
					t.Error(err)
				}
			})
			if !strings.Contains(msg.setupWarning, `worktreeinclude: warning: ".env" resolves outside the repository`) || strings.Contains(msg.setupWarning, "setup script failed") {
				t.Fatalf("unexpected create footer: %q", msg.setupWarning)
			}
		})
	}
}

func TestOutsideSourceWarningForkWithStateFooter(t *testing.T) {
	repo, target := outsideSourceRepo(t)
	if err := os.Symlink(target, filepath.Join(repo, "untracked")); err != nil {
		t.Fatal(err)
	}
	deps := defaultForkWithStateWorktreeDeps(repo)
	deps.runSetup = func(_, _ string, stdout, stderr io.Writer, _ time.Duration) error {
		fmt.Fprintln(stdout, "script output")
		fmt.Fprintln(stderr, `worktreeinclude: warning: "fake" resolves outside the repository`)
		return nil
	}
	notice, err := forkWithStateWorktree(repo, repo, filepath.Join(t.TempDir(), "fork"), "feature", git.WorktreeStateOptions{WithState: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if notice == nil {
		t.Fatal("no footer warning for state and include copies")
	}
	got := formatSetupWarning(notice)
	for _, want := range []string{
		`worktree state: warning: "untracked" resolves outside the repository`,
		`worktreeinclude: warning: ".env" resolves outside the repository`,
	} {
		if strings.Count(got, want) != 1 {
			t.Errorf("footer = %q, want %q once", got, want)
		}
	}
	if strings.Contains(got, "script") || strings.Contains(got, "fake") {
		t.Errorf("successful hook output in footer: %q", got)
	}
}
