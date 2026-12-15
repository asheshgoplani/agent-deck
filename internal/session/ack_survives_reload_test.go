package session

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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

// "ts" is whole seconds. A Stop in the same second as the restart record it
// follows is still a new event: the handler's received time orders them. With
// the running edge missed, that Stop is a turn the user has not seen.
func TestSameSecondStopAfterRestartRecordClearsSeenMark(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-same-second-restart-stop")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)
	second := time.Unix(time.Now().Add(-time.Minute).Unix(), 0)

	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "SessionStart", SessionID: "owner-session",
		UpdatedAt: second, ReceivedAt: second.Add(200 * time.Millisecond)})
	require.True(t, inst.tmuxSession.IsAcknowledged(), "a restart after the visit cleared the seen mark (#2950)")

	stop := &HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
		UpdatedAt: second, ReceivedAt: second.Add(800 * time.Millisecond)}
	inst.UpdateHookStatus(stop)
	require.False(t, inst.tmuxSession.IsAcknowledged(), "a Stop received after the restart, in its second, read as seen")

	// Fed again, the same Stop is no new event: a later visit stays.
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now()
	inst.UpdateHookStatus(stop)
	require.True(t, inst.tmuxSession.IsAcknowledged(), "re-reading the same Stop undid a later visit")
}

// The hook file keeps one record and the watcher can miss one: a turn that
// ended after the visit, then a restart over it, while memory still holds an
// older, seen Stop. The restart record carries that turn (prior_waiting_ns),
// so it is ordered against the visit when it arrives, not only when it is
// the first hook of a rebuilt instance. A carried turn the user saw keeps the
// seen mark (#2950).
func TestRestartRecordOverSeenStopOrdersCarriedTurn(t *testing.T) {
	for _, c := range []struct {
		name      string
		turnAfter bool
		wantAcked bool
	}{
		{"carried turn unseen", true, false},
		{"carried turn seen", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			inst := newIssue2361Instance(t, "test-ack-restart-over-seen-stop")
			visit := time.Now().Add(-10 * time.Minute)
			inst.tmuxSession.Acknowledge()
			inst.acknowledgedAt = visit

			inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
				UpdatedAt: time.Unix(visit.Add(-5*time.Minute).Unix(), 0)})
			require.True(t, inst.tmuxSession.IsAcknowledged(), "a Stop before the visit cleared the seen mark")

			turnAt := visit.Add(-2 * time.Minute)
			if c.turnAfter {
				turnAt = visit.Add(5 * time.Minute)
			}
			writeRestartHookFile(t, inst, time.Now().Add(-time.Minute), turnAt)
			ReloadHookStatus(inst)
			require.Equal(t, c.wantAcked, inst.tmuxSession.IsAcknowledged(), "the restart must be ordered by the turn it carries")
		})
	}
}

// A hook that clears the seen mark makes the cached idle verdict stale: the
// next status pass shows the session waiting, not after the 10 s idle
// recheck.
func TestHookClearingSeenMarkSkipsIdleThrottle(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-idle-throttle")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)
	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "SessionStart", SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-5*time.Minute).Unix(), 0)})

	// The last pass read the session idle and cached that verdict.
	inst.mu.Lock()
	inst.Status = StatusIdle
	inst.lastIdleCheck = time.Now()
	inst.lastKnownActivity = inst.tmuxSession.GetCachedWindowActivity()
	inst.mu.Unlock()

	// The new process's turn, its running edge missed.
	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-time.Second).Unix(), 0)})
	require.False(t, inst.tmuxSession.IsAcknowledged(), "a Stop after the restart, newer than the visit, read as seen")
	require.NoError(t, inst.UpdateStatus())
	require.Equal(t, StatusWaiting, inst.GetStatusThreadSafe(), "the cached idle verdict hid the unseen turn")
}

// An exit from before the newest spawn is the previous process's (#2853):
// the status pass drops it from memory, but not the turn it carries. The
// shared-ack sync with the older stored visit must not hide that turn again,
// and the next passes must not reset waiting_since. A later visit marks it
// seen.
func TestObsoleteSessionEnd_EarlierSpawnCarrySurvivesAckSync(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-earlier-spawn-carry")
	visit := time.Now().Add(-10 * time.Minute)
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = visit
	began := time.Now().Add(-2 * time.Second)
	MarkInstanceSpawnedForTest(inst.ID, began)

	record := fmt.Sprintf(`{"status":"dead","session_id":"owner-session","event":"SessionEnd","ts":%d,"prior_waiting_ns":%d}`,
		began.Add(-time.Minute).Unix(), visit.Add(time.Minute).UnixNano())
	path := filepath.Join(GetHooksDir(), inst.ID+".json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(record), 0o600))
	t.Cleanup(func() { _ = os.Remove(path) })

	require.NoError(t, inst.UpdateStatus())
	require.False(t, inst.tmuxSession.IsAcknowledged(), "the dropped exit lost the unseen turn it carried")
	since := inst.tmuxSession.GetWaitingSince()
	time.Sleep(20 * time.Millisecond)
	require.NoError(t, inst.UpdateStatus())
	require.Equal(t, since, inst.tmuxSession.GetWaitingSince(), "every pass reset waiting_since for the same carried turn")

	inst.SetAcknowledgedFromSharedAt(visit) // the TUI's shared-ack sync
	require.False(t, inst.tmuxSession.IsAcknowledged(), "the stored visit, older than the carried turn, hid it again")
	inst.SetAcknowledgedFromSharedAt(time.Now())
	require.True(t, inst.tmuxSession.IsAcknowledged(), "a visit after the carried turn did not mark it seen")
	require.NoError(t, inst.UpdateStatus())
	require.True(t, inst.tmuxSession.IsAcknowledged(), "the next pass undid a visit after the carried turn")
}

// A late exit after the restart swap stays in memory while the new process
// lives (#3264). Its carried turn clears the seen mark once: later passes
// must not reset waiting_since each time.
func TestObsoleteSessionEnd_LateExitCarryResetsOnce(t *testing.T) {
	skipIfNoTmuxBinary(t)
	t.Setenv("HOME", t.TempDir())
	inst := NewInstanceWithTool("late-session-end-once", t.TempDir(), "claude")
	inst.CreatedAt = time.Now().Add(-time.Hour)
	inst.TmuxSocketName = "late-end-once-" + inst.ID
	inst.tmuxSession.SocketName = inst.TmuxSocketName
	t.Cleanup(func() { _ = inst.Kill() })

	began := time.Now().Add(-10 * time.Second)
	require.NoError(t, inst.tmuxSession.Start(`sh -c 'printf "Claude Code stub\n> "; exec sleep 3600'`))
	MarkInstanceSpawnedForTest(inst.ID, began.Add(time.Second))
	recordRestartSwap(inst, deadPID(t), began)
	// The new process is up: no startup window moves the pane's status.
	inst.lastStartTime = time.Now().Add(-time.Minute)
	inst.tmuxSession.MarkInteractiveAt(time.Now())

	visit := time.Now().Add(-5 * time.Minute)
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = visit
	record := fmt.Sprintf(`{"status":"dead","session_id":"owner-session","event":"SessionEnd","ts":%d,"prior_waiting_ns":%d}`,
		began.Add(4*time.Second).Unix(), visit.Add(time.Minute).UnixNano())
	path := filepath.Join(GetHooksDir(), inst.ID+".json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(record), 0o600))

	require.NoError(t, inst.UpdateStatus())
	require.False(t, inst.tmuxSession.IsAcknowledged(), "the ignored exit lost the unseen turn it carried")
	since := inst.tmuxSession.GetWaitingSince()
	for range 2 {
		time.Sleep(20 * time.Millisecond)
		require.NoError(t, inst.UpdateStatus())
	}
	require.Equal(t, StatusWaiting, inst.GetStatusThreadSafe())
	require.Equal(t, since, inst.tmuxSession.GetWaitingSince(), "every pass reset waiting_since for the same carried turn")
}

// The Hermes spawn seed is written to memory directly, so the watcher's feed
// of it is no new event. The turn it carries is ordered against the visit
// there: unseen, it clears the seen mark; seen, the mark stays (#2950).
func TestHermesSpawnSeedOrdersCarriedTurnInMemory(t *testing.T) {
	for _, c := range []struct {
		name      string
		turnAfter bool
		wantAcked bool
	}{
		{"carried turn unseen", true, false},
		{"carried turn seen", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			inst := &Instance{ID: "hermes-seed-carry", Tool: "hermes", tmuxSession: tmux.NewSession("hermes-seed-carry", t.TempDir())}
			visit := time.Now().Add(-10 * time.Minute)
			inst.tmuxSession.Acknowledge()
			inst.acknowledgedAt = visit
			received := visit.Add(-time.Minute)
			if c.turnAfter {
				received = visit.Add(time.Minute)
			}
			turn := fmt.Sprintf(`{"status":"waiting","event":"post_llm_call","ts":%d,"received_at_ns":%d}`, received.Unix(), received.UnixNano())
			path := filepath.Join(GetHooksDir(), inst.ID+".json")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte(turn), 0o600))

			_, err := inst.seedHermesHookGeneration("waiting", false)
			require.NoError(t, err)
			require.Equal(t, c.wantAcked, inst.tmuxSession.IsAcknowledged(), "the seed must be ordered by the turn it carries")
		})
	}
}

// The spawn seed's "ts" is whole seconds. A Hermes turn that ends in the
// seed's second, its running edge missed, is still a new event: the seed's
// received time orders them, both in memory and as the watcher reads the
// seed back.
func TestHermesSameSecondTurnAfterSpawnSeedClearsSeenMark(t *testing.T) {
	for _, fed := range []bool{false, true} {
		t.Run(fmt.Sprintf("seed fed back by the watcher=%v", fed), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			inst := &Instance{ID: "hermes-seed-same-second", Tool: "hermes", tmuxSession: tmux.NewSession("hermes-seed-same-second", t.TempDir())}
			inst.tmuxSession.Acknowledge()
			inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)

			_, err := inst.seedHermesHookGeneration("waiting", false)
			require.NoError(t, err)
			require.True(t, inst.tmuxSession.IsAcknowledged(), "a bare seed after the visit cleared the seen mark (#2950)")
			seed := readHookStatusFile(inst.ID)
			require.NotNil(t, seed)
			if fed {
				inst.UpdateHookStatus(seed)
				require.True(t, inst.tmuxSession.IsAcknowledged(), "the seed fed back cleared the seen mark (#2950)")
			}

			inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "post_llm_call", UpdatedAt: seed.UpdatedAt, ReceivedAt: time.Now()})
			require.False(t, inst.tmuxSession.IsAcknowledged(), "a turn that ended in the seed's second read as seen")
		})
	}
}

// Another process (a CLI restart) seeds Hermes while this one holds a seen
// record from the seed's second. The seed carries a newer turn this feed
// never saw: it is unseen, whether the cached record has a received time or
// predates it. Fed again, the same seed leaves a later visit alone.
func TestHermesSameSecondSeedOverSeenRecordOrdersCarriedTurn(t *testing.T) {
	for _, cachedReceived := range []bool{true, false} {
		t.Run(fmt.Sprintf("cached record has received_at_ns=%v", cachedReceived), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			// Early in a second, so the seed below lands in it.
			if ns := time.Now().Nanosecond(); ns > 500_000_000 {
				time.Sleep(time.Second - time.Duration(ns) + 10*time.Millisecond)
			}
			second := time.Unix(time.Now().Unix(), 0)
			id := "hermes-seed-tie"
			reader := &Instance{ID: id, Tool: "hermes", tmuxSession: tmux.NewSession(id, t.TempDir())}
			cached := &HookStatus{Status: "waiting", Event: "post_llm_call", UpdatedAt: second}
			if cachedReceived {
				cached.ReceivedAt = second
			}
			reader.UpdateHookStatus(cached)
			reader.tmuxSession.Acknowledge()
			reader.acknowledgedAt = second.Add(time.Millisecond)

			// The turn after the visit, then the other process's seed over it.
			// A later millisecond: a visit covers its own (HookPredatesVisit).
			turnAt := second.Add(2 * time.Millisecond)
			turn := fmt.Sprintf(`{"status":"waiting","event":"post_llm_call","ts":%d,"received_at_ns":%d}`, second.Unix(), turnAt.UnixNano())
			path := filepath.Join(GetHooksDir(), id+".json")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte(turn), 0o600))
			writer := &Instance{ID: id, Tool: "hermes"}
			_, err := writer.seedHermesHookGeneration("waiting", false)
			require.NoError(t, err)
			seed := readHookStatusFile(id)
			require.NotNil(t, seed)
			require.True(t, seed.UpdatedAt.Equal(second), "the seed left the second it was meant to share")

			ReloadHookStatus(reader)
			require.False(t, reader.tmuxSession.IsAcknowledged(), "the seed's carried turn, newer than the visit, read as seen")

			reader.tmuxSession.Acknowledge()
			reader.acknowledgedAt = time.Now()
			ReloadHookStatus(reader)
			require.True(t, reader.tmuxSession.IsAcknowledged(), "feeding the same seed again undid a later visit")
		})
	}
}

// A live completion after the visit leaves the session unseen. The storage
// watcher can then apply an observation of the older idle row, read before
// that turn was published: its idle verdict and seen mark must not hide the
// turn. A visit after the turn still marks it seen.
func TestObservedIdleRowKeepsLiveTurnUnseen(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-observed-idle")
	inst.tmuxSession.Acknowledge()
	inst.acknowledgedAt = time.Now().Add(-10 * time.Minute)

	inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "UserPromptSubmit", SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-2*time.Second).Unix(), 0)})
	require.NoError(t, inst.UpdateStatus())
	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-time.Second).Unix(), 0)})
	require.NoError(t, inst.UpdateStatus())
	require.Equal(t, StatusWaiting, inst.GetStatusThreadSafe(), "precondition: the live turn shows waiting")
	require.False(t, inst.tmuxSession.IsAcknowledged(), "precondition: the live turn is unseen")

	inst.ApplyObservedStatus(StatusIdle, true)
	require.False(t, inst.tmuxSession.IsAcknowledged(), "the older idle row re-marked the live turn seen")
	require.NoError(t, inst.UpdateStatus())
	require.Equal(t, StatusWaiting, inst.GetStatusThreadSafe(), "the older idle row hid the live turn")

	inst.acknowledgedAt = time.Now() // a real visit after the turn
	inst.ApplyObservedStatus(StatusIdle, true)
	require.True(t, inst.tmuxSession.IsAcknowledged(), "a visit after the turn did not mark it seen")
	require.Equal(t, StatusIdle, inst.GetStatusThreadSafe())
}

// The zero-visit form: a session never visited (no seen mark, no visit time
// on the row or here) shows a live turn as unseen. An idle row read before
// that turn carries no visit, so it cannot mark the turn seen.
func TestObservedIdleRowWithoutVisitKeepsLiveTurnUnseen(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-observed-idle-novisit")

	inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "UserPromptSubmit", SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-2*time.Second).Unix(), 0)})
	require.NoError(t, inst.UpdateStatus())
	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
		UpdatedAt: time.Unix(time.Now().Add(-time.Second).Unix(), 0)})
	require.NoError(t, inst.UpdateStatus())
	require.Equal(t, StatusWaiting, inst.GetStatusThreadSafe(), "precondition: the live turn shows waiting")
	require.False(t, inst.tmuxSession.IsAcknowledged(), "precondition: the live turn is unseen")

	inst.ApplyObservedStatus(StatusIdle, false)
	require.False(t, inst.tmuxSession.IsAcknowledged(), "an idle row with no visit marked the live turn seen")
	require.NoError(t, inst.UpdateStatus())
	require.Equal(t, StatusWaiting, inst.GetStatusThreadSafe(), "an idle row with no visit hid the live turn")

	inst.acknowledgedAt = time.Now() // a real visit after the turn
	inst.ApplyObservedStatus(StatusIdle, true)
	require.True(t, inst.tmuxSession.IsAcknowledged(), "a visit after the turn did not mark it seen")
}

// waitBlockedOnInstanceLock waits until a goroutine running fn is parked on
// an RWMutex Lock: with the test holding inst.mu, the instance lock.
func waitBlockedOnInstanceLock(t *testing.T, fn string) {
	t.Helper()
	buf := make([]byte, 1<<20)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		n := runtime.Stack(buf, true)
		for _, g := range strings.Split(string(buf[:n]), "\n\n") {
			// Parked, not still spinning in lockSlow: the header names the
			// wait reason, so the lock hands off in queue order.
			header, _, _ := strings.Cut(g, "\n")
			parked := strings.Contains(header, "[sync.RWMutex.Lock") || strings.Contains(header, "[sync.Mutex.Lock") ||
				strings.Contains(header, "[semacquire")
			if parked && strings.Contains(g, "sync.(*RWMutex).Lock(") && strings.Contains(g, fn) {
				return
			}
		}
	}
	t.Fatalf("no goroutine in %s blocked on the instance lock", fn)
}

// An observation of an older waiting row and a visit land together: the row
// was read before the visit, and the observation takes the lock first. The
// visit's seen mark and its time are set under the instance lock the
// observation holds, so the observation cannot clear a mark set by a visit
// it has not seen. The test holds that lock and queues the observation, then
// the visit, behind it.
func TestObservedWaitingRowKeepsConcurrentVisit(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-observed-visit-race")
	stopAt := time.Now().Add(-time.Second)
	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
		UpdatedAt: time.Unix(stopAt.Unix(), 0), ReceivedAt: stopAt})
	inst.tmuxSession.ResetAcknowledged()

	inst.mu.Lock()
	observed, visited := make(chan struct{}), make(chan struct{})
	go func() { inst.ApplyObservedStatus(StatusWaiting, false); close(observed) }()
	waitBlockedOnInstanceLock(t, "(*Instance).ApplyObservedStatus")
	go func() { inst.AcknowledgeVisit(); close(visited) }()
	waitBlockedOnInstanceLock(t, "(*Instance).AcknowledgeVisit")
	inst.mu.Unlock()
	<-observed
	<-visited

	require.True(t, inst.tmuxSession.IsAcknowledged(), "the older waiting row cleared the seen mark of a visit that landed with it")
	require.False(t, inst.AcknowledgedAt().Before(stopAt), "the visit time was lost")
}

// A pane respawn holds the tmux session's lock across a tmux subprocess (up
// to tmuxMutationTimeout). A visit, a shared ack or an observation applied
// meanwhile waits for that lock to set the seen mark, but must not hold the
// instance lock while it waits, or every status reader of the session waits
// behind the respawn.
func TestSeenMarkWriteDoesNotBlockReadersBehindRespawn(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark func(*Instance)
	}{
		{"visit", func(i *Instance) { i.AcknowledgeVisit() }},
		{"shared ack", func(i *Instance) { i.SetAcknowledgedFromSharedAt(time.Now()) }},
		{"observed idle row", func(i *Instance) { i.ApplyObservedStatus(StatusIdle, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := newIssue2361Instance(t, "test-ack-respawn-lock")
			inst.Status = StatusWaiting
			release := holdTmuxLockWithRespawn(t, inst)

			marked, read := make(chan struct{}), make(chan struct{})
			readStarted := false
			t.Cleanup(func() {
				release()
				<-marked
				if readStarted {
					<-read
				}
			})
			go func() { tc.mark(inst); close(marked) }()
			waitParkedOnTmuxLock(t, 1)
			readStarted = true
			go func() { inst.GetStatusThreadSafe(); close(read) }()
			select {
			case <-read:
			case <-time.After(time.Second):
				t.Fatal("a status reader waited behind the pane respawn: the seen mark held the instance lock while waiting on the tmux session lock")
			}
		})
	}
}

// An observation of an older waiting row reads the seen mark's generation,
// then waits for the tmux lock (a respawn holds it). A visit lands and sets
// the mark while the observation is still deciding (the test holds the
// instance lock it needs next): the older row's mark must not undo the visit.
func TestObservedRowWaitingOnRespawnKeepsLaterVisit(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-respawn-visit")
	stopAt := time.Now().Add(-time.Second)
	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
		UpdatedAt: time.Unix(stopAt.Unix(), 0), ReceivedAt: stopAt})
	inst.tmuxSession.ResetAcknowledged()
	release := holdTmuxLockWithRespawn(t, inst)

	observed, visited := make(chan struct{}), make(chan struct{})
	locked, visitStarted := false, false
	t.Cleanup(func() {
		if locked {
			inst.mu.Unlock()
		}
		release()
		<-observed
		if visitStarted {
			<-visited
		}
	})
	go func() { inst.ApplyObservedStatus(StatusWaiting, false); close(observed) }()
	waitParkedOnTmuxLock(t, 1)
	visitStarted = true
	go func() { inst.AcknowledgeVisit(); close(visited) }()
	waitParkedOnTmuxLock(t, 2)
	inst.mu.Lock()
	locked = true
	release()
	select {
	case <-visited:
	case <-time.After(10 * time.Second):
		t.Fatal("the visit did not finish while the observation was deciding")
	}
	waitBlockedOnInstanceLock(t, "(*Instance).ApplyObservedStatus")
	locked = false
	inst.mu.Unlock()
	<-observed

	require.True(t, inst.tmuxSession.IsAcknowledged(), "the older waiting row cleared the seen mark of a later visit")
}

// A visit sets the seen mark outside the instance lock, so it can wait for
// the tmux lock behind a pane respawn. A turn that lands meanwhile is newer
// than the visit: its Stop (the running edge missed), or a turn that only
// started and stops after the visit's mark is written, must stay unseen.
func TestVisitBehindRespawnKeepsNewerTurnUnseen(t *testing.T) {
	for _, tc := range []struct {
		name     string
		meantime string // the hook fed while the visit waits
	}{
		{"stop after the visit", "Stop"},
		{"turn started after the visit", "UserPromptSubmit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := newIssue2361Instance(t, "test-ack-visit-respawn")
			seenAt := time.Now().Add(-10 * time.Second)
			inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
				UpdatedAt: time.Unix(seenAt.Unix(), 0), ReceivedAt: seenAt})
			inst.tmuxSession.ResetAcknowledged()
			release := holdTmuxLockWithRespawn(t, inst)

			visited, fed := make(chan struct{}), make(chan struct{})
			fedStarted := false
			t.Cleanup(func() {
				release()
				<-visited
				if fedStarted {
					<-fed
				}
			})
			go func() { inst.AcknowledgeVisit(); close(visited) }()
			waitParkedOnTmuxLock(t, 1)
			fedStarted = true
			hookAt := time.Now()
			status := "waiting"
			if tc.meantime == "UserPromptSubmit" {
				status = "running"
			}
			go func() {
				inst.UpdateHookStatus(&HookStatus{Status: status, Event: tc.meantime, SessionID: "owner-session",
					UpdatedAt: time.Unix(hookAt.Unix(), 0), ReceivedAt: hookAt})
				close(fed)
			}()
			waitParkedOnTmuxLock(t, 2) // the hook is fed and waits to end the startup phase
			release()
			<-visited
			<-fed

			if tc.meantime == "UserPromptSubmit" {
				stopAt := time.Now()
				inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
					UpdatedAt: time.Unix(stopAt.Unix(), 0), ReceivedAt: stopAt})
			}
			require.False(t, inst.tmuxSession.IsAcknowledged(), "the older visit marked the newer turn seen")
			require.NoError(t, inst.UpdateStatus())
			require.Equal(t, StatusWaiting, inst.GetStatusThreadSafe(), "the older visit hid the newer turn")
		})
	}
}

// An observed idle row whose seen mark is rejected (an input landed while it
// waited on the tmux lock) is older than that input: it must not publish
// idle without its mark either.
func TestObservedIdleRowRejectedMarkKeepsStatus(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-observed-rejected")
	inst.Status = StatusWaiting
	inst.tmuxSession.ResetAcknowledged()
	release := holdTmuxLockWithRespawn(t, inst)

	observed, fed := make(chan struct{}), make(chan struct{})
	fedStarted := false
	t.Cleanup(func() {
		release()
		<-observed
		if fedStarted {
			<-fed
		}
	})
	go func() { inst.ApplyObservedStatus(StatusIdle, true); close(observed) }()
	waitParkedOnTmuxLock(t, 1)
	fedStarted = true
	go func() {
		now := time.Now()
		inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "UserPromptSubmit", SessionID: "owner-session",
			UpdatedAt: time.Unix(now.Unix(), 0), ReceivedAt: now})
		close(fed)
	}()
	waitParkedOnTmuxLock(t, 2) // the hook is fed and waits to end the startup phase
	release()
	<-observed
	<-fed

	require.False(t, inst.tmuxSession.IsAcknowledged(), "precondition: the row's seen mark was rejected")
	require.NotEqual(t, StatusIdle, inst.GetStatusThreadSafe(), "the row published idle without its seen mark")
}

// A stopped or error row does not touch the seen mark, so applying it reads
// nothing from tmux and never waits behind a pane respawn (the storage
// watcher applies rows on the TUI loop).
func TestObservedStatusOnlyRowDoesNotWaitBehindRespawn(t *testing.T) {
	for _, next := range []Status{StatusStopped, StatusError} {
		t.Run(string(next), func(t *testing.T) {
			inst := newIssue2361Instance(t, "test-ack-observed-status-only")
			inst.Status = StatusWaiting
			release := holdTmuxLockWithRespawn(t, inst)

			applied := make(chan struct{})
			t.Cleanup(func() { release(); <-applied })
			go func() { inst.ApplyObservedStatus(next, false); close(applied) }()
			select {
			case <-applied:
			case <-time.After(time.Second):
				t.Fatal("a status-only row waited behind the pane respawn")
			}
			require.Equal(t, next, inst.GetStatusThreadSafe())
		})
	}
}

// A shared ack waits for the tmux lock (a respawn holds it) while a busy
// sample lands. The sample moves the revision (clearAcknowledgedLocked) in
// GetStatus, before updateStatus commits running under the instance lock.
// The ack must not decide again from the status still shown and mark the
// busy pane seen: it is dropped, and the next sweep decides once running is
// committed. The test makes the sample's revision bump directly.
func TestSharedAckDropsWhenBusySampleLands(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-shared-busy")
	inst.Status = StatusWaiting
	inst.tmuxSession.ResetAcknowledged()
	release := holdTmuxLockWithRespawn(t, inst)

	acked := make(chan struct{})
	t.Cleanup(func() { release(); <-acked })
	go func() { inst.SetAcknowledgedFromSharedAt(time.Now()); close(acked) }()
	waitParkedOnTmuxLock(t, 1)
	inst.tmuxSession.BumpAckGeneration() // the busy sample; running is not committed yet
	release()
	<-acked

	require.False(t, inst.tmuxSession.IsAcknowledged(), "the shared ack marked the busy pane seen: running and seen")
}

// state.db stores a local visit at milliseconds. A visit made exactly on a
// millisecond reads back equal to the local one: the local visit, with its
// exact precision, must decide, or a Stop just after it in that millisecond
// truncates into the visit and an idle row hides it.
func TestObservedIdleRowTiedWithLocalVisitComparesExactly(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-observed-tie")
	inst.Status = StatusWaiting
	visit := time.Unix(time.Now().Add(-time.Minute).Unix(), 0).Add(500 * time.Millisecond)
	inst.AcknowledgeVisitAt(visit)
	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
		UpdatedAt: visit.Truncate(time.Second), ReceivedAt: visit.Add(100 * time.Microsecond)})
	require.False(t, inst.tmuxSession.IsAcknowledged(), "precondition: the Stop after the visit is unseen")

	inst.ApplyObservedStatusAt(StatusIdle, true, time.UnixMilli(visit.UnixMilli()))
	require.False(t, inst.tmuxSession.IsAcknowledged(), "the idle row of the same visit marked the later Stop seen")
	require.NotEqual(t, StatusIdle, inst.GetStatusThreadSafe(), "the idle row of the same visit hid the later Stop")
}

// holdTmuxLockWithRespawn starts a pane respawn that holds the tmux
// session's lock until the returned func is called: a tmux shim on PATH
// blocks respawn-pane and runs every other command on the real tmux.
func holdTmuxLockWithRespawn(t *testing.T, inst *Instance) (release func()) {
	t.Helper()
	realTmux, err := exec.LookPath("tmux")
	require.NoError(t, err)
	dir := t.TempDir()
	started, gate := filepath.Join(dir, "started"), filepath.Join(dir, "release")
	shim := "#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = respawn-pane ]; then\n    : > '" + started +
		"'\n    while [ ! -f '" + gate + "' ]; do sleep 0.01; done\n  fi\ndone\nexec '" + realTmux + "' \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmux"), []byte(shim), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	respawned := make(chan error, 1)
	go func() { respawned <- inst.tmuxSession.RespawnPane("sleep 300") }()
	var once sync.Once
	release = func() {
		once.Do(func() {
			_ = os.WriteFile(gate, nil, 0o600)
			<-respawned
		})
	}
	t.Cleanup(release)
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil },
		5*time.Second, time.Millisecond, "respawn-pane did not start")
	return release
}

// waitParkedOnTmuxLock waits until n Instance methods are parked on a tmux
// Session's mutex.
func waitParkedOnTmuxLock(t *testing.T, n int) {
	t.Helper()
	buf := make([]byte, 1<<20)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		size, parked := runtime.Stack(buf, true), 0
		for _, g := range strings.Split(string(buf[:size]), "\n\n") {
			if strings.Contains(g, "sync.(*Mutex).Lock(") && strings.Contains(g, "tmux.(*Session).") &&
				strings.Contains(g, "session.(*Instance).") {
				parked++
			}
		}
		if parked >= n {
			return
		}
	}
	t.Fatalf("fewer than %d seen-mark writes parked on the tmux session lock", n)
}

// state.db stores a visit in milliseconds (acknowledged_at) while the hook
// handler's received time is in nanoseconds. A stored visit in the Stop's own
// millisecond covers it, before or after it within that millisecond: read
// back from storage the two cannot be ordered, and a visit just after the
// Stop must not leave it unseen. A Stop in a later millisecond is unseen. A
// local visit keeps its nanoseconds and is compared exactly: a Stop after it
// in the same millisecond is unseen.
func TestColdHookRead_VisitInStopMillisecondCoversIt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		local  bool          // the visit keeps its sub-millisecond part
		visit  time.Duration // after the start of the visit's millisecond
		stop   time.Duration // after the start of the visit's millisecond
		unseen bool
	}{
		{"stored visit, stop just before it", false, 750 * time.Microsecond, 250 * time.Microsecond, false},
		{"stored visit, stop just after it", false, 750 * time.Microsecond, 900 * time.Microsecond, false},
		{"stored visit, stop in the next millisecond", false, 750 * time.Microsecond, 1100 * time.Microsecond, true},
		{"local visit, stop just before it", true, 500 * time.Microsecond, 250 * time.Microsecond, false},
		{"local visit, stop just after it", true, 100 * time.Microsecond, 900 * time.Microsecond, true},
		// A local visit can fall exactly on a millisecond: it is still exact.
		{"local visit on a millisecond, stop just after it", true, 0, 100 * time.Microsecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := newIssue2361Instance(t, "test-ack-visit-ms")
			ms := time.Unix(time.Now().Add(-time.Minute).Unix(), 0).Add(500 * time.Millisecond)
			visit := ms.Add(tc.visit)
			if tc.local {
				inst.AcknowledgeVisitAt(visit)
			} else {
				inst.tmuxSession.Acknowledge()
				inst.acknowledgedAt = time.UnixMilli(visit.UnixMilli()) // as read from state.db
			}

			writeAckHookFile(t, inst, ms.Truncate(time.Second), ms.Add(tc.stop))
			require.NoError(t, inst.UpdateStatus())
			require.Equal(t, tc.unseen, !inst.tmuxSession.IsAcknowledged(), "unseen")
		})
	}
}
