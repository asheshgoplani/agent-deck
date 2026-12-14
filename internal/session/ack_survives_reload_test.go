package session

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A storage reload rebuilds every session. A session the user already looked
// at must come back as seen: the rebuild used to derive the flag from the
// stored status alone ("waiting" -> unseen) and ignore the acknowledged
// column, so the sidebar dot went back to waiting on every reload.
func TestLoadWithGroups_RebuildKeepsSavedAcknowledgment(t *testing.T) {
	origHome := os.Getenv("HOME")
	os.Setenv("HOME", t.TempDir())
	ClearUserConfigCache()
	t.Cleanup(func() {
		os.Setenv("HOME", origHome)
		ClearUserConfigCache()
	})

	storage, err := NewStorageWithProfile("_ack_survives_reload")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { storage.Close() })

	dir := t.TempDir()
	inst := NewInstanceWithTool("seen-session", dir, "claude")
	inst.tmuxSession = tmux.NewSession(inst.Title, dir)
	inst.Status = StatusWaiting

	insts := []*Instance{inst}
	if err := storage.SaveWithGroups(insts, NewGroupTree(insts)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}
	// The user opens the session: the TUI records the visit in SQLite before
	// its next status save has turned the stored "waiting" into "idle".
	if err := storage.GetDB().SetAcknowledged(inst.ID, true); err != nil {
		t.Fatalf("SetAcknowledged: %v", err)
	}

	loaded, _, err := storage.LoadWithGroups()
	if err != nil {
		t.Fatalf("LoadWithGroups: %v", err)
	}
	var got *Instance
	for _, in := range loaded {
		if in.ID == inst.ID {
			got = in
		}
	}
	if got == nil || got.GetTmuxSession() == nil {
		t.Fatal("instance or its tmux session missing after reload")
	}
	if !got.GetTmuxSession().IsAcknowledged() {
		t.Fatal("rebuilt session is unseen although SQLite says acknowledged: the reload undid the user's visit")
	}
}

// After a reload the session has no hook status yet, so its first pass reads
// the hook file from disk. A Stop recorded BEFORE the user's visit is the turn
// the user already saw and must not clear the acknowledgment.
func TestColdHookRead_StopOlderThanVisitKeepsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-cold-older-stop")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now()

	stopAt := time.Unix(time.Now().Add(-10*time.Minute).Unix(), 0)
	writeIssue2361HookFile(t, inst.ID, "waiting", "Stop", "owner-session", inst.ProjectPath, stopAt)

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if !inst.tmuxSession.IsAcknowledged() {
		t.Fatal("cold hook read of a Stop older than the visit cleared the acknowledgment")
	}
}

// A Stop recorded AFTER the visit is a turn the user has not seen yet, for
// example one that finished while agent-deck was closed. It still clears the
// acknowledgment.
func TestColdHookRead_StopNewerThanVisitClearsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-cold-newer-stop")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)

	stopAt := time.Unix(time.Now().Add(-time.Minute).Unix(), 0)
	writeIssue2361HookFile(t, inst.ID, "waiting", "Stop", "owner-session", inst.ProjectPath, stopAt)

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if inst.tmuxSession.IsAcknowledged() {
		t.Fatal("cold hook read of a Stop newer than the visit kept the acknowledgment: an unseen turn would show as seen")
	}
}

// writeAckHookFile writes a Stop hook record with the given whole-second
// "ts" and, when receivedAt is set, the handler's sub-second received_at_ns.
func writeAckHookFile(t *testing.T, inst *Instance, ts, receivedAt time.Time) {
	t.Helper()
	record := map[string]any{
		"status":     "waiting",
		"session_id": "owner-session",
		"event":      "Stop",
		"cwd":        inst.ProjectPath,
		"ts":         ts.Unix(),
	}
	if !receivedAt.IsZero() {
		record["received_at_ns"] = receivedAt.UnixNano()
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal hook record: %v", err)
	}
	path := filepath.Join(GetHooksDir(), inst.ID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir hooks dir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write hook file: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
}

// The hook "ts" is whole seconds but the visit time is milliseconds. A Stop
// later in the same second as the visit is a turn the user has not seen: the
// handler's received time orders the two.
func TestColdHookRead_SameSecondStopAfterVisitClearsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-cold-same-second")
	second := time.Unix(time.Now().Add(-time.Minute).Unix(), 0)
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = second.Add(200 * time.Millisecond)

	writeAckHookFile(t, inst, second, second.Add(700*time.Millisecond))

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if inst.tmuxSession.IsAcknowledged() {
		t.Fatal("a Stop received after the visit, in the same second, kept the acknowledgment")
	}
}

// Without a received time, a Stop in the same second as the visit cannot be
// ordered. It counts as unseen: a seen turn shown as new beats a new turn
// shown as seen.
func TestColdHookRead_SameSecondStopWithoutReceivedTimeClearsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-cold-same-second-legacy")
	second := time.Unix(time.Now().Add(-time.Minute).Unix(), 0)
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = second.Add(200 * time.Millisecond)

	writeAckHookFile(t, inst, second, time.Time{})

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if inst.tmuxSession.IsAcknowledged() {
		t.Fatal("a same-second Stop with no received time kept the acknowledgment")
	}
}

// The Codex fast path turns a fresh "waiting" hook into waiting and clears
// the acknowledgment. A completion the user already saw (older than the
// visit) must not, or a rebuilt seen session shows waiting for the fast-path
// window.
func TestCodexWaitingFastPath_HookOlderThanVisitKeepsSeen(t *testing.T) {
	skipIfNoTmuxBinary(t)
	t.Setenv("HOME", t.TempDir())

	inst := NewInstanceWithTool("codex-ack-older", t.TempDir(), "codex")
	if err := inst.tmuxSession.Start("sleep 300"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now()

	inst.hookStatus = "waiting"
	inst.hookEvent = "Stop"
	inst.hookLastUpdate = time.Now().Add(-2 * time.Second)

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if !inst.tmuxSession.IsAcknowledged() {
		t.Fatal("Codex fast path cleared the acknowledgment for a completion older than the visit")
	}
	if got := inst.GetStatusThreadSafe(); got != StatusIdle {
		t.Fatalf("status = %q for a completion the user already saw, want %q", got, StatusIdle)
	}
}

// Marking a session unread (the TUI's u key) drops the visit time too, so the
// same Codex completion surfaces as waiting again right away.
func TestCodexWaitingFastPath_ClearedVisitShowsWaiting(t *testing.T) {
	skipIfNoTmuxBinary(t)
	t.Setenv("HOME", t.TempDir())

	inst := NewInstanceWithTool("codex-ack-cleared", t.TempDir(), "codex")
	if err := inst.tmuxSession.Start("sleep 300"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
	inst.acknowledgedAt = time.Now()
	inst.tmuxSession.ResetAcknowledged()
	inst.ClearAcknowledgedAt()

	inst.hookStatus = "waiting"
	inst.hookEvent = "Stop"
	inst.hookLastUpdate = time.Now().Add(-2 * time.Second)

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if got := inst.GetStatusThreadSafe(); got != StatusWaiting {
		t.Fatalf("status = %q after marking unread, want %q", got, StatusWaiting)
	}
}

// #2986 item 3: "mark unread" from another TUI, the CLI or web clears the
// seen mark but leaves this instance's visit time in place. The Codex fast
// path must honor the mark, not the visit time alone, so the completion
// shows waiting right away instead of after the next reload.
func TestCodexWaitingFastPath_UnreadMarkWithVisitTimeShowsWaiting(t *testing.T) {
	skipIfNoTmuxBinary(t)
	t.Setenv("HOME", t.TempDir())

	inst := NewInstanceWithTool("codex-ack-unread-mark", t.TempDir(), "codex")
	if err := inst.tmuxSession.Start("sleep 300"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now()
	// Marked unread elsewhere: the seen mark drops, the visit time stays.
	inst.tmuxSession.ApplySharedAcknowledged(false)

	inst.hookStatus = "waiting"
	inst.hookEvent = "Stop"
	inst.hookLastUpdate = time.Now().Add(-2 * time.Second)

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if got := inst.GetStatusThreadSafe(); got != StatusWaiting {
		t.Fatalf("status = %q after marking unread with the visit time kept, want %q", got, StatusWaiting)
	}
}

// A permission prompt or notification still needs an answer, even one older
// than the visit, so the rebuilt session shows it as waiting again. This
// holds on the cold read and on the first hook a rebuilt instance is fed.
func TestColdHookRead_PermissionPromptOlderThanVisitClearsAcknowledgment(t *testing.T) {
	for _, event := range []string{"PermissionRequest", "Notification"} {
		t.Run(event, func(t *testing.T) {
			inst := newIssue2361Instance(t, "test-ack-cold-perm-"+event)
			inst.tmuxSession.Acknowledge()
			inst.acknowledgedAt = time.Now()

			stopAt := time.Unix(time.Now().Add(-10*time.Minute).Unix(), 0)
			writeIssue2361HookFile(t, inst.ID, "waiting", event, "owner-session", inst.ProjectPath, stopAt)

			if err := inst.UpdateStatus(); err != nil {
				t.Fatalf("UpdateStatus: %v", err)
			}
			if inst.tmuxSession.IsAcknowledged() {
				t.Fatalf("cold read kept the acknowledgment for an open %s", event)
			}
		})
	}
}

func TestUpdateHookStatus_FirstPermissionPromptOlderThanVisitClearsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-first-hook-perm")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now()

	inst.UpdateHookStatus(&HookStatus{
		Status:    "waiting",
		Event:     "PermissionRequest",
		SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-10*time.Minute).Unix(), 0),
	})

	if inst.tmuxSession.IsAcknowledged() {
		t.Fatal("first hook kept the acknowledgment for an open PermissionRequest")
	}
}

// A restart writes a SessionStart hook ("waiting") after the user's visit.
// It is no new turn, so the cold read after a reload keeps the visit (#2950).
func TestColdHookRead_SessionStartNewerThanVisitKeepsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-cold-session-start")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)

	startAt := time.Unix(time.Now().Add(-time.Minute).Unix(), 0)
	writeIssue2361HookFile(t, inst.ID, "waiting", "SessionStart", "owner-session", inst.ProjectPath, startAt)

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if !inst.tmuxSession.IsAcknowledged() {
		t.Fatal("cold hook read of a SessionStart newer than the visit cleared the acknowledgment: a restart showed as an unseen turn")
	}
}

// Every storage reload rebuilds the instance, so the watcher's next feed is
// its "first hook". A SessionStart newer than the visit must not clear the
// acknowledgment, or each reload blinks the dot back to unread (#2950).
func TestUpdateHookStatus_FirstSessionStartNewerThanVisitKeepsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-first-hook-session-start")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)

	inst.UpdateHookStatus(&HookStatus{
		Status:    "waiting",
		Event:     "SessionStart",
		SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-time.Minute).Unix(), 0),
	})

	if !inst.tmuxSession.IsAcknowledged() {
		t.Fatal("first hook cleared the acknowledgment for a SessionStart: a restart showed as an unseen turn")
	}
}

// The same first-hook path still clears the acknowledgment for a real turn
// that finished after the visit.
func TestUpdateHookStatus_FirstStopNewerThanVisitClearsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-first-hook-newer-stop")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)

	inst.UpdateHookStatus(&HookStatus{
		Status:    "waiting",
		Event:     "Stop",
		SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-time.Minute).Unix(), 0),
	})

	if inst.tmuxSession.IsAcknowledged() {
		t.Fatal("first hook kept the acknowledgment for a Stop newer than the visit: an unseen turn would show as seen")
	}
}

// pi writes its raw event name, "session_start", on launch, /new, /resume and
// fork. It is the same restart as Claude's SessionStart and must not clear
// the acknowledgment either.
func TestUpdateHookStatus_FirstPiSessionStartNewerThanVisitKeepsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-first-hook-pi-session-start")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)

	inst.UpdateHookStatus(&HookStatus{
		Status:    "waiting",
		Event:     "session_start",
		SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-time.Minute).Unix(), 0),
	})

	if !inst.tmuxSession.IsAcknowledged() {
		t.Fatal("first hook cleared the acknowledgment for pi's session_start: a restart showed as an unseen turn")
	}
}

// Hermes has no launch hook, so a restart seeds a synthetic "waiting" record,
// agentdeck_spawn_seed, with no session id. It is a restart too and must not
// clear the acknowledgment.
func TestUpdateHookStatus_FirstHermesSpawnSeedNewerThanVisitKeepsAcknowledgment(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-first-hook-hermes-seed")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)

	inst.UpdateHookStatus(&HookStatus{
		Status:    "waiting",
		Event:     "agentdeck_spawn_seed",
		UpdatedAt: time.Unix(time.Now().Add(-time.Minute).Unix(), 0),
	})

	if !inst.tmuxSession.IsAcknowledged() {
		t.Fatal("first hook cleared the acknowledgment for the Hermes spawn seed: a restart showed as an unseen turn")
	}
}

// writeRestartHookFile writes a restart record (SessionStart) dated ts that
// replaced a "waiting" turn received at priorAt (none when zero), as the hook
// handler writes it.
func writeRestartHookFile(t *testing.T, inst *Instance, ts, priorAt time.Time) {
	t.Helper()
	record := map[string]any{
		"status":     "waiting",
		"session_id": "owner-session",
		"event":      "SessionStart",
		"cwd":        inst.ProjectPath,
		"ts":         ts.Unix(),
	}
	if !priorAt.IsZero() {
		record["prior_waiting_ns"] = priorAt.UnixNano()
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal hook record: %v", err)
	}
	path := filepath.Join(GetHooksDir(), inst.ID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir hooks dir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write hook file: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
}

// A restart after the visit is no turn, but the hook file keeps one record:
// a Stop that landed between the visit and the restart survives only as the
// restart record's prior_waiting_ns. Both readers of a rebuilt instance (the
// CLI cold read and the first hook the watcher feeds) order that turn, not
// the restart, against the visit. A seen turn keeps the visit (#2950); an
// unseen one still clears it.
func TestRestartHookOrdersReplacedTurnAgainstVisit(t *testing.T) {
	read := map[string]func(*Instance) error{
		"cold read":  func(inst *Instance) error { return inst.UpdateStatus() },
		"first hook": func(inst *Instance) error { ReloadHookStatus(inst); return nil },
	}
	for name, apply := range read {
		for _, c := range []struct {
			name      string
			turnAfter bool // the replaced turn ended after the visit
			wantAcked bool
		}{
			{"turn seen before the restart", false, true},
			{"turn unseen before the restart", true, false},
		} {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				inst := newIssue2361Instance(t, "test-ack-restart-prior")
				visit := time.Now().Add(-5 * time.Minute)
				inst.tmuxSession.Acknowledge()
				inst.acknowledgedAt = visit
				turnAt := visit.Add(-time.Minute)
				if c.turnAfter {
					turnAt = visit.Add(time.Minute)
				}
				writeRestartHookFile(t, inst, time.Now().Add(-time.Minute), turnAt)

				if err := apply(inst); err != nil {
					t.Fatalf("apply: %v", err)
				}
				if got := inst.tmuxSession.IsAcknowledged(); got != c.wantAcked {
					t.Fatalf("acknowledged = %v, want %v: the restart must be ordered by the turn it replaced", got, c.wantAcked)
				}
			})
		}
	}
}

// Hermes has no launch hook: agent-deck's spawn seed replaces the record. A
// post_llm_call turn it overwrites is kept as prior_waiting_ns, so a reload
// can still tell whether the user saw it.
func TestHermesSpawnSeedKeepsReplacedTurnTime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	inst := &Instance{ID: "hermes-seed-prior", Tool: "hermes"}
	received := time.Now().Add(-time.Minute)
	turn := fmt.Sprintf(`{"status":"waiting","event":"post_llm_call","ts":%d,"received_at_ns":%d}`, received.Unix(), received.UnixNano())
	path := filepath.Join(GetHooksDir(), inst.ID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(turn), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := inst.seedHermesHookGeneration("waiting", false); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Event string `json:"event"`
		Prior int64  `json:"prior_waiting_ns"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Event != "agentdeck_spawn_seed" || got.Prior != received.UnixNano() {
		t.Fatalf("seed = %s, want agentdeck_spawn_seed carrying prior_waiting_ns %d", b, received.UnixNano())
	}
}

// A resumed Claude pane can open a menu (a permission dialog) with no hook
// of its own. It needs an answer, so the seen mark must not turn it idle:
// neither over a turn seen before the visit nor over a restart after it.
func TestWaitingFastPath_OpenMenuWinsOverSeenMark(t *testing.T) {
	testutil.SkipShort(t, "drives real tmux panes; runs in CI without -short")
	for _, c := range []struct {
		name, event string
		visitAgo    time.Duration
	}{
		{"Stop seen at the visit", "Stop", 0},
		{"SessionStart after the visit", "SessionStart", 10 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			inst, cleanup := startHookLagInstance(t, "menu-seen", loadPaneFixture(t, "workflow-permission-menu.txt"))
			defer cleanup()
			// A rebuilt instance: no hook in memory, the visit from storage.
			inst.hookStatus, inst.hookEvent, inst.hookLastUpdate = "", "", time.Time{}
			inst.tmuxSession.Acknowledge()
			inst.acknowledgedAt = time.Now().Add(-c.visitAgo)
			writeHookWaitingEventAged(t, inst.ID, c.event, time.Second)

			status, sub := cliPass(t, inst)
			if status != StatusWaiting || sub != SubstateInteractiveMenu {
				t.Fatalf("seen session with an open menu = %q/%q, want waiting/interactive-menu", status, sub)
			}
		})
	}
}

// The Hermes gateway check must run for a session the user has seen too: a
// seen turn reads idle, and a dead gateway has to win over that.
func TestHermesFastPath_SeenTurnStillChecksGateway(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	var probes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	writeConfigTOML(t, home, fmt.Sprintf("[hermes]\ngateway_url = %q\n", srv.URL))

	inst := NewInstanceWithTool("hermes-seen-gateway", t.TempDir(), "hermes")
	if err := inst.tmuxSession.Start("sleep 300"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now()
	inst.hookStatus = "waiting"
	inst.hookEvent = "post_llm_call"
	inst.hookLastUpdate = time.Now().Add(-2 * time.Second)

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if got := inst.GetStatusThreadSafe(); got != StatusError || probes.Load() == 0 {
		t.Fatalf("seen Hermes session with a 503 gateway = %q after %d probes, want %q", got, probes.Load(), StatusError)
	}
}

// The CLI (list --json) and the TUI feed a rebuilt instance its hook record
// through UpdateHookStatus before the status pass reads it. A turn a restart
// replaced must stay unseen there too, not only on the cold read: with no
// visit time (a legacy stored "idle" row), after an older visit is synced
// back from storage, and for a Stop that follows a restart record when the
// poller missed its running edge. A later real visit still clears it.
func TestCarriedTurnStaysUnseenOnHookFeed(t *testing.T) {
	t.Run("no visit time", func(t *testing.T) {
		inst := newIssue2361Instance(t, "test-ack-feed-no-visit")
		inst.tmuxSession.Acknowledge() // implied by the stored "idle" row
		writeRestartHookFile(t, inst, time.Now().Add(-30*time.Second), time.Now().Add(-time.Minute))

		ReloadHookStatus(inst)
		if err := inst.UpdateStatus(); err != nil {
			t.Fatalf("UpdateStatus: %v", err)
		}
		if inst.tmuxSession.IsAcknowledged() {
			t.Fatal("preloaded restart record kept the seen mark over the turn it replaced, with no visit time")
		}
	})

	t.Run("older visit synced back", func(t *testing.T) {
		inst := newIssue2361Instance(t, "test-ack-feed-old-visit")
		visit := time.Now().Add(-10 * time.Minute)
		inst.tmuxSession.Acknowledge()
		inst.acknowledgedAt = visit
		writeRestartHookFile(t, inst, time.Now().Add(-30*time.Second), time.Now().Add(-time.Minute))

		ReloadHookStatus(inst)
		inst.SetAcknowledgedFromSharedAt(visit) // the TUI's shared-ack sync
		ReloadHookStatus(inst)
		if inst.tmuxSession.IsAcknowledged() {
			t.Fatal("the stored visit, older than the replaced turn, hid it again")
		}
		inst.SetAcknowledgedFromSharedAt(time.Now())
		if !inst.tmuxSession.IsAcknowledged() {
			t.Fatal("a visit after the turn did not mark it seen")
		}
		ReloadHookStatus(inst)
		if !inst.tmuxSession.IsAcknowledged() {
			t.Fatal("reading the hook again undid a visit after the turn")
		}
	})

	t.Run("observed waiting row with the stored mark", func(t *testing.T) {
		// The TUI's storage watcher re-applies its own "waiting" write in
		// place, with the row's acknowledged column still set from the old
		// visit. That must not hide the turn the restart replaced.
		inst := newIssue2361Instance(t, "test-ack-feed-observed")
		inst.tmuxSession.Acknowledge()
		inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)
		writeRestartHookFile(t, inst, time.Now().Add(-30*time.Second), time.Now().Add(-time.Minute))

		ReloadHookStatus(inst)
		inst.ApplyObservedStatus(StatusWaiting, true)
		if inst.tmuxSession.IsAcknowledged() {
			t.Fatal("the observed waiting row re-marked the replaced turn seen")
		}
		inst.acknowledgedAt = time.Now() // a real visit after the turn
		inst.ApplyObservedStatus(StatusWaiting, true)
		if !inst.tmuxSession.IsAcknowledged() {
			t.Fatal("a visit after the turn did not mark it seen")
		}
	})

	t.Run("Stop after a restart record", func(t *testing.T) {
		inst := newIssue2361Instance(t, "test-ack-feed-stop-after-start")
		visit := time.Now().Add(-10 * time.Minute)
		inst.tmuxSession.Acknowledge()
		inst.acknowledgedAt = visit

		inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "SessionStart", SessionID: "owner-session",
			UpdatedAt: time.Unix(time.Now().Add(-5*time.Minute).Unix(), 0)})
		if !inst.tmuxSession.IsAcknowledged() {
			t.Fatal("a restart after the visit cleared the seen mark (#2950)")
		}
		// The new process's turn: its running edge was never seen.
		inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
			UpdatedAt: time.Unix(time.Now().Add(-time.Minute).Unix(), 0)})
		inst.SetAcknowledgedFromSharedAt(visit)
		if inst.tmuxSession.IsAcknowledged() {
			t.Fatal("a Stop after the restart record, newer than the visit, read as seen")
		}
		inst.SetAcknowledgedFromSharedAt(time.Now())
		if !inst.tmuxSession.IsAcknowledged() {
			t.Fatal("a visit after the Stop did not mark it seen")
		}
	})
}

// Both lifecycle hooks are async: the old process's SessionEnd can land after
// the new SessionStart, so the "dead" record carries the turn the restart
// replaced. The status paths ignore that exit (the restarted process is
// alive, #3264), but not the turn: unseen, it keeps the session unread; seen
// before the visit, the session stays read.
func TestObsoleteSessionEndKeepsCarriedTurn(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for _, c := range []struct {
		name      string
		turnAfter bool
		wantAcked bool
	}{
		{"turn unseen", true, false},
		{"turn seen", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			inst := NewInstanceWithTool("late-session-end", t.TempDir(), "claude")
			inst.CreatedAt = time.Now().Add(-time.Hour)
			inst.TmuxSocketName = "late-end-" + inst.ID
			inst.tmuxSession.SocketName = inst.TmuxSocketName
			t.Cleanup(func() { _ = inst.Kill() })

			// The restart: the old pid is gone, the spawn began under the
			// lock, the resumed process runs in the pane and is recorded.
			began := time.Now().Add(-10 * time.Second)
			require.NoError(t, inst.tmuxSession.Start(`sh -c 'printf "Claude Code stub\n> "; exec sleep 3600'`))
			MarkInstanceSpawnedForTest(inst.ID, began.Add(time.Second))
			recordRestartSwap(inst, deadPID(t), began)

			visit := time.Now().Add(-5 * time.Minute)
			inst.tmuxSession.Acknowledge()
			inst.acknowledgedAt = visit
			turnAt := visit.Add(-time.Minute)
			if c.turnAfter {
				turnAt = visit.Add(time.Minute)
			}
			// The old process's SessionEnd landed over the new SessionStart
			// and carries the Stop the restart replaced.
			record := fmt.Sprintf(`{"status":"dead","session_id":"owner-session","event":"SessionEnd","ts":%d,"prior_waiting_ns":%d}`,
				began.Add(4*time.Second).Unix(), turnAt.UnixNano())
			path := filepath.Join(GetHooksDir(), inst.ID+".json")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte(record), 0o600))

			require.NoError(t, inst.UpdateStatus())
			require.NotEqual(t, StatusError, inst.GetStatusThreadSafe(), "the old process's exit read as the restarted one's")
			require.Equal(t, c.wantAcked, inst.tmuxSession.IsAcknowledged(), "the ignored exit must keep the turn it carried")
		})
	}
}
