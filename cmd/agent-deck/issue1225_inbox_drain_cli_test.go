package main

// Issue #1225 Step 2 (CLI surface) — `agent-deck inbox drain <self>` is the
// heartbeat consumption path: the conductor runs it as the first step of every
// heartbeat. It must collapse last-wins, dedup re-delivery via turn_fingerprint,
// and offer a --json shape for machine consumption.

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func cliInboxTestHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENT_DECK_HOME", "")
	t.Setenv("AGENT_DECK_PROFILE", "")
	session.ResetInboxFingerprintCacheForTest()
}

func registerInboxDrainTarget(t *testing.T, id string) {
	t.Helper()
	storage, err := session.NewStorageWithProfile("")
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	inst := session.NewInstance("inbox-target", t.TempDir())
	inst.ID = id
	instances := []*session.Instance{inst}
	if err := storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)); err != nil {
		t.Fatalf("save inbox target: %v", err)
	}
}

// Case 2 (idle parent drains on heartbeat): a committed completion is surfaced
// by `inbox drain`, and a second drain finds nothing (exactly-once).
func TestIssue1225_InboxDrainCLI_HeartbeatDeliversThenEmpty(t *testing.T) {
	cliInboxTestHome(t)
	parent := "conductor-cli-1777000200"
	registerInboxDrainTarget(t, parent)
	if err := session.CommitToInbox(parent, session.TransitionNotificationEvent{
		ChildSessionID: "child-cli-1", ChildTitle: "fix-auth", Profile: "personal",
		FromStatus: "running", ToStatus: "waiting",
		LastOutputHash: "h1", Timestamp: time.Now(),
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var buf bytes.Buffer
	if err := runInbox(&buf, []string{"drain", parent}); err != nil {
		t.Fatalf("inbox drain: %v", err)
	}
	if !strings.Contains(buf.String(), "child-cli-1") || !strings.Contains(buf.String(), "fix-auth") {
		t.Fatalf("drain output missing completion:\n%s", buf.String())
	}

	buf.Reset()
	if err := runInbox(&buf, []string{"drain", parent}); err != nil {
		t.Fatalf("second drain: %v", err)
	}
	if !strings.Contains(buf.String(), "No pending") {
		t.Fatalf("second drain should be empty, got:\n%s", buf.String())
	}
}

// --json gives the heartbeat/machine path a structured payload it can inject.
func TestIssue1225_InboxDrainCLI_JSONShape(t *testing.T) {
	cliInboxTestHome(t)
	parent := "conductor-cli-1777000210"
	registerInboxDrainTarget(t, parent)
	if err := session.CommitToInbox(parent, session.TransitionNotificationEvent{
		ChildSessionID: "child-cli-2", ChildTitle: "worker", Profile: "personal",
		FromStatus: "running", ToStatus: "waiting", LastOutputHash: "h2", Timestamp: time.Now(),
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var buf bytes.Buffer
	if err := runInbox(&buf, []string{"drain", "--json", parent}); err != nil {
		t.Fatalf("inbox drain --json: %v", err)
	}
	var payload []session.TransitionNotificationEvent
	if err := json.Unmarshal(buf.Bytes(), &payload); err != nil {
		t.Fatalf("drain --json must emit a JSON array, got %q: %v", buf.String(), err)
	}
	if len(payload) != 1 || payload[0].ChildSessionID != "child-cli-2" {
		t.Fatalf("unexpected json payload: %+v", payload)
	}
}

// Boundary: draining an empty inbox is not an error.
func TestIssue1225_InboxDrainCLI_EmptyInbox(t *testing.T) {
	cliInboxTestHome(t)
	registerInboxDrainTarget(t, "conductor-cli-empty")
	var buf bytes.Buffer
	if err := runInbox(&buf, []string{"drain", "conductor-cli-empty"}); err != nil {
		t.Fatalf("drain empty: %v", err)
	}
	if !strings.Contains(buf.String(), "No pending") {
		t.Fatalf("empty drain should report no pending, got: %s", buf.String())
	}
}

// Back-compat: the legacy `inbox <id>` (no drain subcommand) still works.
func TestIssue1225_InboxCLI_LegacyFormStillWorks(t *testing.T) {
	cliInboxTestHome(t)
	parent := "conductor-cli-legacy"
	registerInboxDrainTarget(t, parent)
	if err := session.CommitToInbox(parent, session.TransitionNotificationEvent{
		ChildSessionID: "child-legacy", ChildTitle: "w", Profile: "personal",
		FromStatus: "running", ToStatus: "waiting", Timestamp: time.Now(),
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	var buf bytes.Buffer
	if err := runInbox(&buf, []string{parent}); err != nil {
		t.Fatalf("legacy inbox: %v", err)
	}
	if !strings.Contains(buf.String(), "child-legacy") {
		t.Fatalf("legacy form should still drain, got: %s", buf.String())
	}
}

// A hookless worker confirms one turn while a newer completion is pending.
func TestInboxDrainAck(t *testing.T) {
	cliInboxTestHome(t)
	parent := "conductor-cli-1777000280"
	registerInboxDrainTarget(t, parent)
	event := session.TransitionNotificationEvent{
		ChildSessionID: "child-1", Profile: "_test", Kind: "finished", DoneStatus: "ok",
		Timestamp: time.Now(), LastOutputHash: "turn:one",
	}
	if err := session.CommitToInbox(parent, event); err != nil {
		t.Fatal(err)
	}
	first := session.TurnFingerprint(event)
	event.LastOutputHash = "turn:two"
	if err := session.CommitToInbox(parent, event); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{{"--ack="}, {"--ack", first, "--ack", first}} {
		if err := runInbox(&bytes.Buffer{}, append([]string{"drain", parent}, bad...)); err == nil {
			t.Fatal("invalid acknowledgement accepted")
		}
	}
	for _, tc := range []struct{ ack, want string }{
		{"missing", ""}, {first, first}, {first, ""}, {"", session.TurnFingerprint(event)},
	} {
		args := []string{"drain", parent, "--json", "--strict"}
		if tc.ack != "" {
			args = append(args, "--ack", tc.ack)
		}
		var buf bytes.Buffer
		if err := runInbox(&buf, args); err != nil {
			t.Fatal(err)
		}
		var got []session.TransitionNotificationEvent
		if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || got[0].TurnFingerprint != tc.want) {
			t.Fatalf("ack %q: want %q, got %s", tc.ack, tc.want, buf.String())
		}
	}
}

func TestInboxPendingPeek(t *testing.T) {
	cliInboxTestHome(t)
	parent := "conductor-cli-1777000281"
	registerInboxDrainTarget(t, parent)
	event := session.TransitionNotificationEvent{
		ChildSessionID: "child-1", Profile: "_test", Kind: "finished", DoneStatus: "ok",
		Timestamp: time.Now(), LastOutputHash: "turn:one",
	}
	if err := session.CommitToInbox(parent, event); err != nil {
		t.Fatal(err)
	}
	fp := session.TurnFingerprint(event)
	for i := 0; i < 3; i++ {
		var buf bytes.Buffer
		if err := runInbox(&buf, []string{"peek", "--pending", "--json", parent}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(buf.String(), fp) != (i < 2) {
			t.Fatalf("peek %d: unexpected pending records %s", i, buf.String())
		}
		if i == 1 {
			if err := runInbox(&bytes.Buffer{}, []string{"drain", "--ack", fp, parent}); err != nil {
				t.Fatal(err)
			}
			if err := session.CommitToInbox(parent, event); err != nil {
				t.Fatal(err)
			}
		}
	}
}
