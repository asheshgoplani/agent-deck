package session

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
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

// A discovery begun before a fresh-restart clear cannot bind the previous
// conversation afterwards.
func TestDevinFreshRestart_StaleDiscoveryCannotRebind(t *testing.T) {
	inst := &Instance{ID: "devin-fresh", Tool: "devin", DevinStartedAt: time.Now().UnixMilli()}
	lookupEpoch := inst.devinCurrentEpoch() // a status-pass lookup in flight
	inst.clearSessionBindingForFreshStart()
	if inst.recordDevinSession("previous-conversation", lookupEpoch) {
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

// Saving while a status-pass lookup binds must read the pair under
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
		inst.recordDevinSession("raced-conversation", epoch)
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

// Review round 2 (#3346).

// The epoch and the bound a scan runs under come from one observation: a
// fresh restart racing the read never pairs the previous spawn's bound with
// the new epoch.
func TestDevinScanStart_EpochAndBoundFromOneObservation(t *testing.T) {
	inst := &Instance{ID: "devin-scan-start", Tool: "devin", DevinStartedAt: time.Now().UnixMilli()}
	before := inst.devinCurrentEpoch()
	done := make(chan struct{})
	go func() {
		defer close(done)
		inst.clearDevinBinding()
	}()
	defer func() { <-done }() // join the clear worker on every exit path
	for k := 0; k < 1000; k++ {
		epoch, bound := inst.devinScanStart()
		if epoch != before && !bound.IsZero() {
			t.Fatalf("scan start paired the new epoch %d with the previous spawn's bound %v", epoch, bound)
		}
	}
	<-done
	if epoch, bound := inst.devinScanStart(); epoch == before || !bound.IsZero() {
		t.Fatalf("after the clear: epoch %d (was %d), bound %v, want a new epoch and no bound", epoch, before, bound)
	}
}

// Two unbound instances in one directory on the fallback path (no lock
// files), racing for one new row: by time alone the row could be either
// one's, so neither binds it. The store's conditional claim still refuses an
// id another instance holds.
func TestClaimDevinSession_TwoInstancesOneConversation(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	storage, err := NewStorageWithProfile("_devin_claim_race")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	prev := statedb.GetGlobal()
	statedb.SetGlobal(storage.GetDB())
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	start := time.Now().Add(-time.Minute)
	a := NewInstanceWithTool("devin-a", ws, "devin")
	b := NewInstanceWithTool("devin-b", ws, "devin")
	for _, inst := range []*Instance{a, b} {
		inst.GroupPath, inst.LastStartedAt, inst.tmuxSession = DefaultGroupPath, start, nil
	}
	instances := []*Instance{a, b}
	if err := storage.SaveWithGroups(instances, NewGroupTree(instances)); err != nil {
		t.Fatalf("save: %v", err)
	}
	writeDevinFixtureSession(t, dbPath, "only-conversation", ws, time.Now(), time.Now(), "")

	var wg sync.WaitGroup
	gate := make(chan struct{})
	for _, inst := range instances {
		wg.Add(1)
		go func(inst *Instance) {
			defer wg.Done()
			<-gate
			epoch, bound := inst.devinScanStart()
			inst.claimDevinSession(bound, epoch)
		}(inst)
	}
	close(gate)
	wg.Wait()
	if a.devinBindingID() != "" || b.devinBindingID() != "" {
		t.Fatalf("bindings = %q / %q, want neither while two unbound instances share the folder", a.devinBindingID(), b.devinBindingID())
	}

	db := storage.GetDB()
	if claimed, err := db.ClaimDevinSessionBinding("devin-c-missing-row", "only-conversation", time.Now()); err != nil || claimed {
		t.Fatalf("an instance with no row claimed = %v, %v, want false (no durable claim)", claimed, err)
	}
	if claimed, err := db.ClaimDevinSessionBinding(a.ID, "only-conversation", time.Now()); err != nil || !claimed {
		t.Fatalf("store claim by a = %v, %v, want true", claimed, err)
	}
	if claimed, err := db.ClaimDevinSessionBinding(b.ID, "only-conversation", time.Now()); err != nil || claimed {
		t.Fatalf("store claim of an id a holds = %v, %v, want false", claimed, err)
	}
}

// A fresh restart that lands while a bind is between its epoch check and
// publishing waits for the bind, then removes it, so the previous id is not
// left bound (the clear also writes the empty binding to the store and
// unsets DEVIN_SESSION_ID).
func TestRecordDevinSession_FreshRestartCannotLandMidPublish(t *testing.T) {
	inst := &Instance{ID: "devin-mid-publish", Tool: "devin"}
	paused, release, clearing := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releasePublish := func() { releaseOnce.Do(func() { close(release) }) }
	oldPublish, oldClear := devinRecordPublishing, devinClearLocking
	devinRecordPublishing = func(*Instance) {
		close(paused)
		<-release
	}
	devinClearLocking = func(*Instance) { close(clearing) }
	t.Cleanup(func() { devinRecordPublishing, devinClearLocking = oldPublish, oldClear })

	epoch := inst.devinCurrentEpoch()
	recorded, cleared := make(chan struct{}), make(chan struct{})
	clearStarted := false
	// Every exit path releases the paused publication and joins both workers.
	defer func() {
		releasePublish()
		<-recorded
		if clearStarted {
			<-cleared
		}
	}()
	go func() {
		defer close(recorded)
		inst.recordDevinSession("previous-conversation", epoch)
	}()
	<-paused

	// While paused, the publication holds the lifecycle guard, so the clear
	// can only queue behind it. Without the guard the clear would run now.
	if inst.devinLifeMu.TryLock() {
		inst.devinLifeMu.Unlock()
		t.Fatal("a paused publication does not hold the binding's lifecycle guard")
	}
	clearStarted = true
	go func() {
		defer close(cleared)
		inst.clearSessionBindingForFreshStart()
	}()
	select {
	case <-clearing: // the clear has reached the guard
	case <-time.After(5 * time.Second):
		t.Fatal("the fresh-restart clear never reached the lifecycle guard")
	}
	select {
	case <-cleared:
		t.Fatal("the fresh-restart clear completed while a bind was mid-publish")
	default:
	}
	releasePublish()
	<-recorded
	<-cleared
	if sid := inst.devinBindingID(); sid != "" {
		t.Fatalf("binding after the fresh restart = %q, want none", sid)
	}
}

// Review round 3 (#3346).

// A reloaded instance has only LastStartedAt, at whole-second precision, and
// no DevinStartedAt. A conversation from the second before the launch must
// not pass the inclusive lower bound.
func TestFindLatestDevinSession_ReloadedInstanceExcludesPrecedingSecond(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now().Truncate(time.Second) // LastStartedAt as reloaded
	writeDevinFixtureSession(t, dbPath, "second-before", ws, launch.Add(-time.Second), launch, "")
	inst := &Instance{ID: "devin-reloaded", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	if got := FindLatestDevinSession(ws, inst.devinDiscoveryBound()); got != "" {
		t.Fatalf("bound %q, a conversation created the second before the launch", got)
	}
	writeDevinFixtureSession(t, dbPath, "launch-second", ws, launch, launch, "")
	if got := FindLatestDevinSession(ws, inst.devinDiscoveryBound()); got != "launch-second" {
		t.Fatalf("FindLatestDevinSession = %q, want launch-second", got)
	}
}

// Between a fresh-restart clear and the new spawn stamp, LastStartedAt
// still holds the previous start. No scan may bind the old conversation in
// that gap, or Start would resume it.
func TestDevinDiscovery_BlockedBetweenFreshClearAndSpawn(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	previousStart := time.Now().Add(-time.Minute)
	writeDevinFixtureSession(t, dbPath, "previous-conversation", ws, previousStart.Add(10*time.Second), time.Now(), "")
	inst := &Instance{ID: "devin-gap", Tool: "devin", ProjectPath: ws, LastStartedAt: previousStart, DevinStartedAt: previousStart.UnixMilli()}

	inst.clearDevinBinding()
	inst.UpdateDevinSession()
	if sid := inst.devinBindingID(); sid != "" {
		t.Fatalf("status scan bound %q between the clear and the new spawn", sid)
	}
	epoch, bound := inst.devinScanStart()
	if _, ok := inst.claimDevinSession(bound, epoch); ok {
		t.Fatal("a claim succeeded between the clear and the new spawn")
	}
	if got := inst.devinResumeTarget(); got != "" {
		t.Fatalf("devinResumeTarget = %q between the clear and the new spawn", got)
	}
	if cmd := inst.devinStartCommand(); strings.Contains(cmd, "--resume") {
		t.Fatalf("start command after a fresh clear = %q, want a fresh launch", cmd)
	}
	// The new spawn's stamp lifts the block; its bound excludes the old row.
	epoch, bound = inst.devinScanStart()
	if sid, _ := inst.claimDevinSession(bound, epoch); sid != "" {
		t.Fatalf("after the new spawn discovery picked %q, a row from the previous run", sid)
	}
}

// Instances whose rows are not saved yet hold no durable claim: racing for
// one conversation, neither publishes it. Once one is saved, it does.
func TestClaimDevinSession_UnsavedInstancesPublishNothing(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	storage, err := NewStorageWithProfile("_devin_claim_unsaved")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	prev := statedb.GetGlobal()
	statedb.SetGlobal(storage.GetDB())
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	start := time.Now().Add(-time.Minute)
	a := NewInstanceWithTool("devin-unsaved-a", ws, "devin")
	b := NewInstanceWithTool("devin-unsaved-b", ws, "devin")
	instances := []*Instance{a, b}
	for _, inst := range instances {
		inst.GroupPath, inst.LastStartedAt, inst.tmuxSession = DefaultGroupPath, start, nil
	}
	writeDevinFixtureSession(t, dbPath, "contested", ws, time.Now(), time.Now(), "")

	race := func() {
		var wg sync.WaitGroup
		gate := make(chan struct{})
		for _, inst := range instances {
			wg.Add(1)
			go func(inst *Instance) {
				defer wg.Done()
				<-gate
				epoch, bound := inst.devinScanStart()
				inst.claimDevinSession(bound, epoch)
			}(inst)
		}
		close(gate)
		wg.Wait()
	}

	race()
	if a.devinBindingID() != "" || b.devinBindingID() != "" {
		t.Fatalf("unsaved instances published %q / %q without a durable claim", a.devinBindingID(), b.devinBindingID())
	}

	saved := []*Instance{a}
	if err := storage.SaveWithGroups(saved, NewGroupTree(saved)); err != nil {
		t.Fatalf("save: %v", err)
	}
	race()
	if a.devinBindingID() != "contested" || b.devinBindingID() != "" {
		t.Fatalf("bindings with only a saved = %q / %q, want a to hold contested", a.devinBindingID(), b.devinBindingID())
	}
}

// Review round 4 (#3346).

// markStarted writes LastStartedAt under devinMu, which the devin status
// scan reads with i.mu released (run with -race).
func TestMarkStartedConcurrentWithDevinStatusScan(t *testing.T) {
	withFastDevinDetection(t)
	withDevinFixtureDB(t)
	inst := &Instance{ID: "devin-mark-started", Tool: "devin", ProjectPath: devinDetectWorkspace(t), LastStartedAt: time.Now()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for k := 0; k < 100; k++ {
			inst.markStarted()
		}
	}()
	defer func() { <-done }()
	for k := 0; k < 100; k++ {
		inst.UpdateDevinSession()
	}
}

// A fresh restart whose discarded-binding clear does not persist must fail
// rather than report success while the old id is still stored.
func TestClearSessionBindingForFreshStart_DevinPersistFailure(t *testing.T) {
	inst := &Instance{ID: "devin-clear-fail", Tool: "devin", DevinSessionID: "discarded"}
	prev := statedb.GetGlobal()
	statedb.SetGlobal(nil)
	t.Cleanup(func() { statedb.SetGlobal(prev) })
	if err := inst.clearSessionBindingForFreshStart(); err != nil {
		t.Fatalf("with no state database the clear failed: %v", err)
	}

	storage, err := NewStorageWithProfile("_devin_clear_fail")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	db := storage.GetDB()
	statedb.SetGlobal(db)
	if err := db.Close(); err != nil {
		t.Fatalf("close state db: %v", err)
	}
	inst.DevinSessionID = "discarded"
	if err := inst.clearSessionBindingForFreshStart(); err == nil {
		t.Fatal("the clear reported success although the empty binding was not stored")
	}
}

// Maintainer review (#3346): two unbound instances in one folder, A's row
// appears, and B's status pass runs first.

// With live panes, the lock file ties the row to A's pane: B does not take it
// and A binds it.
func TestDevinSwap_LivePanesBindByOwner(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	start := time.Now().Add(-time.Minute)
	a := &Instance{ID: "devin-swap-a", Tool: "devin", ProjectPath: ws, LastStartedAt: start}
	b := &Instance{ID: "devin-swap-b", Tool: "devin", ProjectPath: ws, LastStartedAt: start}
	withDevinPaneTrees(t, map[string][]int{a.ID: {500, 501}, b.ID: {600, 601}})
	writeDevinLock(t, dbPath, "a-typed-first", 501)
	writeDevinLock(t, dbPath, "b-not-yet", 601) // B's devin holds a session with no row yet
	writeDevinFixtureSession(t, dbPath, "a-typed-first", ws, time.Now(), time.Now(), "")

	b.UpdateDevinSession()
	if got := b.devinBindingID(); got != "" {
		t.Fatalf("B bound %q, A's conversation", got)
	}
	a.UpdateDevinSession()
	if got := a.devinBindingID(); got != "a-typed-first" {
		t.Fatalf("A bound %q, want its own a-typed-first", got)
	}
}

// Without lock files (the fallback path), B does not bind while A, also
// unbound, shares the folder.
func TestDevinSwap_FallbackSkipsWhileFolderIsShared(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	storage, err := NewStorageWithProfile("_devin_swap_fallback")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	prev := statedb.GetGlobal()
	statedb.SetGlobal(storage.GetDB())
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	start := time.Now().Add(-time.Minute)
	a := NewInstanceWithTool("devin-swap-fb-a", ws, "devin")
	b := NewInstanceWithTool("devin-swap-fb-b", ws, "devin")
	instances := []*Instance{a, b}
	for _, inst := range instances {
		inst.GroupPath, inst.LastStartedAt, inst.tmuxSession = DefaultGroupPath, start, nil
	}
	if err := storage.SaveWithGroups(instances, NewGroupTree(instances)); err != nil {
		t.Fatalf("save: %v", err)
	}
	writeDevinFixtureSession(t, dbPath, "a-typed-first", ws, time.Now(), time.Now(), "")

	b.UpdateDevinSession()
	if got := b.devinBindingID(); got != "" {
		t.Fatalf("B bound %q while another unbound devin instance shares the folder", got)
	}
}

// An instance that never gets a row drops to the slow cadence after
// devinStatusScanCap status-pass scans, so the next pass right after the
// budget is spent does not scan; a new spawn starts a new budget.
func TestUpdateDevinSession_ScanCap(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	old := devinStatusScanCap
	devinStatusScanCap = 3
	t.Cleanup(func() { devinStatusScanCap = old })
	ws := devinDetectWorkspace(t)
	inst := &Instance{ID: "devin-cap", Tool: "devin", ProjectPath: ws, LastStartedAt: time.Now().Add(-time.Minute)}
	for k := 0; k < 3; k++ {
		inst.UpdateDevinSession()
	}
	writeDevinFixtureSession(t, dbPath, "too-late", ws, time.Now(), time.Now(), "")
	inst.UpdateDevinSession()
	if got := inst.devinBindingID(); got != "" {
		t.Fatalf("bound %q after the scan budget was spent", got)
	}
	inst.beginDevinSpawn()
	inst.devinMu.Lock()
	scans := inst.devinScans
	inst.devinMu.Unlock()
	if scans != 0 {
		t.Fatalf("a new spawn kept %d spent scans, want a fresh budget", scans)
	}
}

// The status pass is what captures a devin id now (there is no post-spawn
// goroutine): a waiting devin pane whose devin process holds a session gets
// bound through UpdateStatus alone. Fails if updateStatus stops calling
// UpdateDevinSession.
func TestUpdateStatus_CapturesDevinSessionID(t *testing.T) {
	skipIfNoTmuxBinary(t)
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)

	inst := NewInstanceWithTool("devin-status-pass", ws, "devin")
	// A passthrough command: the pane shows Devin's idle composer.
	inst.Command = "printf 'Ask Devin to build features, fix bugs, or work on your code\\n'; exec sleep 60"
	if err := inst.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	time.Sleep(time.Second)
	tmux.ExpireStartupWindowForTest(t, inst.tmuxSession)
	tmux.SeedPaneInfoCacheForTest(t, map[string]tmux.PaneInfo{inst.tmuxSession.Name: {CurrentCommand: "devin"}})

	withDevinPaneTrees(t, map[string][]int{inst.ID: {4242}})
	writeDevinLock(t, dbPath, "status-pass-conversation", 4242)
	writeDevinFixtureSession(t, dbPath, "status-pass-conversation", ws, time.Now(), time.Now(), "")

	deadline := time.Now().Add(10 * time.Second)
	for inst.devinBindingID() == "" && time.Now().Before(deadline) {
		if err := inst.UpdateStatus(); err != nil {
			t.Fatalf("UpdateStatus: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got := inst.devinBindingID(); got != "status-pass-conversation" {
		t.Fatalf("after the status pass the binding is %q (status %s), want status-pass-conversation", got, inst.GetStatusThreadSafe())
	}
}

// Thread 4735057347: the pane-env re-publish (SyncSessionIDsToTmux, run by
// the TUI tick) holds the binding's lifecycle guard. A fresh restart that
// lands while it is paused after its snapshot waits for it, then unsets
// DEVIN_SESSION_ID, so the old id is not left in the pane for
// SyncSessionIDsFromTmux to adopt back.
func TestSyncSessionIDsToTmux_FreshRestartCannotLandMidPublish(t *testing.T) {
	skipIfNoTmuxBinary(t)
	inst := NewInstanceWithTool("devin-sync-publish", t.TempDir(), "devin")
	inst.Command = "exec sleep 60" // passthrough: a live pane, no real devin
	if err := inst.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	inst.devinMu.Lock()
	inst.DevinSessionID = "previous-conversation"
	inst.devinMu.Unlock()

	paused, release, clearing := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releasePublish := func() { releaseOnce.Do(func() { close(release) }) }
	oldPublish, oldClear := devinTmuxPublishing, devinClearLocking
	devinTmuxPublishing = func(*Instance) {
		close(paused)
		<-release
	}
	devinClearLocking = func(*Instance) { close(clearing) }
	t.Cleanup(func() { devinTmuxPublishing, devinClearLocking = oldPublish, oldClear })

	synced, cleared := make(chan struct{}), make(chan struct{})
	clearStarted := false
	// Every exit path releases the paused publish and joins both workers.
	defer func() {
		releasePublish()
		<-synced
		if clearStarted {
			<-cleared
		}
	}()
	go func() {
		defer close(synced)
		inst.SyncSessionIDsToTmux()
	}()
	select {
	case <-paused:
	case <-time.After(10 * time.Second):
		t.Fatal("SyncSessionIDsToTmux never reached the DEVIN_SESSION_ID publish")
	}

	// While paused, the publish holds the lifecycle guard, so the clear can
	// only queue behind it. Without the guard the clear would run now and the
	// paused publish would then write the discarded id back.
	if inst.devinLifeMu.TryLock() {
		inst.devinLifeMu.Unlock()
		t.Fatal("a paused DEVIN_SESSION_ID publish does not hold the binding's lifecycle guard")
	}
	clearStarted = true
	go func() {
		defer close(cleared)
		_ = inst.clearSessionBindingForFreshStart()
	}()
	select {
	case <-clearing:
	case <-time.After(5 * time.Second):
		t.Fatal("the fresh-restart clear never reached the lifecycle guard")
	}
	select {
	case <-cleared:
		t.Fatal("the fresh-restart clear completed while DEVIN_SESSION_ID was mid-publish")
	default:
	}
	releasePublish()
	<-synced
	<-cleared

	if sid := inst.devinBindingID(); sid != "" {
		t.Fatalf("binding after the fresh restart = %q, want none", sid)
	}
	if v, err := inst.tmuxSession.ReadEnvironment("DEVIN_SESSION_ID"); err != nil || v == "previous-conversation" {
		t.Fatalf("pane DEVIN_SESSION_ID after the fresh restart = %q (%v), want the discarded id gone", v, err)
	}
}
