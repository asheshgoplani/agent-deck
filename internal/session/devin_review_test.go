package session

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Regressions for the review of the devin built-in (#3346).

// A conversation created shortly before this launch is not this run's: the
// user has not typed yet, so devin has not written the new row.
func TestFindLatestDevinSession_ExcludesPreLaunchConversation(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now()
	writeDevinFixtureSession(t, dbPath, "minute-before-launch", ws, launch.Add(-time.Minute), launch, "")
	if got := FindLatestDevinSession(ws, launch); got != "" {
		t.Fatalf("bound %q, a conversation created a minute before the launch", got)
	}
	// created_at has whole-second precision: a row from the launch second
	// itself (floored below the millisecond stamp) still counts.
	writeDevinFixtureSession(t, dbPath, "launch-second", ws, launch.Truncate(time.Second), launch, "")
	if got := FindLatestDevinSession(ws, launch); got != "launch-second" {
		t.Fatalf("FindLatestDevinSession = %q, want launch-second", got)
	}
}

// A failed peer-ownership read must not let discovery bind without its
// exclusions; only a missing state database is known to have no peers.
func TestDiscoverDevinSession_PeerReadFailureSkipsAttempt(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	writeDevinFixtureSession(t, dbPath, "maybe-a-peers", ws, time.Now(), time.Now(), "")
	inst := &Instance{ID: "devin-peer-read", Tool: "devin", ProjectPath: ws, LastStartedAt: time.Now().Add(-time.Minute)}

	// No state database at all: discovery runs (nothing to exclude).
	prev := statedb.GetGlobal()
	statedb.SetGlobal(nil)
	t.Cleanup(func() { statedb.SetGlobal(prev) })
	if got := inst.discoverDevinSession(inst.devinDiscoveryBound()); got != "maybe-a-peers" {
		t.Fatalf("with no state database discover = %q, want maybe-a-peers", got)
	}

	// A state database whose read fails: ownership unknown, no bind.
	storage, err := NewStorageWithProfile("_devin_peer_read")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	db := storage.GetDB()
	statedb.SetGlobal(db)
	if err := db.Close(); err != nil {
		t.Fatalf("close state db: %v", err)
	}
	if got := inst.discoverDevinSession(inst.devinDiscoveryBound()); got != "" {
		t.Fatalf("discover = %q after a failed peer read, want no session this attempt", got)
	}
}

// A fresh restart stops the post-spawn detector before clearing, and any
// discovery begun before the clear (detector or status-pass lookup) cannot
// bind the previous conversation afterwards.
func TestDevinFreshRestart_StaleDiscoveryCannotRebind(t *testing.T) {
	withFastDevinDetection(t)
	withDevinFixtureDB(t)
	inst := &Instance{ID: "devin-fresh", Tool: "devin", ProjectPath: devinDetectWorkspace(t), DevinStartedAt: time.Now().UnixMilli()}
	t.Cleanup(inst.stopDevinDetection)

	inst.startDevinDetection()
	inst.devinMu.Lock()
	detector := inst.devinDetect
	inst.devinMu.Unlock()
	lookupEpoch := inst.devinCurrentEpoch() // a status-pass lookup in flight

	inst.clearSessionBindingForFreshStart()

	select {
	case <-detector.done:
	default:
		t.Fatal("the fresh-restart clear left the post-spawn detector running")
	}
	if inst.recordDevinSession("previous-conversation", detector, detector.epoch) {
		t.Fatal("the old detector bound the previous conversation after the clear")
	}
	if inst.recordDevinSession("previous-conversation", nil, lookupEpoch) {
		t.Fatal("a lookup begun before the clear bound the previous conversation")
	}
	if inst.devinSessionRecorded() {
		t.Fatalf("binding after fresh restart = %q, want none", inst.DevinSessionID)
	}
}

// Start and StartWithMessage resume the conversation a stopped instance
// owns instead of opening a new one that detection would never capture.
func TestDevinStartCommand_ResumesRecordedBinding(t *testing.T) {
	bound := &Instance{ID: "devin-bound", Tool: "devin", Command: "devin", DevinSessionID: "conversation-a"}
	cmd := bound.devinStartCommand()
	if !strings.HasSuffix(cmd, "devin --resume conversation-a") {
		t.Fatalf("start command = %q, want it to resume conversation-a", cmd)
	}
	if bound.DevinStartedAt != 0 {
		t.Error("resuming must not stamp a fresh spawn")
	}

	fresh := &Instance{ID: "devin-fresh-start", Tool: "devin", Command: "devin"}
	epoch := fresh.devinCurrentEpoch()
	cmd = fresh.devinStartCommand()
	if strings.Contains(cmd, "--resume") {
		t.Fatalf("start command = %q, want a fresh launch with no binding", cmd)
	}
	if fresh.DevinStartedAt == 0 || fresh.devinCurrentEpoch() == epoch {
		t.Error("a fresh launch must stamp DevinStartedAt and a new epoch")
	}
}

// A record from before devin was built in ([tools.devin] with resume_flag)
// carries a generic session id and no Devin binding: restart, start and the
// preview keep using it.
func TestDevinLegacyGenericSessionID(t *testing.T) {
	withDevinFixtureDB(t)
	inst := &Instance{ID: "devin-legacy", Tool: "devin", Command: "devin", ProjectPath: devinDetectWorkspace(t), GenericSessionID: "legacy-conversation"}
	if got := inst.devinResumeTarget(); got != "legacy-conversation" {
		t.Errorf("devinResumeTarget = %q, want legacy-conversation", got)
	}
	if cmd := inst.devinStartCommand(); !strings.HasSuffix(cmd, "--resume legacy-conversation") {
		t.Errorf("start command = %q, want it to resume legacy-conversation", cmd)
	}
	if got := inst.DisplaySessionID(); got != "legacy-conversation" {
		t.Errorf("DisplaySessionID = %q, want legacy-conversation", got)
	}
	if !inst.CanRestartFresh() {
		t.Error("CanRestartFresh = false with a recorded conversation to discard")
	}
	inst.DevinSessionID = "devin-binding"
	if got := inst.DisplaySessionID(); got != "devin-binding" {
		t.Errorf("DisplaySessionID = %q, want the Devin binding first", got)
	}
}

// A live Devin session is restartable: the restart arm resumes or starts
// fresh. It used to fall through to CanRestartGeneric, which has no
// definition for the built-in name.
func TestCanRestart_Devin(t *testing.T) {
	inst := &Instance{ID: "devin-live", Tool: "devin", Status: StatusIdle, DevinSessionID: "conversation-a"}
	if !inst.CanRestart() {
		t.Fatal("CanRestart = false for a devin session")
	}
	if !inst.CanRestartFresh() {
		t.Fatal("CanRestartFresh = false for a devin session with a binding")
	}
	if (&Instance{Tool: "devin"}).CanRestartFresh() {
		t.Fatal("CanRestartFresh = true with nothing to discard")
	}
}

// Saving while the post-spawn detector binds must read the pair under
// devinMu (run with -race).
func TestDevinBindingSaveConcurrentWithDetection(t *testing.T) {
	inst := NewInstanceWithTool("devin-race", t.TempDir(), "devin")
	inst.GroupPath = DefaultGroupPath
	inst.tmuxSession = nil // the bind must not reach tmux in a unit test
	epoch := inst.devinCurrentEpoch()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		inst.recordDevinSession("raced-conversation", nil, epoch)
	}()
	for k := 0; k < 50; k++ {
		if _, err := instanceToRow(inst); err != nil {
			t.Fatalf("instanceToRow: %v", err)
		}
	}
	wg.Wait()
	row, err := instanceToRow(inst)
	if err != nil {
		t.Fatalf("instanceToRow: %v", err)
	}
	if got := ReadDevinSessionIDFromToolData(row.ToolData); got != "raced-conversation" {
		t.Fatalf("saved devin_session_id = %q, want raced-conversation", got)
	}
}

// An existing [tools.devin] entry from before devin was built in keeps its
// command and wrapper.
func TestDevinLegacyToolsEntryKeepsCommandAndWrapper(t *testing.T) {
	oldCache := userConfigCache
	t.Cleanup(func() { userConfigCache = oldCache })
	userConfigCache = &UserConfig{Tools: map[string]ToolDef{
		"devin": {Command: "/opt/devin/bin/devin --respect-workspace-trust false", Wrapper: "nice {command}"},
	}}

	if got := GetToolCommand("devin"); got != "/opt/devin/bin/devin --respect-workspace-trust false" {
		t.Errorf("GetToolCommand(devin) = %q, want the [tools.devin] command", got)
	}
	inst := &Instance{Tool: "devin", Command: "devin"}
	if cmd := inst.buildDevinCommand("devin"); !strings.HasSuffix(cmd, "/opt/devin/bin/devin --respect-workspace-trust false") {
		t.Errorf("buildDevinCommand = %q, want the [tools.devin] command", cmd)
	}
	wrapped, err := inst.applyWrapper("devin")
	if err != nil || !strings.HasPrefix(wrapped, "nice ") {
		t.Errorf("applyWrapper = %q, %v, want the [tools.devin] wrapper", wrapped, err)
	}
	applied, ignored := builtinOverrideFields("devin", userConfigCache.Tools["devin"])
	if !applied || ignored {
		t.Errorf("builtinOverrideFields(devin) = applied %v, ignored %v, want command and wrapper honored", applied, ignored)
	}
}
