package session

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestIssue3621BoundChildStop(t *testing.T) {
	profile := "_test-3621-stop"
	parent, id := seedDoneParentChild(t, profile)
	store, err := NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	all, _, err := store.LoadWithGroups()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*Instance{}
	for _, i := range all {
		byID[i.ID] = i
	}
	child := byID[id]
	child.Tool = "antigravity"
	child.AntigravitySessionID = agyTestID
	child.AntigravityStartedAt = time.Now().Add(-time.Minute).UnixMilli()
	token := IssueLaunchTokenForTest(id)
	d := NewTransitionDaemon()
	t.Cleanup(d.notifier.Close)
	path := agyTestPath(child.antigravityDataDir(), agyTestID, "transcript_full.jsonl")
	now := time.Now()
	started := now.Add(-time.Minute)
	if err := os.Chtimes(launchTokenPath(id), started, started); err != nil {
		t.Fatal(err)
	}
	step := func(n int, kind, body string) string {
		return strings.ReplaceAll(agyTestStep(n, kind, "DONE", body, false), agyTestTime, now.Add(time.Duration(n-5)*time.Second).UTC().Format(time.RFC3339Nano))
	}
	rows := step(0, "USER_INPUT", "task") + step(1, "PLANNER_RESPONSE", "===AGENTDECK_DONE=== status=ok summary=old") + step(2, "USER_INPUT", "follow up")
	hs := &HookStatus{Event: "Stop", Status: "waiting", UpdatedAt: now, SessionID: agyTestID, LaunchToken: token}
	emit := func() { d.emitDoneSignals(profile, byID, map[string]*HookStatus{id: hs}); d.notifier.Flush() }
	agyTestWrite(t, path, rows)
	emit()
	if len(readInboxLines(t, parent)) != 0 {
		t.Fatal("credited an unanswered follow-up")
	}
	rows += step(3, "PLANNER_RESPONSE", "===AGENTDECK_DONE=== status=ok summary=new")
	agyTestWrite(t, path, rows)
	agyTestWrite(t, agyTestPath(child.antigravityDataDir(), agyOtherTestID, "transcript_full.jsonl"), rows)
	hs.SessionID = agyOtherTestID
	emit()
	if len(readInboxLines(t, parent)) != 0 {
		t.Fatal("credited another conversation")
	}
	hs.SessionID = agyTestID
	hs.LaunchToken = strings.Repeat("0", 32)
	emit()
	if len(readInboxLines(t, parent)) != 0 {
		t.Fatal("credited another launch")
	}
	hs.LaunchToken = token
	child.ProjectPath = t.TempDir()
	hs.Cwd = t.TempDir()
	if _, ok := child.antigravityStopDone(profile, hs); ok {
		t.Error("credited a different project")
	}
	hs.Cwd = child.ProjectPath
	// Exercise the reader before the first receipt can short-circuit it.
	if _, ok := child.antigravityStopDone(profile, hs); !ok {
		t.Fatal("expected a complete answer before the partial write")
	}
	appendSteps := func(data string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(data)
		if e := f.Close(); err != nil || e != nil {
			t.Fatal(err, e)
		}
	}
	next := step(4, "USER_INPUT", "one more")
	split := len(next) / 2
	appendSteps(next[:split])
	if _, ok := child.antigravityStopDone(profile, hs); ok {
		t.Fatal("credited before a torn tail")
	}
	appendSteps(next[split:] + step(5, "PLANNER_RESPONSE", "===AGENTDECK_DONE=== status=ok summary=latest"))
	emit()
	emit()
	got := readInboxLines(t, parent)
	if len(got) != 1 || got[0].DoneSummary != "latest" {
		t.Fatalf("expected one current completion, got %v", got)
	}
}
