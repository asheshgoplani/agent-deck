package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"al.essio.dev/pkg/shellescape"
)

// Issue #3326: Claude Code's EnterWorktree moves the conversation into
// <repo>/.claude/worktrees/<name> and files the transcript under that dir's
// project key. A restart must resume that exact conversation from the
// worktree, never launch a blank `--session-id` over the old id silently.

const issue3326ID = "3326aaaa-3326-4326-8326-332633263326"

// setupIssue3326Repo creates an isolated HOME with a repo dir and returns the
// repo path and the Claude projects root.
func setupIssue3326Repo(t *testing.T) (repo, projectsRoot string) {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	repo = filepath.Join(tmpHome, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	projectsRoot = filepath.Join(tmpHome, ".claude", "projects")
	if err := os.MkdirAll(projectsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	return repo, projectsRoot
}

// moveIntoWorktree reproduces what EnterWorktree leaves on disk: the
// worktree dir exists and the transcript lives under its project key only.
func moveIntoWorktree(t *testing.T, repo, projectsRoot, name, content string, makeDir bool) string {
	t.Helper()
	wt := filepath.Join(repo, ".claude", "worktrees", name)
	if makeDir {
		if err := os.MkdirAll(wt, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(wt))
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","sessionId":"` + issue3326ID + `","message":{"role":"user","content":"` + content + `"}}` + "\n"
	if err := os.WriteFile(filepath.Join(keyDir, issue3326ID+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return wt
}

func newIssue3326Instance(repo string) *Instance {
	inst := NewInstance("issue-3326", repo)
	inst.Tool = "claude"
	inst.ClaudeSessionID = issue3326ID
	return inst
}

func TestIssue3326_RestartResumesConversationMovedIntoWorktree(t *testing.T) {
	repo, projectsRoot := setupIssue3326Repo(t)
	wt := moveIntoWorktree(t, repo, projectsRoot, "feature-x", "hello from the worktree", true)

	inst := newIssue3326Instance(repo)
	cmd := inst.buildClaudeResumeCommand()

	want := "cd " + shellescape.Quote(wt) + " && exec claude --resume " + issue3326ID
	if !strings.Contains(cmd, want) {
		t.Fatalf("restart must resume the moved conversation from its worktree\nwant substring: %q\ngot: %q", want, cmd)
	}
	if strings.Contains(cmd, "--session-id") {
		t.Fatalf("restart must not start a blank --session-id conversation, got %q", cmd)
	}
	if inst.ClaudeSessionID != issue3326ID {
		t.Fatalf("conversation id must not change, got %q", inst.ClaudeSessionID)
	}
	if inst.ProjectPath != repo {
		t.Fatalf("declared path must stay %q, got %q", repo, inst.ProjectPath)
	}
	// Read-only: the transcript is where Claude left it, nothing new appears
	// under the repo's own key.
	if _, err := os.Stat(filepath.Join(projectsRoot, ConvertToClaudeDirName(wt), issue3326ID+".jsonl")); err != nil {
		t.Fatalf("moved transcript must stay in place: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectsRoot, ConvertToClaudeDirName(repo), issue3326ID+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("nothing may be copied under the repo key, stat err=%v", err)
	}
}

func TestIssue3326_TwoWorktreesWithTheIdAreNotGuessed(t *testing.T) {
	repo, projectsRoot := setupIssue3326Repo(t)
	moveIntoWorktree(t, repo, projectsRoot, "one", "first copy", true)
	moveIntoWorktree(t, repo, projectsRoot, "two", "second copy", true)

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if strings.Contains(cmd, "--resume") || strings.Contains(cmd, " cd ") {
		t.Fatalf("two different copies must not be guessed between, got %q", cmd)
	}
	if !strings.Contains(cmd, "--session-id "+issue3326ID) {
		t.Fatalf("fallback keeps today's --session-id start, got %q", cmd)
	}
	if !strings.Contains(cmd, "agent-deck: starting a new conversation") || !strings.Contains(cmd, ">&2; exec") {
		t.Fatalf("fallback over existing copies must print a notice in the pane, got %q", cmd)
	}
}

func TestIssue3326_RemovedWorktreeGivesNoticeNotSilence(t *testing.T) {
	repo, projectsRoot := setupIssue3326Repo(t)
	moveIntoWorktree(t, repo, projectsRoot, "gone", "orphaned", false)

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if strings.Contains(cmd, "--resume") {
		t.Fatalf("no directory to resume from, got %q", cmd)
	}
	if !strings.Contains(cmd, "no longer exists") {
		t.Fatalf("a transcript stranded under a removed worktree must be named in a notice, got %q", cmd)
	}
}

func TestIssue3326_UnchangedWhenTranscriptIsInRepo(t *testing.T) {
	repo, projectsRoot := setupIssue3326Repo(t)
	// A worktree copy exists too, but the repo's own copy has data: it wins
	// exactly as before.
	moveIntoWorktree(t, repo, projectsRoot, "feature-x", "worktree", true)
	keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(repo))
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","sessionId":"` + issue3326ID + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(keyDir, issue3326ID+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if !strings.Contains(cmd, "exec claude --resume "+issue3326ID) || strings.Contains(cmd, " && exec") {
		t.Fatalf("a transcript under the repo key must resume as before, got %q", cmd)
	}
}

func TestIssue3326_NeverUsedSessionStartsFreshWithoutNotice(t *testing.T) {
	repo, _ := setupIssue3326Repo(t)
	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if !strings.Contains(cmd, "exec claude --session-id "+issue3326ID) {
		t.Fatalf("a session with no transcript anywhere starts fresh, got %q", cmd)
	}
	if strings.Contains(cmd, "agent-deck:") {
		t.Fatalf("no notice when there is nothing to lose, got %q", cmd)
	}
}
