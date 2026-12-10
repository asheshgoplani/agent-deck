package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Issue #3520 (diagnosis by Tarek Rached): `session output <child>` returned
// ANOTHER session's reply (the parent's) when the child's own, bound
// transcript had no assistant text yet. GetLastResponseBestEffort fell back to
// the newest transcript in the project dir, and none of the guards stopped a
// sibling there: the #2303 gate passes (the child's file exists), the #2299
// mtime filter passes (the sibling was written after LastStartedAt) and the
// #1727 cwd check passes (same cwd).

const (
	issue3520ParentID = "pppppppp-pppp-pppp-pppp-pppppppppppp"
	issue3520ChildID  = "5b77ccda-6fb2-413f-846d-e8532440b638"
	issue3520Marker   = "PARENT-REPLY-MARKER: child launched, waiting for it"
)

// issue3520Fixture is a project dir shared by a parent and a child, with the
// parent's newer transcript holding real assistant text.
type issue3520Fixture struct {
	projectPath string
	resolved    string
	projectsDir string
}

func newIssue3520Fixture(t *testing.T) issue3520Fixture {
	t.Helper()
	tmpHome := t.TempDir()
	origHome := os.Getenv("HOME")
	origConfigDir, hadConfigDir := os.LookupEnv("CLAUDE_CONFIG_DIR")
	_ = os.Setenv("HOME", tmpHome)
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	t.Cleanup(func() {
		_ = os.Setenv("HOME", origHome)
		if hadConfigDir {
			_ = os.Setenv("CLAUDE_CONFIG_DIR", origConfigDir)
		} else {
			_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
		}
		ClearUserConfigCache()
	})
	ClearUserConfigCache()

	projectPath := filepath.Join(tmpHome, "proj")
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	resolved := projectPath
	if r, err := filepath.EvalSymlinks(projectPath); err == nil {
		resolved = r
	}
	projectsDir := filepath.Join(tmpHome, ".claude", "projects", ConvertToClaudeDirName(resolved))
	if err := os.MkdirAll(projectsDir, 0o755); err != nil {
		t.Fatalf("mkdir projects dir: %v", err)
	}
	return issue3520Fixture{projectPath: projectPath, resolved: resolved, projectsDir: projectsDir}
}

// writeParent writes the parent's transcript (same cwd, real assistant text),
// modified at mod.
func (f issue3520Fixture) writeParent(t *testing.T, mod time.Time) {
	t.Helper()
	body := fmt.Sprintf(
		`{"type":"user","sessionId":%[1]q,"cwd":%[2]q,"message":{"role":"user","content":"launch the child"}}`+"\n"+
			`{"type":"assistant","sessionId":%[1]q,"cwd":%[2]q,"timestamp":"2026-12-09T22:10:17Z","message":{"role":"assistant","content":[{"type":"text","text":%[3]q}]}}`+"\n",
		issue3520ParentID, f.resolved, issue3520Marker)
	writeTranscript(t, f.projectsDir, issue3520ParentID, body)
	mustChtime(t, filepath.Join(f.projectsDir, issue3520ParentID+".jsonl"), mod)
}

// writeChildNoText writes the child's own transcript: the kickoff and an
// assistant record with only thinking and tool_use, no text.
func (f issue3520Fixture) writeChildNoText(t *testing.T, mod time.Time) {
	t.Helper()
	body := fmt.Sprintf(
		`{"type":"user","sessionId":%[1]q,"cwd":%[2]q,"message":{"role":"user","content":"kickoff: run the long job"}}`+"\n"+
			`{"type":"assistant","sessionId":%[1]q,"cwd":%[2]q,"timestamp":"2026-12-09T22:10:05Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"plan the job"},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"make all"}}]}}`+"\n",
		issue3520ChildID, f.resolved)
	writeTranscript(t, f.projectsDir, issue3520ChildID, body)
	mustChtime(t, filepath.Join(f.projectsDir, issue3520ChildID+".jsonl"), mod)
}

func (f issue3520Fixture) instance(title, claudeID string, started time.Time) *Instance {
	inst := NewInstance(title, f.projectPath)
	inst.Tool = "claude"
	inst.ClaudeSessionID = claudeID
	inst.LastStartedAt = started
	return inst
}

func assertNoSiblingReply(t *testing.T, inst *Instance, resp *ResponseOutput, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("read returned error: %v", err)
	}
	if resp == nil {
		t.Fatal("read returned nil response")
	}
	if resp.Content != "" {
		t.Fatalf("child output leaked another session's reply: got %q, want \"\" (no reply yet)", resp.Content)
	}
	if resp.SessionID == issue3520ParentID {
		t.Fatalf("response is attributed to the parent's claude_session_id %q", resp.SessionID)
	}
	if inst.ClaudeSessionID != issue3520ChildID {
		t.Fatalf("child's ClaudeSessionID changed to %q, want its own %q", inst.ClaudeSessionID, issue3520ChildID)
	}
}

// A sibling with newer assistant text in the same project dir must never be
// returned for a session whose bound transcript exists but has no text yet.
func TestIssue3520_BoundTranscriptWithoutText_NeverReturnsSiblingReply(t *testing.T) {
	f := newIssue3520Fixture(t)
	started := time.Now().Add(-2 * time.Minute)
	f.writeChildNoText(t, time.Now().Add(-90*time.Second))
	f.writeParent(t, time.Now().Add(-10*time.Second)) // after the child's start: passes #2299

	child := f.instance("child", issue3520ChildID, started)
	resp, err := child.GetLastResponseBestEffort()
	assertNoSiblingReply(t, child, resp, err)
}

// The same with a LEGACY record (zero LastStartedAt): the #2303 gate used to
// let the scan run because the bound file exists.
func TestIssue3520_BoundTranscriptWithoutText_ZeroLastStartedAt(t *testing.T) {
	f := newIssue3520Fixture(t)
	f.writeChildNoText(t, time.Now().Add(-90*time.Second))
	f.writeParent(t, time.Now().Add(-10*time.Second))

	child := f.instance("child", issue3520ChildID, time.Time{})
	resp, err := child.GetLastResponseBestEffort()
	assertNoSiblingReply(t, child, resp, err)
}

// The parent reads its child the way `session output <child>` does: the
// collision-checked, versioned read with the whole profile as peers. It must
// get "no reply yet", not its own words back; the parent's own read is
// unaffected.
func TestIssue3520_ParentReadingChild_GetsNoReplyYet(t *testing.T) {
	f := newIssue3520Fixture(t)
	started := time.Now().Add(-2 * time.Minute)
	f.writeChildNoText(t, time.Now().Add(-90*time.Second))
	f.writeParent(t, time.Now().Add(-10*time.Second))

	parent := f.instance("parent", issue3520ParentID, started.Add(-time.Hour))
	child := f.instance("child", issue3520ChildID, started)
	peers := []*Instance{parent, child}

	version := child.ResponseContentVersion(peers)
	if version == "" {
		t.Fatal("child's bound transcript should be versioned")
	}
	resp, versioned, err := child.GetLastResponseAtVersion(peers, version)
	assertNoSiblingReply(t, child, resp, err)
	if versioned && resp.Content != "" {
		t.Fatal("a non-empty response must not carry the child's content version")
	}

	resp, err = child.GetLastResponseBestEffortChecked(peers)
	assertNoSiblingReply(t, child, resp, err)

	own, err := parent.GetLastResponseBestEffortChecked(peers)
	if err != nil || own == nil || own.Content != issue3520Marker {
		t.Fatalf("parent's own read broke: resp=%+v err=%v", own, err)
	}
}

// Where the fallback is still needed (bound id has no file yet, start time
// known), it must not pick a transcript bound to another known session.
func TestIssue3520_FallbackSkipsKnownPeerTranscript(t *testing.T) {
	f := newIssue3520Fixture(t)
	started := time.Now().Add(-2 * time.Minute)
	f.writeParent(t, time.Now().Add(-10*time.Second)) // no child file on disk

	parent := f.instance("parent", issue3520ParentID, started.Add(-time.Hour))
	child := f.instance("child", issue3520ChildID, started)

	resp, err := child.GetLastResponseBestEffortChecked([]*Instance{parent, child})
	assertNoSiblingReply(t, child, resp, err)
}

// Over-fix guard: with peers known, a missing bound file still recovers a
// rollover transcript that belongs to no known session.
func TestIssue3520_FallbackStillRecoversUnknownRollover(t *testing.T) {
	f := newIssue3520Fixture(t)
	started := time.Now().Add(-10 * time.Minute)
	f.writeParent(t, time.Now().Add(-2*time.Minute))

	rolledID := "dddddddd-dddd-dddd-dddd-dddddddddddd"
	body := fmt.Sprintf(
		`{"type":"assistant","sessionId":%q,"cwd":%q,"timestamp":"2026-12-09T22:15:00Z","message":{"role":"assistant","content":[{"type":"text","text":"CHILD ROLLOVER REPLY"}]}}`+"\n",
		rolledID, f.resolved)
	writeTranscript(t, f.projectsDir, rolledID, body)
	mustChtime(t, filepath.Join(f.projectsDir, rolledID+".jsonl"), time.Now().Add(-time.Minute))

	parent := f.instance("parent", issue3520ParentID, started.Add(-time.Hour))
	child := f.instance("child", issue3520ChildID, started)

	resp, err := child.GetLastResponseBestEffortChecked([]*Instance{parent, child})
	if err != nil || resp == nil || resp.Content != "CHILD ROLLOVER REPLY" {
		t.Fatalf("rollover recovery broke: resp=%+v err=%v", resp, err)
	}
}
