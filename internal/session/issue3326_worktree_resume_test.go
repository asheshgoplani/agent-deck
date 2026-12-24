package session

import (
	"encoding/json"
	"os"
	"os/exec"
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

// issue3326ExecEnv is the strip in front of the Claude binary
// (claudeExecEnvPrefix) for these non-owning sessions.
const issue3326ExecEnv = "env -u TELEGRAM_STATE_DIR -u TELEGRAM_BOT_TOKEN -u CLAUDE_JOB_DIR "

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

	want := "cd " + shellescape.Quote(wt) + " && exec " + issue3326ExecEnv + "claude --resume " + issue3326ID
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
	if !strings.Contains(cmd, "exec "+issue3326ExecEnv+"claude --resume "+issue3326ID) || strings.Contains(cmd, " && exec") {
		t.Fatalf("a transcript under the repo key must resume as before, got %q", cmd)
	}
	// Review round 1 (F1): the worktree copy is not silently ignored.
	if !strings.Contains(cmd, "a Claude worktree may hold another copy") {
		t.Fatalf("resuming the repo copy while a worktree holds the id must print a notice, got %q", cmd)
	}
}

func TestIssue3326_NeverUsedSessionStartsFreshWithoutNotice(t *testing.T) {
	repo, _ := setupIssue3326Repo(t)
	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if !strings.Contains(cmd, "exec "+issue3326ExecEnv+"claude --session-id "+issue3326ID) {
		t.Fatalf("a session with no transcript anywhere starts fresh, got %q", cmd)
	}
	if strings.Contains(cmd, "agent-deck:") {
		t.Fatalf("no notice when there is nothing to lose, got %q", cmd)
	}
}

// TestIssue3326_BuiltCommandRunsClaudeInTheWorktree runs the built command
// through bash with a stand-in `claude` that records its cwd and argv, so the
// proof is what the shell does, not what the string looks like.
func TestIssue3326_BuiltCommandRunsClaudeInTheWorktree(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	repo, projectsRoot := setupIssue3326Repo(t)
	wt := moveIntoWorktree(t, repo, projectsRoot, "feature-x", "hello", true)

	binDir := t.TempDir()
	record := filepath.Join(t.TempDir(), "claude-call.txt")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$PWD\" \"$*\" > " + shellescape.Quote(record) + "\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	run := exec.Command(bash, "-c", cmd)
	run.Dir = repo
	run.Env = []string{"PATH=" + binDir + ":/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("built command failed: %v\n%s\ncommand: %s", err, out, cmd)
	}
	got, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("stand-in claude never ran: %v\ncommand: %s", err, cmd)
	}
	lines := strings.SplitN(strings.TrimSpace(string(got)), "\n", 2)
	if len(lines) != 2 {
		t.Fatalf("unexpected record %q", got)
	}
	gotDir, _ := filepath.EvalSymlinks(lines[0])
	wantDir, _ := filepath.EvalSymlinks(wt)
	if gotDir != wantDir {
		t.Fatalf("claude must run in the worktree %q, ran in %q", wantDir, gotDir)
	}
	if !strings.HasPrefix(lines[1], "--resume "+issue3326ID) {
		t.Fatalf("claude must get --resume %s, got args %q", issue3326ID, lines[1])
	}
}

// Codex review round 1: a copy the lookup cannot inspect safely (here a
// symlinked transcript) must not read as "no conversation": the fallback
// names it in a notice and never resumes through the symlink.
func TestIssue3326_UnreadableWorktreeCopyGivesNotice(t *testing.T) {
	repo, projectsRoot := setupIssue3326Repo(t)
	wt := filepath.Join(repo, ".claude", "worktrees", "linked")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(wt))
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere.jsonl")
	if err := os.WriteFile(target, []byte(`{"type":"user","sessionId":"`+issue3326ID+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(keyDir, issue3326ID+".jsonl")); err != nil {
		t.Fatal(err)
	}

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if strings.Contains(cmd, "--resume") {
		t.Fatalf("a symlinked transcript must not be resumed, got %q", cmd)
	}
	if !strings.Contains(cmd, "could not be read safely") {
		t.Fatalf("an uninspectable copy must be named in a notice, got %q", cmd)
	}
}

// Codex review round 2: failing to list the worktrees folder (or the Claude
// projects folder) is not "no worktrees": the fallback must say it could not
// check, never start blank silently.
func TestIssue3326_UnlistableWorktreesFolderGivesNotice(t *testing.T) {
	repo, _ := setupIssue3326Repo(t)
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A regular file where the worktrees folder belongs: ReadDir fails.
	if err := os.WriteFile(filepath.Join(repo, ".claude", "worktrees"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if strings.Contains(cmd, "--resume") {
		t.Fatalf("nothing to resume, got %q", cmd)
	}
	if !strings.Contains(cmd, "could not check the Claude worktree folders") {
		t.Fatalf("an unlistable worktrees folder must be named in a notice, got %q", cmd)
	}
}

func TestIssue3326_UnlistableProjectsFolderGivesNotice(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	repo := filepath.Join(tmpHome, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpHome, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A regular file where the projects folder belongs: listing it fails.
	if err := os.WriteFile(filepath.Join(tmpHome, ".claude", "projects"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if !strings.Contains(cmd, "could not check the Claude worktree folders") {
		t.Fatalf("an unlistable projects folder must be named in a notice, got %q", cmd)
	}
}

// Codex review round 3: under the key of a removed worktree, a symlinked
// transcript is not skipped silently. A link to a regular file inside the
// projects folder counts as a stranded copy; any other link (dangling, or
// pointing outside the projects folder) is named as unreadable. Both give a
// notice, never a silent blank start.
func TestIssue3326_SymlinkedOrphanCopyGivesNotice(t *testing.T) {
	cases := []struct {
		name   string
		target func(t *testing.T, projectsRoot string) string
		want   string
	}{
		{
			name: "link to a regular file inside projects",
			target: func(t *testing.T, projectsRoot string) string {
				dir := filepath.Join(projectsRoot, "-archive")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				p := filepath.Join(dir, "kept.jsonl")
				if err := os.WriteFile(p, []byte(`{"type":"user","sessionId":"`+issue3326ID+`"}`+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return p
			},
			want: "no longer exists",
		},
		{
			name: "dangling link",
			target: func(t *testing.T, projectsRoot string) string {
				return filepath.Join(projectsRoot, "-nowhere", "missing.jsonl")
			},
			want: "could not be read safely",
		},
		{
			name: "link outside the projects folder",
			target: func(t *testing.T, projectsRoot string) string {
				p := filepath.Join(t.TempDir(), "outside.jsonl")
				if err := os.WriteFile(p, []byte(`{"type":"user","sessionId":"`+issue3326ID+`"}`+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return p
			},
			want: "could not be read safely",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, projectsRoot := setupIssue3326Repo(t)
			gone := filepath.Join(repo, ".claude", "worktrees", "gone")
			keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(gone))
			if err := os.MkdirAll(keyDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.target(t, projectsRoot), filepath.Join(keyDir, issue3326ID+".jsonl")); err != nil {
				t.Fatal(err)
			}
			cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
			if strings.Contains(cmd, "--resume") {
				t.Fatalf("a stranded copy must not be resumed, got %q", cmd)
			}
			if !strings.Contains(cmd, tc.want) {
				t.Fatalf("want a notice containing %q, got %q", tc.want, cmd)
			}
		})
	}
}

// Review round 4 (Claude R4-1, Codex): a stranded copy that is a regular
// file but cannot be opened must not read as "no conversation": the start
// prints the unreadable notice, never a silent blank --session-id.
func TestIssue3326_UnopenableOrphanCopyGivesNotice(t *testing.T) {
	repo, projectsRoot := setupIssue3326Repo(t)
	moveIntoWorktree(t, repo, projectsRoot, "gone", "kept", false)
	path := filepath.Join(projectsRoot, ConvertToClaudeDirName(filepath.Join(repo, ".claude", "worktrees", "gone")), issue3326ID+".jsonl")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	if f, err := os.Open(path); err == nil {
		_ = f.Close()
		t.Skipf("running as uid %d: a mode-000 file is still readable here", os.Getuid())
	}

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if strings.Contains(cmd, "--resume") {
		t.Fatalf("an unopenable copy must not be resumed, got %q", cmd)
	}
	if !strings.Contains(cmd, "could not be read safely") {
		t.Fatalf("an unopenable stranded copy must be named in a notice, got %q", cmd)
	}
}

// CodeQL review on #3331: an id that is not a strict Claude conversation id
// never reaches a path. A traversal id or one with a newline is not resumed
// from any folder, and the fresh start says why instead of starting silently.
func TestIssue3326_InvalidSessionIDGivesNoticeNotLookup(t *testing.T) {
	for _, tc := range []struct{ name, id string }{
		{"traversal", "../" + issue3326ID},
		{"newline", issue3326ID + "\nforged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, projectsRoot := setupIssue3326Repo(t)
			moveIntoWorktree(t, repo, projectsRoot, "feature-x", "hello", true)
			// Decoy where "<key>/../<uuid>.jsonl" would land: never used.
			if err := os.WriteFile(filepath.Join(projectsRoot, issue3326ID+".jsonl"), []byte(`{"sessionId":"`+issue3326ID+`"}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			inst := NewInstance("issue-3326-bad-id", repo)
			inst.Tool = "claude"
			inst.ClaudeSessionID = tc.id

			cmd := inst.buildClaudeResumeCommand()
			if strings.Contains(cmd, "--resume") || strings.Contains(cmd, " && exec") {
				t.Fatalf("an invalid id must not be resumed from any folder, got %q", cmd)
			}
			if !strings.Contains(cmd, "not a valid Claude conversation id") {
				t.Fatalf("an invalid id must give the notice, got %q", cmd)
			}
		})
	}
}

// A transcript whose first record is longer than the old 1 MiB scanner limit
// is still recognised as a conversation, and resumed from its worktree.
func TestIssue3326_LongFirstLineStillResumesFromWorktree(t *testing.T) {
	repo, projectsRoot := setupIssue3326Repo(t)
	wt := filepath.Join(repo, ".claude", "worktrees", "big")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(wt))
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"summary","x":"` + strings.Repeat("a", 2<<20) + `"}` + "\n" + `{"sessionId":"` + issue3326ID + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(keyDir, issue3326ID+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if !strings.Contains(cmd, "cd "+shellescape.Quote(wt)+" && exec "+issue3326ExecEnv+"claude --resume "+issue3326ID) {
		t.Fatalf("a long first record must not hide the conversation, got %q", cmd)
	}
}

// A .claude/worktrees folder that is a symlink pointing outside the session
// folder is not listed: nothing is resumed through it, and the start says so.
func TestIssue3326_WorktreesFolderLinkedOutsideIsNotListed(t *testing.T) {
	repo, projectsRoot := setupIssue3326Repo(t)
	outside := filepath.Join(t.TempDir(), "worktrees")
	if err := os.MkdirAll(filepath.Join(outside, "feature-x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, ".claude", "worktrees")); err != nil {
		t.Fatal(err)
	}
	keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(filepath.Join(repo, ".claude", "worktrees", "feature-x")))
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, issue3326ID+".jsonl"), []byte(`{"sessionId":"`+issue3326ID+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if strings.Contains(cmd, "--resume") {
		t.Fatalf("a worktrees folder linked outside the session must not be resumed through, got %q", cmd)
	}
	if !strings.Contains(cmd, "resolves outside the session folder") {
		t.Fatalf("the start must say why it did not look, got %q", cmd)
	}
}

// CodeQL review on #3331 (go/log-injection): a worktree folder whose name
// carries a newline reaches the lookup's log records; every decoded value
// must be on one line, and the start still prints its notice.
func TestIssue3326_NewlineInWorktreeNameDoesNotForgeLogLines(t *testing.T) {
	repo, projectsRoot := setupIssue3326Repo(t)
	wt := filepath.Join(repo, ".claude", "worktrees", "feat\nforged")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(wt))
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A symlinked copy makes the lookup log the worktree path.
	target := filepath.Join(t.TempDir(), "x.jsonl")
	if err := os.WriteFile(target, []byte(`{"sessionId":"`+issue3326ID+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(keyDir, issue3326ID+".jsonl")); err != nil {
		t.Fatal(err)
	}
	buf := captureSessionLogJSON(t)

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if !strings.Contains(cmd, "could not be read safely") {
		t.Fatalf("the start must name the unreadable copy, got %q", cmd)
	}
	logged, named := false, false
	for _, line := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		if !strings.Contains(line, "worktree") {
			continue
		}
		logged = true
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not one JSON record: %v\n%s", err, line)
		}
		for k, v := range rec {
			if sv, ok := v.(string); ok && strings.ContainsAny(sv, "\n\r") {
				t.Fatalf("log attribute %q carries a raw newline: %q", k, sv)
			}
		}
		// The value is kept, only its newline is gone: the worktree is
		// still identifiable in the record.
		if wtAttr, _ := rec["worktree"].(string); wtAttr != "" {
			// SanitizeValue spells a newline as the two characters `\n`.
			if want := strings.ReplaceAll(wt, "\n", `\n`); wtAttr != want {
				t.Fatalf("worktree attribute = %q, want the path with its newline escaped %q", wtAttr, want)
			}
			named = true
		}
	}
	if !named {
		t.Fatalf("expected a lookup record with a worktree attribute, got:\n%s", buf.String())
	}
	if !logged {
		t.Fatalf("expected a lookup log record naming the worktree, got:\n%s", buf.String())
	}
}

// A worktree folder with no transcript anywhere changes nothing: the start
// is the plain fresh --session-id, with no notice.
func TestIssue3326_EmptyWorktreeStartsFreshWithoutNotice(t *testing.T) {
	repo, _ := setupIssue3326Repo(t)
	if err := os.MkdirAll(filepath.Join(repo, ".claude", "worktrees", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if !strings.Contains(cmd, "exec "+issue3326ExecEnv+"claude --session-id "+issue3326ID) || strings.Contains(cmd, "agent-deck:") {
		t.Fatalf("an empty worktree must not change the fresh start, got %q", cmd)
	}
}

// A directory whose name contains ".." (release..backup) is a real folder.
// containedPath already rejects a ".." path segment. A substring check on the
// cleaned path must not turn that folder into "not a clean absolute path"
// and start a blank conversation over the moved one.
func TestIssue3326_DottedDirNameStillResumesMovedConversation(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	repo := filepath.Join(tmpHome, "release..backup")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	projectsRoot := filepath.Join(tmpHome, ".claude", "projects")
	if err := os.MkdirAll(projectsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	wt := moveIntoWorktree(t, repo, projectsRoot, "feature-x", "hello from the dotted folder", true)

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	want := "cd " + shellescape.Quote(wt) + " && exec " + issue3326ExecEnv + "claude --resume " + issue3326ID
	if !strings.Contains(cmd, want) {
		t.Fatalf("a session folder named release..backup must still resume the moved conversation\nwant substring: %q\ngot: %q", want, cmd)
	}
	if strings.Contains(cmd, "--session-id") || strings.Contains(cmd, "not a clean absolute path") {
		t.Fatalf("the dotted folder name must not start a blank conversation, got %q", cmd)
	}
}

// The same folder name must not invent a worktree warning when the transcript
// is still under the session folder's own project key.
func TestIssue3326_DottedDirNameDoesNotInventWorktreeNotice(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	repo := filepath.Join(tmpHome, "release..backup")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	projectsRoot := filepath.Join(tmpHome, ".claude", "projects")
	keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(repo))
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","sessionId":"` + issue3326ID + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(keyDir, issue3326ID+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if !strings.Contains(cmd, "exec "+issue3326ExecEnv+"claude --resume "+issue3326ID) || strings.Contains(cmd, " && exec") {
		t.Fatalf("a transcript under the session folder must resume as before, got %q", cmd)
	}
	if strings.Contains(cmd, "not a clean absolute path") || strings.Contains(cmd, "another copy") {
		t.Fatalf("a dotted folder name must not claim a worktree holds another copy, got %q", cmd)
	}
}

// A Claude config dir whose path contains ".." still holds a real stranded
// transcript. That copy is "the worktree folder is gone", not "unreadable".
func TestIssue3326_DottedConfigDirNamesRemovedWorktree(t *testing.T) {
	parent := t.TempDir()
	home := filepath.Join(parent, "release..backup")
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	repo := filepath.Join(parent, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	projectsRoot := filepath.Join(home, ".claude", "projects")
	if err := os.MkdirAll(projectsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	moveIntoWorktree(t, repo, projectsRoot, "gone", "orphaned", false)

	cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
	if strings.Contains(cmd, "--resume") {
		t.Fatalf("no directory to resume from, got %q", cmd)
	}
	if !strings.Contains(cmd, "no longer exists") {
		t.Fatalf("a stranded transcript under a dotted config dir must be named as removed, got %q", cmd)
	}
	if strings.Contains(cmd, "could not be read safely") || strings.Contains(cmd, "not a clean absolute path") {
		t.Fatalf("the dotted config dir must not make a regular transcript unreadable, got %q", cmd)
	}
}

func TestIssue3326_LinkedClaudeWithoutWorktrees(t *testing.T) {
	for _, kind := range []string{"shared", "dangling"} {
		t.Run(kind, func(t *testing.T) {
			repo, projects := setupIssue3326Repo(t)
			target := t.TempDir()
			if kind == "dangling" {
				target = filepath.Join(target, "missing")
			}
			if err := os.Symlink(target, filepath.Join(repo, ".claude")); err != nil {
				t.Fatal(err)
			}
			if cmd := newIssue3326Instance(repo).buildClaudeResumeCommand(); strings.Contains(cmd, "agent-deck:") {
				t.Errorf("fresh start printed a notice: %q", cmd)
			}

			key := filepath.Join(projects, ConvertToClaudeDirName(repo))
			if err := os.MkdirAll(key, 0o700); err != nil {
				t.Fatal(err)
			}
			body := `{"type":"user","sessionId":"` + issue3326ID + `"}` + "\n"
			if err := os.WriteFile(filepath.Join(key, issue3326ID+".jsonl"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := newIssue3326Instance(repo).buildClaudeResumeCommand()
			if !strings.Contains(cmd, "--resume "+issue3326ID) || strings.Contains(cmd, "agent-deck:") {
				t.Errorf("want quiet resume, got %q", cmd)
			}

			moveIntoWorktree(t, repo, projects, "gone", "orphaned", false)
			got := newIssue3326Instance(repo).locateMovedClaudeConversation(issue3326ID)
			if got.Dir != "" || !strings.Contains(got.Notice, "no longer exists") {
				t.Errorf("missing orphan notice, got %+v", got)
			}
		})
	}
}

func TestIssue3326_OutsideParentWithWorktrees(t *testing.T) {
	repo, _ := setupIssue3326Repo(t)
	shared := t.TempDir()
	if err := os.Mkdir(filepath.Join(shared, "worktrees"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(repo, ".claude")); err != nil {
		t.Fatal(err)
	}
	got := newIssue3326Instance(repo).locateMovedClaudeConversation(issue3326ID)
	if got.Dir != "" || !strings.Contains(got.Notice, "resolves outside") {
		t.Fatalf("expected a refusal for existing worktrees, got %+v", got)
	}
}

func TestIssue3326_WorktreeParentInsideSession(t *testing.T) {
	repo, projects := setupIssue3326Repo(t)
	local := filepath.Join(repo, "local")
	if err := os.Mkdir(local, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(local, filepath.Join(repo, ".claude")); err != nil {
		t.Fatal(err)
	}
	wt := moveIntoWorktree(t, repo, projects, "topic", "hello", true)
	got := newIssue3326Instance(repo).locateMovedClaudeConversation(issue3326ID)
	if got.Dir != wt || got.Notice != "" {
		t.Fatalf("expected local worktree %q, got %+v", wt, got)
	}
}
