//go:build unix

package session

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func must3326(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func chmod3326(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	must3326(t, os.Chmod(path, mode))
	t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
}

// Only where .claude/worktrees leads in the end decides, not the way there,
// and only the worktrees folder itself has to be readable.
func TestIssue3326_LinkedOrSearchOnlyFoldersStillResume(t *testing.T) {
	linkBack := func(claude, worktrees string) func(*testing.T, string) {
		return func(t *testing.T, repo string) {
			must3326(t, os.Mkdir(filepath.Join(repo, "trees"), 0o755))
			must3326(t, os.Mkdir(filepath.Join(repo, "..", "shared"), 0o755))
			must3326(t, os.Symlink(strings.ReplaceAll(worktrees, "REPO", repo), filepath.Join(repo, "..", "shared", "worktrees")))
			must3326(t, os.Symlink(strings.ReplaceAll(claude, "REPO", repo), filepath.Join(repo, ".claude")))
		}
	}
	link := func(target string) func(*testing.T, string) {
		return func(t *testing.T, repo string) {
			must3326(t, os.Symlink(strings.ReplaceAll(target, "REPO", repo), filepath.Join(repo, ".claude")))
		}
	}
	searchOnly := func(dirs ...string) func(*testing.T, string) {
		return func(t *testing.T, repo string) {
			for _, d := range dirs {
				chmod3326(t, filepath.Join(repo, d), 0o311)
			}
		}
	}
	for name, tc := range map[string]struct{ before, after func(*testing.T, string) }{
		"claude links to the session folder":           {before: link(".")},
		"claude links to the session folder, absolute": {before: link("REPO")},
		"shared claude, worktrees links back":          {before: linkBack("REPO/../shared", "REPO/trees")},
		"shared claude, worktrees links back relative": {before: linkBack("../shared", "../repo/trees")},
		"folder name is not UTF-8": {before: func(t *testing.T, repo string) {
			if err := os.Mkdir(filepath.Join(repo, "c\xff"), 0o755); err != nil {
				t.Skip("file system refuses the name")
			}
			link("c\xff")(t, repo)
		}},
		"session folder is search-only": {after: searchOnly("")},
		"claude is search-only":         {after: searchOnly(".claude")},
		"both are search-only":          {after: searchOnly(".claude", "")},
	} {
		t.Run(name, func(t *testing.T) {
			repo, projects := setupIssue3326Repo(t)
			if tc.before != nil {
				tc.before(t, repo)
			}
			wt := moveIntoWorktree(t, repo, projects, "topic", "hello", true)
			if tc.after != nil {
				tc.after(t, repo)
			}
			if got := newIssue3326Instance(repo).locateMovedClaudeConversation(issue3326ID); got.Dir != wt || got.Notice != "" {
				t.Errorf("want worktree %q, got %+v", wt, got)
			}
		})
	}
}

// A folder that cannot be listed but has no worktrees entry is no news.
func TestIssue3326_SearchOnlyFolderWithoutWorktreesStaysQuiet(t *testing.T) {
	for _, dir := range []string{"repo", "shared"} {
		t.Run(dir, func(t *testing.T) {
			repo, _ := setupIssue3326Repo(t)
			if dir == "shared" {
				must3326(t, os.Mkdir(filepath.Join(repo, "..", "shared"), 0o755))
				must3326(t, os.Symlink("../shared", filepath.Join(repo, ".claude")))
			}
			chmod3326(t, filepath.Join(repo, "..", dir), 0o111)
			if got := newIssue3326Instance(repo).locateMovedClaudeConversation(issue3326ID); got != (movedClaudeConversation{}) {
				t.Errorf("want nothing, got %+v", got)
			}
		})
	}
}

// Opening a named pipe waits for a writer: a restart must never do that.
func TestIssue3326_NamedPipeGivesNoticeAtOnce(t *testing.T) {
	for name, pipe := range map[string]string{
		"worktrees is a pipe":              "repo/.claude/worktrees",
		"worktrees links to a pipe inside": "repo/pipe",
		"claude links to a pipe outside":   "pipe",
	} {
		t.Run(name, func(t *testing.T) {
			repo, _ := setupIssue3326Repo(t)
			claude := filepath.Join(repo, ".claude")
			pipe = filepath.Join(repo, "..", pipe)
			switch name {
			case "claude links to a pipe outside":
				must3326(t, os.Symlink(pipe, claude))
			case "worktrees links to a pipe inside":
				must3326(t, os.Mkdir(claude, 0o755))
				must3326(t, os.Symlink(pipe, filepath.Join(claude, "worktrees")))
			default:
				must3326(t, os.Mkdir(claude, 0o755))
			}
			must3326(t, syscall.Mkfifo(pipe, 0o600))
			done := make(chan movedClaudeConversation, 1)
			go func() { done <- newIssue3326Instance(repo).locateMovedClaudeConversation(issue3326ID) }()
			select {
			case got := <-done:
				if !strings.Contains(got.Notice, "could not check the Claude worktree folders") {
					t.Errorf("want a notice, got %+v", got)
				}
			case <-time.After(5 * time.Second):
				t.Error("the lookup waits for a writer on the pipe")
				if w, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = w.Close() // release the reader
				}
				<-done
			}
		})
	}
}

// The worktrees link is swapped between a folder inside and one outside while
// the lookup runs. The folder that was checked must be the one that is listed.
func TestIssue3326_SwappedWorktreesLinkIsNotFollowedOutside(t *testing.T) {
	repo, projects := setupIssue3326Repo(t)
	outside := filepath.Join(repo, "..", "outside")
	must3326(t, os.MkdirAll(filepath.Join(outside, "foreign"), 0o755))
	must3326(t, os.MkdirAll(filepath.Join(repo, "trees", "own"), 0o755))
	must3326(t, os.Mkdir(filepath.Join(repo, ".claude"), 0o755))
	link, next := filepath.Join(repo, ".claude", "worktrees"), filepath.Join(repo, "next")
	must3326(t, os.Symlink("../trees", link))
	moveIntoWorktree(t, repo, projects, "foreign", "hello", false)

	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; !stop.Load(); i++ {
			_ = os.Symlink([]string{outside, "../trees"}[i%2], next)
			_ = os.Rename(next, link)
		}
	}()
	var inside, refused int
	inst := newIssue3326Instance(repo)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		got := inst.locateMovedClaudeConversation(issue3326ID)
		if got.Dir != "" {
			t.Errorf("listed the folder outside: %+v", got)
			break
		}
		if strings.Contains(got.Notice, "resolves outside") {
			refused++
		} else {
			inside++
		}
	}
	stop.Store(true)
	<-done
	if !t.Failed() && (inside == 0 || refused == 0) {
		t.Fatalf("inside %d, refused %d: the swap never hit the lookup, the test proved nothing", inside, refused)
	}
}
