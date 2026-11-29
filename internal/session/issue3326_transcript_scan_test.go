package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Kept apart from issue3326_worktree_resume_test.go: these tests call code
// the fix adds (the (bool, error) transcriptFileHasConversationData,
// locateMovedClaudeConversation, containedPath, logValue), which the base does
// not have, and the resume tests there must still build on the base.

// The chunked scan finds "sessionId" past a line longer than the old 1 MiB
// scanner limit, so a big pasted record is not mistaken for unreadable.
func TestIssue3326_ConversationDataScanHandlesLongLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "long.jsonl")
	body := `{"type":"summary","x":"` + strings.Repeat("a", 2<<20) + `"}` + "\n" + `{"sessionId":"` + issue3326ID + `"}` + "\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	has, err := transcriptFileHasConversationData(p)
	if err != nil || !has {
		t.Fatalf("want conversation data, got has=%v err=%v", has, err)
	}
	if has, err := transcriptFileHasConversationData(filepath.Join(t.TempDir(), "missing.jsonl")); err == nil || has {
		t.Fatalf("a missing file is an error, got has=%v err=%v", has, err)
	}
}

// The lookup itself refuses an invalid id before any path is built: a decoy
// transcript one level above a key (where "../<id>" would land) stays unseen.
func TestIssue3326_InvalidSessionIDNeverTouchesAPath(t *testing.T) {
	for _, tc := range []struct{ name, id string }{
		{"traversal", "../" + issue3326ID},
		{"newline", issue3326ID + "\nforged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, projectsRoot := setupIssue3326Repo(t)
			wt := filepath.Join(repo, ".claude", "worktrees", "feature-x")
			if err := os.MkdirAll(wt, 0o755); err != nil {
				t.Fatal(err)
			}
			keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(wt))
			if err := os.MkdirAll(keyDir, 0o755); err != nil {
				t.Fatal(err)
			}
			// Decoy the traversal id would reach: projects/<key>/../<id>.jsonl.
			decoy := filepath.Join(projectsRoot, issue3326ID+".jsonl")
			if err := os.WriteFile(decoy, []byte(`{"sessionId":"x"}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			inst := NewInstance("issue-3326-bad-id", repo)
			inst.Tool = "claude"
			inst.ClaudeSessionID = tc.id

			got := inst.locateMovedClaudeConversation(tc.id)
			if got.Dir != "" {
				t.Fatalf("an invalid id must never resolve a worktree, got %q", got.Dir)
			}
			if !strings.Contains(got.Notice, "not a valid Claude conversation id") {
				t.Fatalf("an invalid id must give the notice, got %+v", got)
			}
			cmd := inst.buildClaudeResumeCommand()
			if strings.Contains(cmd, "--resume") || strings.Contains(cmd, " && exec") {
				t.Fatalf("an invalid id must not be resumed from any folder, got %q", cmd)
			}
		})
	}
}

func TestIssue3326_ContainedPathRejectsEscapes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	for _, tc := range []struct {
		root string
		elem []string
		ok   bool
	}{
		{root, []string{"-key", issue3326ID + ".jsonl"}, true},
		{root, []string{"..", "x"}, false},
		{root, []string{"-key/../../x"}, false},
		{root, []string{""}, false},
		{"relative/root", []string{"x"}, false},
		{root, []string{"a\x00b"}, false},
	} {
		p, ok := containedPath(tc.root, tc.elem...)
		if ok != tc.ok {
			t.Fatalf("containedPath(%q, %q) = %q, %v; want ok=%v", tc.root, tc.elem, p, ok, tc.ok)
		}
	}
	if got := logValue("a\nb\rc"); strings.ContainsAny(got, "\n\r") {
		t.Fatalf("logValue must strip newlines, got %q", got)
	}
}

// Codex delta review on #3331: containment is by filepath.Rel, so the
// filesystem root works as a root, and a symlinked .claude/worktrees folder
// that points outside the session folder is not listed.
func TestIssue3326_ContainmentHandlesRootAndSymlinkedWorktrees(t *testing.T) {
	if p, ok := containedPath(string(filepath.Separator), "tmp", "x"); !ok || p != filepath.Join(string(filepath.Separator), "tmp", "x") {
		t.Fatalf("a child of / must be contained, got %q %v", p, ok)
	}
	repo, projectsRoot := setupIssue3326Repo(t)
	outside := filepath.Join(t.TempDir(), "worktrees")
	wt := filepath.Join(outside, "feature-x")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, ".claude", "worktrees")); err != nil {
		t.Fatal(err)
	}
	// A transcript for the linked worktree exists: it must still not be resumed.
	keyDir := filepath.Join(projectsRoot, ConvertToClaudeDirName(filepath.Join(repo, ".claude", "worktrees", "feature-x")))
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, issue3326ID+".jsonl"), []byte(`{"sessionId":"`+issue3326ID+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inst := NewInstance("issue-3326-linked", repo)
	inst.Tool = "claude"
	inst.ClaudeSessionID = issue3326ID
	got := inst.locateMovedClaudeConversation(issue3326ID)
	if got.Dir != "" || !strings.Contains(got.Notice, "resolves outside the session folder") {
		t.Fatalf("a worktrees folder linked outside the session must not be listed, got %+v", got)
	}
}
