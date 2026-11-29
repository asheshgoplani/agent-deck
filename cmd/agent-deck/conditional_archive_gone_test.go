package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3135: a parent archives a worker that is definitely gone (tmux
// session and recorded processes gone) through the same conditional fence.

// stubGoneProbes replaces the tmux and ownership probes for one test.
func stubGoneProbes(t *testing.T, exists bool, probeErr error, ownership session.OwnershipStatus) {
	t.Helper()
	prevProbe, prevOwnership := goneArchiveProbeSession, goneArchiveOwnership
	goneArchiveProbeSession = func(*tmux.Session) (bool, error) { return exists, probeErr }
	goneArchiveOwnership = func(*session.Instance) session.OwnershipStatus { return ownership }
	t.Cleanup(func() { goneArchiveProbeSession, goneArchiveOwnership = prevProbe, prevOwnership })
}

func goneTmux(inst *session.Instance) {
	ts := tmux.NewSession("worker", "/tmp")
	inst.SetTmuxSessionForTest(ts)
}

func TestDefinitelyGoneReason(t *testing.T) {
	now := time.Now()
	old := now.Add(-time.Hour)
	receipt := &procowner.Receipt{InstanceID: "c"}
	for _, tc := range []struct {
		name      string
		status    session.Status
		touched   time.Time
		noTmux    bool
		exists    bool
		probeErr  error
		ownership session.OwnershipStatus
		wantGone  bool
	}{
		{name: "absent, no receipt", status: session.StatusError, touched: old, wantGone: true},
		{name: "absent, receipt all dead", status: session.StatusError, touched: old, wantGone: true,
			ownership: session.OwnershipStatus{Receipt: receipt, Report: procowner.Report{Verdict: procowner.VerdictClear}}},
		{name: "stuck starting past grace", status: session.StatusStarting, touched: old, wantGone: true},
		{name: "tmux session alive", status: session.StatusError, touched: old, exists: true},
		{name: "tmux probe indeterminate", status: session.StatusError, touched: old,
			probeErr: errors.New("tmux has-session probe timed out")},
		{name: "no recorded tmux session", status: session.StatusError, touched: old, noTmux: true},
		{name: "starting in grace", status: session.StatusStarting, touched: now},
		{name: "queued in grace", status: session.StatusQueued, touched: now},
		{name: "queued past grace", status: session.StatusQueued, touched: old},
		{name: "recorded process alive", status: session.StatusError, touched: old,
			ownership: session.OwnershipStatus{Receipt: receipt, Report: procowner.Report{Verdict: procowner.VerdictOwned}}},
		{name: "recorded process unverifiable", status: session.StatusError, touched: old,
			ownership: session.OwnershipStatus{Receipt: receipt, Report: procowner.Report{Verdict: procowner.VerdictUnknown}}},
		{name: "receipt unreadable", status: session.StatusError, touched: old,
			ownership: session.OwnershipStatus{LoadErr: errors.New("corrupt receipt")}},
		{name: "pane unreadable", status: session.StatusError, touched: old,
			ownership: session.OwnershipStatus{Receipt: receipt, PaneCheckErr: errors.New("list-panes failed")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubGoneProbes(t, tc.exists, tc.probeErr, tc.ownership)
			inst := &session.Instance{ID: "c", Tool: "claude", Status: tc.status, CreatedAt: tc.touched}
			if !tc.noTmux {
				goneTmux(inst)
			}
			reason := definitelyGoneReason(inst, now)
			if gotGone := reason == ""; gotGone != tc.wantGone {
				t.Fatalf("definitelyGoneReason = %q, want gone=%v", reason, tc.wantGone)
			}
		})
	}
}

// goneClaudeWorker is a Claude worker whose pane is gone, with its exact
// transcript holding body, and the archive guard for its stored row.
func goneClaudeWorker(t *testing.T, body string) (*session.Instance, statedb.ArchiveGuard) {
	t.Helper()
	home := exactFenceHome(t)
	const id = "3135aaaa-0000-4000-8000-000000000001"
	project := mkdirExactFence(t, filepath.Join(home, "work", "a"))
	writeExactFenceTranscript(t, filepath.Join(home, ".claude"), project, id, body, time.Now())
	created := time.Now().Add(-time.Hour)
	inst := &session.Instance{ID: "worker", Tool: "claude", ParentSessionID: "p",
		ProjectPath: project, ClaudeSessionID: id, Status: session.StatusError, CreatedAt: created}
	goneTmux(inst)
	guard := statedb.ArchiveGuard{ID: inst.ID, Tool: "claude", Status: "error", TmuxSession: inst.GetTmuxSession().Name,
		ParentSessionID: "p", CreatedAt: created.Unix()}
	return inst, guard
}

func TestValidateGoneArchiveClaude(t *testing.T) {
	now := time.Now()
	t.Run("finished turn", func(t *testing.T) {
		stubGoneProbes(t, false, nil, session.OwnershipStatus{})
		inst, guard := goneClaudeWorker(t, exactFenceDone)
		outcome, err := validateGoneArchive(inst, nil, guard, "p", inst.ResponseContentVersion(nil), now)
		if err != nil || outcome != archiveOutcomeGone {
			t.Fatalf("gone finished worker: outcome %q err %v, want %q", outcome, err, archiveOutcomeGone)
		}
	})
	t.Run("died mid-turn", func(t *testing.T) {
		stubGoneProbes(t, false, nil, session.OwnershipStatus{})
		inst, guard := goneClaudeWorker(t, exactFenceDone+exactFencePending)
		outcome, err := validateGoneArchive(inst, nil, guard, "p", inst.ResponseContentVersion(nil), now)
		if err != nil || outcome != archiveOutcomeGoneUnfinished {
			t.Fatalf("mid-turn death: outcome %q err %v, want %q", outcome, err, archiveOutcomeGoneUnfinished)
		}
	})
	for _, tc := range []struct {
		name   string
		parent string
		alter  func(inst *session.Instance, guard *statedb.ArchiveGuard, version *string)
		want   string
	}{
		{name: "version mismatch", parent: "p", want: "transcript changed",
			alter: func(_ *session.Instance, _ *statedb.ArchiveGuard, v *string) { *v = "stale" }},
		{name: "parent mismatch", parent: "other", want: "matching parent"},
		{name: "empty parent", parent: "", want: "matching parent"},
		{name: "pinned", parent: "p", want: "pinned",
			alter: func(inst *session.Instance, g *statedb.ArchiveGuard, _ *string) {
				inst.Pin, g.Pin = session.PinTop, string(session.PinTop)
			}},
		{name: "recent attach", parent: "p", want: "retry after",
			alter: func(_ *session.Instance, g *statedb.ArchiveGuard, _ *string) { g.LastAccessed = time.Now().Unix() }},
		{name: "recent send", parent: "p", want: "retry after",
			alter: func(_ *session.Instance, g *statedb.ArchiveGuard, _ *string) { g.LastSentAt = time.Now().Unix() }},
		{name: "row re-parented since load", parent: "p", want: "row changed",
			alter: func(_ *session.Instance, g *statedb.ArchiveGuard, _ *string) { g.ParentSessionID = "other" }},
		{name: "row already archived", parent: "p", want: "row changed",
			alter: func(_ *session.Instance, g *statedb.ArchiveGuard, _ *string) { g.ArchivedAt = time.Now().Unix() }},
		{name: "row has another tool", parent: "p", want: "row changed",
			alter: func(_ *session.Instance, g *statedb.ArchiveGuard, _ *string) { g.Tool = "codex" }},
		{name: "row has another tmux session", parent: "p", want: "row changed",
			alter: func(_ *session.Instance, g *statedb.ArchiveGuard, _ *string) { g.TmuxSession = "agentdeck_new" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubGoneProbes(t, false, nil, session.OwnershipStatus{})
			inst, guard := goneClaudeWorker(t, exactFenceDone)
			version := inst.ResponseContentVersion(nil)
			if tc.alter != nil {
				tc.alter(inst, &guard, &version)
			}
			outcome, err := validateGoneArchive(inst, nil, guard, tc.parent, version, now)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("outcome %q err %v, want refusal containing %q", outcome, err, tc.want)
			}
		})
	}
	t.Run("transcript unreadable after the version check", func(t *testing.T) {
		stubGoneProbes(t, false, nil, session.OwnershipStatus{})
		inst, _ := goneClaudeWorker(t, exactFenceDone)
		version := inst.ResponseContentVersion(nil)
		path, err := inst.ExactClaudeTranscriptPath(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
		if _, err := os.ReadFile(path); err == nil {
			t.Skip("file still readable (running as root)")
		}
		if err := conditionalArchiveTurnComplete(inst, nil, version); err == nil {
			t.Fatal("unreadable transcript read as complete")
		} else {
			var incomplete *turnIncompleteError
			if errors.As(err, &incomplete) {
				t.Fatalf("unreadable transcript classified as an incomplete turn: %v", err)
			}
		}
	})
	t.Run("pane still alive", func(t *testing.T) {
		stubGoneProbes(t, true, nil, session.OwnershipStatus{})
		inst, guard := goneClaudeWorker(t, exactFenceDone)
		if _, err := validateGoneArchive(inst, nil, guard, "p", inst.ResponseContentVersion(nil), now); err == nil {
			t.Fatal("a worker with a live tmux session was archived as gone")
		}
	})
	t.Run("pane unreadable", func(t *testing.T) {
		stubGoneProbes(t, false, errors.New("tmux client/server protocol version mismatch"), session.OwnershipStatus{})
		inst, guard := goneClaudeWorker(t, exactFenceDone)
		if _, err := validateGoneArchive(inst, nil, guard, "p", inst.ResponseContentVersion(nil), now); err == nil {
			t.Fatal("a worker whose tmux probe failed was archived as gone")
		}
	})
}

func TestValidateGoneArchiveCodex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	path := filepath.Join(home, "sessions", "2026", "11", "29", "rollout-test-thread-gone.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	completed := "{\"type\":\"event_msg\",\"payload\":{\"type\":\"task_started\",\"turn_id\":\"t1\"}}\n" +
		"{\"type\":\"event_msg\",\"payload\":{\"type\":\"task_complete\",\"turn_id\":\"t1\",\"last_agent_message\":\"report\"}}\n"
	created := time.Now().Add(-time.Hour)
	inst := &session.Instance{ID: "c", Tool: "codex", ParentSessionID: "p",
		CodexSessionID: "thread-gone", Status: session.StatusError, CreatedAt: created}
	goneTmux(inst)
	guard := statedb.ArchiveGuard{ID: "c", Tool: "codex", Status: "error", TmuxSession: inst.GetTmuxSession().Name,
		ParentSessionID: "p", CreatedAt: created.Unix()}
	stubGoneProbes(t, false, nil, session.OwnershipStatus{})

	for _, tc := range []struct {
		name, body, want string
	}{
		{"finished turn", completed, archiveOutcomeGone},
		{"died mid-turn", completed + "{\"type\":\"event_msg\",\"payload\":{\"type\":\"task_started\",\"turn_id\":\"t2\"}}\n",
			archiveOutcomeGoneUnfinished},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			version := inst.ResponseContentVersion(nil)
			outcome, err := validateGoneArchive(inst, nil, guard, "p", version, time.Now())
			if err != nil || outcome != tc.want {
				t.Fatalf("outcome %q err %v, want %q", outcome, err, tc.want)
			}
			if _, err := validateGoneArchive(inst, nil, guard, "p", "stale", time.Now()); err == nil {
				t.Fatal("stale version accepted for a gone Codex worker")
			}
		})
	}
	// An unresolved no-wait submission cannot be confirmed either way: that
	// is an inspection failure, refused, never reported as gone_unfinished.
	t.Run("unreconciled submission marker", func(t *testing.T) {
		if err := os.WriteFile(path, []byte(completed), 0o600); err != nil {
			t.Fatal(err)
		}
		generation, err := inst.LatestCodexTurnGeneration()
		if err != nil {
			t.Fatal(err)
		}
		marker, err := session.PrepareCodexSubmissionMarker(inst.ID, inst.CodexSessionID, generation, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.ClearCodexSubmissionMarker(marker) })
		outcome, err := validateGoneArchive(inst, nil, guard, "p", inst.ResponseContentVersion(nil), time.Now())
		if err == nil {
			t.Fatalf("unreconciled submission accepted as %q", outcome)
		}
	})
}

// archiveGoneWorker is the write: under the spawn lock, refusing a spawn
// since the worker was judged, a worker that came back, and a row that
// changed after its guard was read.
func TestArchiveGoneWorker(t *testing.T) {
	storage, err := session.NewStorageWithProfile("_test_gone_archive")
	if err != nil {
		t.Fatal(err)
	}
	db := storage.GetDB()
	seed := func(t *testing.T, id string) (*session.Instance, statedb.ArchiveGuard) {
		t.Helper()
		inst := &session.Instance{ID: id, Title: id, Tool: "claude", ParentSessionID: "p",
			Status: session.StatusError, CreatedAt: time.Now().Add(-time.Hour)}
		goneTmux(inst)
		if err := db.SaveInstance(&statedb.InstanceRow{
			ID: id, Title: id, ProjectPath: "/tmp/project", GroupPath: "grp", Tool: "claude",
			Status: "error", TmuxSession: inst.GetTmuxSession().Name, ParentSessionID: "p",
			CreatedAt: inst.CreatedAt, ToolData: json.RawMessage("{}"),
		}); err != nil {
			t.Fatal(err)
		}
		guard, found, err := db.ReadArchiveGuard(id)
		if err != nil || !found {
			t.Fatalf("guard: %v %v", found, err)
		}
		return inst, guard
	}
	stubSpawn := func(t *testing.T, lockErr error, spawned bool) *int {
		t.Helper()
		prevLock, prevSince := goneArchiveSpawnLock, goneArchiveSpawnedSince
		held := new(int)
		goneArchiveSpawnLock = func(string) (func(), error) {
			if lockErr != nil {
				return nil, lockErr
			}
			*held = 1
			return func() { *held = 2 }, nil
		}
		goneArchiveSpawnedSince = func(string, uint64) bool { return spawned }
		t.Cleanup(func() { goneArchiveSpawnLock, goneArchiveSpawnedSince = prevLock, prevSince })
		return held
	}
	archivedAt := func(t *testing.T, id string) int64 {
		t.Helper()
		guard, _, err := db.ReadArchiveGuard(id)
		if err != nil {
			t.Fatal(err)
		}
		return guard.ArchivedAt
	}

	t.Run("archives under the spawn lock", func(t *testing.T) {
		stubGoneProbes(t, false, nil, session.OwnershipStatus{})
		held := stubSpawn(t, nil, false)
		probedUnderLock := false
		goneArchiveProbeSession = func(*tmux.Session) (bool, error) {
			probedUnderLock = probedUnderLock || *held == 1
			return false, nil
		}
		inst, guard := seed(t, "gone-ok")
		if err := archiveGoneWorker(storage, inst, guard, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
		if !probedUnderLock {
			t.Fatal("the gone proof was not taken again under the spawn lock")
		}
		if archivedAt(t, "gone-ok") == 0 || *held != 2 {
			t.Fatalf("archive not written under a released spawn lock (held=%d)", *held)
		}
	})
	t.Run("reload sees a row changed before the guard was read", func(t *testing.T) {
		inst, _ := seed(t, "gone-reload")
		row, err := db.LoadInstanceByID(inst.ID)
		if err != nil || row == nil {
			t.Fatalf("load: %v", err)
		}
		row.ToolData = json.RawMessage(`{"claude_session_id":"3135bbbb-0000-4000-8000-000000000009"}`)
		if err := db.SaveInstance(row); err != nil {
			t.Fatal(err)
		}
		fresh, peers, err := reloadArchiveTarget(storage, inst.ID)
		if err != nil || len(peers) == 0 {
			t.Fatal(err)
		}
		if fresh.ClaudeSessionID != "3135bbbb-0000-4000-8000-000000000009" {
			t.Fatalf("reloaded identity %q, want the stored one", fresh.ClaudeSessionID)
		}
		if err := db.SetArchived(inst.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, _, err := reloadArchiveTarget(storage, inst.ID); err == nil {
			t.Fatal("reload accepted a session archived meanwhile")
		}
		if _, _, err := reloadArchiveTarget(storage, "no-such-session"); err == nil {
			t.Fatal("reload accepted a missing session")
		}
	})
	for _, tc := range []struct {
		name    string
		lockErr error
		spawned bool
		exists  bool
		change  func(t *testing.T, id string)
	}{
		{name: "spawn lock unavailable", lockErr: errors.New("held by live process")},
		{name: "started since judged", spawned: true},
		{name: "came back under the lock", exists: true},
		{name: "row changed after the guard was read", change: func(t *testing.T, id string) {
			if err := db.WriteLastSentAt(id, time.Now().Unix()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubGoneProbes(t, tc.exists, nil, session.OwnershipStatus{})
			stubSpawn(t, tc.lockErr, tc.spawned)
			id := "gone-" + strings.ReplaceAll(tc.name, " ", "-")
			inst, guard := seed(t, id)
			if tc.change != nil {
				tc.change(t, id)
			}
			if err := archiveGoneWorker(storage, inst, guard, 0, time.Now()); err == nil {
				t.Fatal("unsafe gone archive was written")
			}
			if archivedAt(t, id) != 0 || inst.IsArchived() {
				t.Fatal("refused gone archive changed the row or the instance")
			}
		})
	}
}
