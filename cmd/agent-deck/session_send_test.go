package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// mockStatusChecker implements statusChecker for testing waitForCompletion.
type mockStatusChecker struct {
	statuses []string // statuses returned in order
	errors   []error  // errors returned in order (nil = no error)
	idx      atomic.Int32
}

func (m *mockStatusChecker) GetStatus() (string, error) {
	i := int(m.idx.Add(1) - 1)
	if i >= len(m.statuses) {
		// Stay on last status if we exceed the list
		i = len(m.statuses) - 1
	}
	var err error
	if i < len(m.errors) {
		err = m.errors[i]
	}
	return m.statuses[i], err
}

// fastWaitForCompletion shrinks waitForCompletion's 1s grace and 2s poll
// interval for the scripted-checker tests below. The checker is driven by
// call count, not wall time, so every test still walks the same status and
// error sequence; it just no longer sleeps 2s between scripted polls.
// Never call it from a t.Parallel test: it mutates the package var
// waitForCompletionTiming, which every waitForCompletion caller reads.
func fastWaitForCompletion(t *testing.T) {
	t.Helper()
	saved := waitForCompletionTiming
	waitForCompletionTiming.grace = time.Millisecond
	waitForCompletionTiming.poll = 5 * time.Millisecond
	t.Cleanup(func() { waitForCompletionTiming = saved })
}

func TestWaitForCompletion_ImmediateWaiting(t *testing.T) {
	fastWaitForCompletion(t)
	mock := &mockStatusChecker{
		statuses: []string{"waiting"},
	}
	status, err := waitForCompletion(mock, 5*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != "waiting" {
		t.Errorf("expected status 'waiting', got %q", status)
	}
}

func TestShouldSkipConductorHeartbeatSend_UsesHeartbeatPrefixOnlyForConductors(t *testing.T) {
	conductor := &session.Instance{Title: "conductor-ops"}
	regular := &session.Instance{Title: "ops"}

	if shouldSkipConductorHeartbeatSend(regular, session.ConductorHeartbeatMessagePrefix+" check") {
		t.Fatal("regular sessions must not be treated as conductor heartbeats")
	}
	if shouldSkipConductorHeartbeatSend(regular, session.ConductorBridgeHeartbeatPrefix+" check") {
		t.Fatal("regular sessions must not be treated as bridge conductor heartbeats")
	}
	if shouldSkipConductorHeartbeatSend(conductor, "hello") {
		t.Fatal("non-heartbeat messages must not be treated as conductor heartbeats")
	}
}

func TestShouldSkipConductorHeartbeatSend_ZeroLastActivitySends(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	if err := session.SaveConductorMeta(&session.ConductorMeta{
		Name:                 "ops",
		Profile:              "default",
		Agent:                session.ConductorAgentClaude,
		HeartbeatEnabled:     true,
		HeartbeatIdleMinutes: 10,
		CreatedAt:            "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("save conductor meta: %v", err)
	}

	storage, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatalf("setup storage: %v", err)
	}
	conductor := session.NewInstance("conductor-ops", "/tmp")
	conductor.IsConductor = true
	if err := storage.Save([]*session.Instance{conductor}); err != nil {
		t.Fatalf("save conductor instance: %v", err)
	}

	if shouldSkipConductorHeartbeatSend(conductor, session.ConductorHeartbeatMessagePrefix+" check") {
		t.Fatal("zero last activity must not suppress conductor heartbeats")
	}
}

// writeHookStatusForTest writes a hook-status JSON file for the given instance
// with the timestamp set to `age` ago. Used by the inactivity-pause tests to
// simulate sessions that last produced activity at a known point in the past.
func writeHookStatusForTest(t *testing.T, instanceID string, age time.Duration) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("home dir: %v", err)
	}
	hooksDir := filepath.Join(home, ".agent-deck", "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}
	ts := time.Now().Add(-age).Unix()
	body := fmt.Sprintf(`{"status":"waiting","session_id":%q,"event":"Stop","ts":%d}`, instanceID, ts)
	if err := os.WriteFile(filepath.Join(hooksDir, instanceID+".json"), []byte(body), 0o644); err != nil {
		t.Fatalf("write hook status: %v", err)
	}
}

// TestShouldSkipConductorHeartbeatSend_SkipsWhenIdleExceeded is the
// positive-case regression for @yaroshevych's #839: when the most recent
// managed-session activity is older than HeartbeatIdleMinutes, the conductor's
// heartbeat MUST be suppressed.
func TestShouldSkipConductorHeartbeatSend_SkipsWhenIdleExceeded(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	if err := session.SaveConductorMeta(&session.ConductorMeta{
		Name:                 "ops",
		Profile:              "default",
		Agent:                session.ConductorAgentClaude,
		HeartbeatEnabled:     true,
		HeartbeatIdleMinutes: 10,
		CreatedAt:            "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("save conductor meta: %v", err)
	}

	storage, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatalf("setup storage: %v", err)
	}

	conductor := session.NewInstance("conductor-ops", "/tmp")
	conductor.IsConductor = true
	worker := session.NewInstance("worker-1", "/tmp/work")
	worker.ParentSessionID = conductor.ID
	if err := storage.Save([]*session.Instance{conductor, worker}); err != nil {
		t.Fatalf("save instances: %v", err)
	}

	// Worker last produced activity 11 minutes ago — past the 10-minute gate.
	writeHookStatusForTest(t, worker.ID, 11*time.Minute)

	if !shouldSkipConductorHeartbeatSend(conductor, session.ConductorHeartbeatMessagePrefix+" check") {
		t.Fatal("heartbeat should be skipped when last activity exceeds idle threshold")
	}
	if !shouldSkipConductorHeartbeatSend(conductor, session.ConductorBridgeHeartbeatPrefix+" check") {
		t.Fatal("heartbeat should also be skipped for bridge-prefix heartbeat messages")
	}
}

// TestShouldSkipConductorHeartbeatSend_DoesNotSkipWithinIdleWindow ensures
// that activity newer than HeartbeatIdleMinutes leaves the heartbeat enabled.
// This is the boundary case that proves the gate isn't simply "fire always" or
// "fire never".
func TestShouldSkipConductorHeartbeatSend_DoesNotSkipWithinIdleWindow(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	if err := session.SaveConductorMeta(&session.ConductorMeta{
		Name:                 "ops",
		Profile:              "default",
		Agent:                session.ConductorAgentClaude,
		HeartbeatEnabled:     true,
		HeartbeatIdleMinutes: 10,
		CreatedAt:            "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("save conductor meta: %v", err)
	}

	storage, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatalf("setup storage: %v", err)
	}

	conductor := session.NewInstance("conductor-ops", "/tmp")
	conductor.IsConductor = true
	worker := session.NewInstance("worker-1", "/tmp/work")
	worker.ParentSessionID = conductor.ID
	if err := storage.Save([]*session.Instance{conductor, worker}); err != nil {
		t.Fatalf("save instances: %v", err)
	}

	// Worker last produced activity 5 minutes ago — well within the 10-minute gate.
	writeHookStatusForTest(t, worker.ID, 5*time.Minute)

	if shouldSkipConductorHeartbeatSend(conductor, session.ConductorHeartbeatMessagePrefix+" check") {
		t.Fatal("heartbeat must not be skipped while activity is within the idle window")
	}
}

// TestShouldSkipConductorHeartbeatSend_DisabledThresholdNeverSkips proves the
// feature is opt-in: HeartbeatIdleMinutes=0 disables the gate even when the
// last activity is far older than any plausible threshold.
func TestShouldSkipConductorHeartbeatSend_DisabledThresholdNeverSkips(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	if err := session.SaveConductorMeta(&session.ConductorMeta{
		Name:                 "ops",
		Profile:              "default",
		Agent:                session.ConductorAgentClaude,
		HeartbeatEnabled:     true,
		HeartbeatIdleMinutes: 0, // disabled
		CreatedAt:            "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("save conductor meta: %v", err)
	}

	storage, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatalf("setup storage: %v", err)
	}

	conductor := session.NewInstance("conductor-ops", "/tmp")
	conductor.IsConductor = true
	worker := session.NewInstance("worker-1", "/tmp/work")
	worker.ParentSessionID = conductor.ID
	if err := storage.Save([]*session.Instance{conductor, worker}); err != nil {
		t.Fatalf("save instances: %v", err)
	}

	writeHookStatusForTest(t, worker.ID, 24*time.Hour)

	if shouldSkipConductorHeartbeatSend(conductor, session.ConductorHeartbeatMessagePrefix+" check") {
		t.Fatal("heartbeat must not be skipped when HeartbeatIdleMinutes is 0")
	}
}

func TestWaitForCompletion_ActiveThenWaiting(t *testing.T) {
	fastWaitForCompletion(t)
	mock := &mockStatusChecker{
		statuses: []string{"active", "active", "waiting"},
	}
	status, err := waitForCompletion(mock, 30*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != "waiting" {
		t.Errorf("expected status 'waiting', got %q", status)
	}
}

func TestWaitForCompletion_ActiveThenIdle(t *testing.T) {
	fastWaitForCompletion(t)
	mock := &mockStatusChecker{
		statuses: []string{"active", "idle"},
	}
	status, err := waitForCompletion(mock, 30*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != "idle" {
		t.Errorf("expected status 'idle', got %q", status)
	}
}

func TestWaitForCompletion_ActiveThenInactive(t *testing.T) {
	fastWaitForCompletion(t)
	mock := &mockStatusChecker{
		statuses: []string{"active", "inactive"},
	}
	status, err := waitForCompletion(mock, 30*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != "inactive" {
		t.Errorf("expected status 'inactive', got %q", status)
	}
}

func TestWaitForCompletion_TransientErrors(t *testing.T) {
	fastWaitForCompletion(t)
	mock := &mockStatusChecker{
		statuses: []string{"", "", "waiting"},
		errors:   []error{fmt.Errorf("tmux error"), fmt.Errorf("tmux error"), nil},
	}
	status, err := waitForCompletion(mock, 30*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != "waiting" {
		t.Errorf("expected status 'waiting', got %q", status)
	}
}

func TestWaitForCompletion_SessionDeath(t *testing.T) {
	fastWaitForCompletion(t)
	// When GetStatus returns 5+ consecutive errors, the session is dead.
	// waitForCompletion should return ("error", nil) instead of hanging.
	mock := &mockStatusChecker{
		statuses: []string{"", "", "", "", "", "", ""},
		errors: []error{
			fmt.Errorf("tmux session not found"),
			fmt.Errorf("tmux session not found"),
			fmt.Errorf("tmux session not found"),
			fmt.Errorf("tmux session not found"),
			fmt.Errorf("tmux session not found"),
			fmt.Errorf("tmux session not found"),
			fmt.Errorf("tmux session not found"),
		},
	}
	status, err := waitForCompletion(mock, 10*time.Second)
	if err != nil {
		t.Fatalf("expected nil error (session death detection), got: %v", err)
	}
	if status != "error" {
		t.Errorf("expected status 'error' for session death, got %q", status)
	}
}

func TestWaitForCompletion_TransientRecovery(t *testing.T) {
	fastWaitForCompletion(t)
	// Fewer than 5 consecutive errors should recover when a valid status follows.
	mock := &mockStatusChecker{
		statuses: []string{"", "", "", "waiting"},
		errors:   []error{fmt.Errorf("tmux error"), fmt.Errorf("tmux error"), fmt.Errorf("tmux error"), nil},
	}
	status, err := waitForCompletion(mock, 30*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != "waiting" {
		t.Errorf("expected status 'waiting' after transient recovery, got %q", status)
	}
}

func TestWaitForCompletion_Timeout(t *testing.T) {
	fastWaitForCompletion(t)
	mock := &mockStatusChecker{
		statuses: []string{"active"}, // Stays active forever
	}
	// A short timeout against the 5ms poll: many "active" polls, then the
	// deadline, so the test doesn't block
	_, err := waitForCompletion(mock, 200*time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
}

type mockSendRetryTarget struct {
	sendKeysErr error
	statuses    []string
	statusErrs  []error
	panes       []string
	paneErrs    []error

	statusIdx atomic.Int32
	paneIdx   atomic.Int32

	sendKeysCalls    int32
	sendEnterCalls   int32
	sendCtrlCCalls   int32
	sendChunkedCalls int32
}

func (m *mockSendRetryTarget) SendKeysChunked(_ string) error {
	atomic.AddInt32(&m.sendChunkedCalls, 1)
	return nil
}

func (m *mockSendRetryTarget) SendKeysAndEnter(_ string) error {
	atomic.AddInt32(&m.sendKeysCalls, 1)
	return m.sendKeysErr
}

// SendKeysAndEnterChecked mirrors *tmux.Session's real contract closely
// enough for tests exercising sendRetryOptions.expectedPasteBreaks: the keys
// count as one send-keys call either way, then check runs against the next
// captured pane and a not-ok verdict withholds the Enter and returns its
// error.
func (m *mockSendRetryTarget) SendKeysAndEnterChecked(_ string, capture func() (string, error), check tmux.PostPasteCheck) error {
	atomic.AddInt32(&m.sendKeysCalls, 1)
	if m.sendKeysErr != nil {
		return m.sendKeysErr
	}
	pane, capErr := capture()
	if ok, err := check(pane, capErr); !ok {
		return err
	}
	return nil
}

func (m *mockSendRetryTarget) GetStatus() (string, error) {
	i := int(m.statusIdx.Add(1) - 1)
	if len(m.statuses) == 0 {
		return "", nil
	}
	if i >= len(m.statuses) {
		i = len(m.statuses) - 1
	}
	var err error
	if i < len(m.statusErrs) {
		err = m.statusErrs[i]
	}
	return m.statuses[i], err
}

func (m *mockSendRetryTarget) SendEnter() error {
	atomic.AddInt32(&m.sendEnterCalls, 1)
	return nil
}

func (m *mockSendRetryTarget) SendCtrlC() error {
	atomic.AddInt32(&m.sendCtrlCCalls, 1)
	return nil
}

func (m *mockSendRetryTarget) CapturePaneFresh() (string, error) {
	i := int(m.paneIdx.Add(1) - 1)
	if len(m.panes) == 0 {
		return "", nil
	}
	if i >= len(m.panes) {
		i = len(m.panes) - 1
	}
	var err error
	if i < len(m.paneErrs) {
		err = m.paneErrs[i]
	}
	return m.panes[i], err
}

func TestSendWithRetryTarget_SkipVerify(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting"},
		panes:    []string{""},
	}
	_, err := sendWithRetryTarget(mock, "hello", true, sendRetryOptions{maxRetries: 4, checkDelay: 0})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if atomic.LoadInt32(&mock.sendEnterCalls) != 0 {
		t.Fatalf("expected 0 SendEnter calls, got %d", mock.sendEnterCalls)
	}
}

func TestSendWithRetryTarget_StopsWhenActive(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"active"},
		panes:    []string{""},
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{maxRetries: 4, checkDelay: 0})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if atomic.LoadInt32(&mock.sendEnterCalls) != 0 {
		t.Fatalf("expected 0 SendEnter calls, got %d", mock.sendEnterCalls)
	}
}

// TestSendWithRetryTarget_WaitingWithoutPasteMarker_ErrorsUnderVerifyDelivery
// is the rewrite of the prior _WaitingWithoutPasteMarkerReturnsSuccess
// canonization test. The legacy assertion (`err == nil` for waiting-only
// pane with no marker, no active) encoded the exact silent-drop contract
// that issue #876 fixed: the impl correctly errors now, but with that test
// asserting nil any future fix that removes the bug would have broken the
// suite. Under the post-#876 contract (defaultSendOptions has
// verifyDelivery=true), absence of any positive evidence MUST surface as an
// error. The behavioral state-machine assertion (4 aggressive nudges) is
// preserved because the loop still runs to budget exhaustion before the
// verifyDelivery check fires.
func TestSendWithRetryTarget_WaitingWithoutPasteMarker_ErrorsUnderVerifyDelivery(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting", "waiting", "waiting", "waiting"},
		panes:    []string{"", "", "", ""},
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 4, checkDelay: 0, verifyDelivery: true,
	})
	if err == nil {
		t.Fatal("issue #876: expected delivery-verification error when " +
			"the pane never showed any marker, the message body never " +
			"surfaced, and the agent never transitioned to 'active'")
	}
	if !strings.Contains(err.Error(), "876") {
		t.Errorf("expected error to reference issue #876, got: %v", err)
	}
	// State-machine guard: with aggressive early retry (retry < 5), all 4
	// iterations nudge Enter even though the run ultimately errors.
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 4 {
		t.Fatalf("expected 4 aggressive early SendEnter calls for waiting-without-active state, got %d", got)
	}
}

// TestSendWithRetryTarget_RetriesOnUnsentPasteMarker locks in the post-#876
// contract for the unsent-paste-marker evidence axis: the marker IS positive
// evidence the keystrokes reached the inner agent, so verifyDelivery must not
// raise the #876 silent-drop error. The behavioral state-machine assertion (5
// SendEnter retries) is preserved. Since #1413 the marker must CLEAR by the
// final check for the send to count as submitted — a marker that persists
// through the whole budget is classified typed_not_submitted (see
// TestSendWithRetryTarget_TypedNotSubmitted_ErrorsWithStatus), so this
// scenario ends with the paste accepted on the last retry.
func TestSendWithRetryTarget_RetriesOnUnsentPasteMarker(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting", "waiting", "waiting", "waiting", "waiting"},
		panes: []string{
			"[Pasted text #1 +89 lines]",
			"[Pasted text #1 +89 lines]",
			"[Pasted text #1 +89 lines]",
			"[Pasted text #1 +89 lines]",
			"[Pasted text #1 +89 lines]",
			"", // final post-budget check: paste accepted, composer clear
		},
	}
	delivery, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 5, checkDelay: 0, verifyDelivery: true,
	})
	if err != nil {
		t.Fatalf("verifyDelivery must accept unsent-marker-then-clear as evidence: %v", err)
	}
	if delivery != deliverySubmitted {
		t.Fatalf("delivery: want %q, got %q", deliverySubmitted, delivery)
	}
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 5 {
		t.Fatalf("expected 5 SendEnter calls while unsent marker persists, got %d", got)
	}
}

func TestSendWithRetryTarget_TranscriptPasteMarkerDoesNotBecomeTypedNotSubmitted(t *testing.T) {
	// `paste-buffer -p` leaves this marker in transcript scrollback after the
	// agent accepts the message. The live composer below it is empty. Whole-pane
	// matching used to keep nudging Enter and classify the accepted send as
	// typed_not_submitted.
	pane := "assistant response\n[Pasted text #1 +89 lines]\n────────────\n❯ \n────────────\n"
	mock := &mockSendRetryTarget{
		statuses: []string{"active", "active"},
		panes:    []string{pane, pane},
	}
	delivery, err := sendWithRetryTarget(mock, "first line\nsecond line", false, sendRetryOptions{
		maxRetries: 2, checkDelay: 0, verifyDelivery: true, composerPasteFreeBeforeSend: true,
	})
	if err != nil || delivery != deliverySubmitted {
		t.Fatalf("accepted multiline send misclassified: delivery=%q err=%v", delivery, err)
	}
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 0 {
		t.Fatalf("transcript marker caused %d spurious Enter nudges", got)
	}
}

// TestSendWithRetryTarget_DetectsPasteMarkerAfterInitialWaiting locks in the
// post-#876 contract: an active-status transition (and a paste marker en
// route) IS positive evidence, so verifyDelivery returns nil. State-machine
// assertion preserved.
func TestSendWithRetryTarget_DetectsPasteMarkerAfterInitialWaiting(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting", "waiting", "active"},
		panes: []string{
			"",
			"[Pasted text #1 +18 lines]",
			"",
		},
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 5, checkDelay: 0, verifyDelivery: true,
	})
	if err != nil {
		t.Fatalf("verifyDelivery must accept paste-marker→active as evidence: %v", err)
	}
	// 2 calls: retry 0 fires early aggressive nudge (waiting, no active seen),
	// retry 1 fires from paste marker detection.
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 2 {
		t.Fatalf("expected 2 SendEnter calls (1 early nudge + 1 paste marker), got %d", got)
	}
}

func TestSendWithRetryTarget_RetriesWhenComposerPromptStillHasMessage(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting", "active"},
		panes: []string{
			"❯ Write one line: LAUNCH_OK",
			"",
		},
	}
	_, err := sendWithRetryTarget(mock, "Write one line: LAUNCH_OK", false, sendRetryOptions{maxRetries: 4, checkDelay: 0})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 1 {
		t.Fatalf("expected 1 SendEnter call when composer still has unsent message, got %d", got)
	}
}

func TestSendWithRetryTarget_RetriesWhenWrappedComposerPromptStillHasMessage(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting", "active"},
		panes: []string{
			"────────────────\n❯ Read these 3 files and produce a summary for DIAGTOKEN_123. Keep\n  under 80 lines.\n────────────────",
			"",
		},
	}
	message := "Read these 3 files and produce a summary for DIAGTOKEN_123. Keep under 80 lines."
	_, err := sendWithRetryTarget(mock, message, false, sendRetryOptions{maxRetries: 4, checkDelay: 0})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 1 {
		t.Fatalf("expected 1 SendEnter call when wrapped composer prompt still has unsent message, got %d", got)
	}
}

// TestSendWithRetryTarget_AmbiguousStateFallback_ErrorsUnderVerifyDelivery is
// the rewrite of _AmbiguousStateUsesLimitedFallbackRetries. Ambiguous status
// ("error" returned by tmux GetStatus, not the StatusError surfaced to UI)
// with an empty pane is the canonical silent-drop shape: zero positive
// evidence across all four axes (no active, no marker, no message-in-pane,
// no successful resend). Under verifyDelivery this MUST error. State-machine
// assertion (4 fallback nudges) preserved.
func TestSendWithRetryTarget_AmbiguousStateFallback_ErrorsUnderVerifyDelivery(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"error", "error", "error", "error"},
		panes:    []string{"", "", "", ""},
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 4, checkDelay: 0, verifyDelivery: true,
	})
	if err == nil {
		t.Fatal("issue #876: ambiguous-status loop with no evidence must surface an error")
	}
	if !strings.Contains(err.Error(), "876") {
		t.Errorf("expected error to reference issue #876, got: %v", err)
	}
	// State-machine guard: ambiguous-state Enter budget is 4; all 4 retries
	// nudge Enter even though the run errors at the end.
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 4 {
		t.Fatalf("expected 4 fallback SendEnter calls (increased budget), got %d", got)
	}
}

func TestSendWithRetryTarget_ReturnsErrorWhenInitialSendFails(t *testing.T) {
	mock := &mockSendRetryTarget{
		sendKeysErr: fmt.Errorf("tmux send failed"),
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{maxRetries: 3, checkDelay: 0})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to send message") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

// TestSendWithRetryTarget_AggressiveEarlyEnterNudge guards the
// retry-cadence state machine (5 early + every-2nd thereafter) AND the
// post-#876 silent-drop contract. Status stays "waiting" with empty pane
// throughout: verifyDelivery must error because nothing constitutes evidence.
func TestSendWithRetryTarget_AggressiveEarlyEnterNudge(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{
			"waiting", "waiting", "waiting", "waiting", "waiting", // retries 0-4: all nudge
			"waiting", "waiting", "waiting", "waiting", "waiting", // retries 5-9: even nudge
		},
		panes: []string{"", "", "", "", "", "", "", "", "", ""},
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 10, checkDelay: 0, verifyDelivery: true,
	})
	if err == nil {
		t.Fatal("issue #876: 10 waiting-no-evidence checks must error under verifyDelivery")
	}
	if !strings.Contains(err.Error(), "876") {
		t.Errorf("expected error to reference issue #876, got: %v", err)
	}
	// First 5 retries (0-4): all nudge = 5 calls
	// Retries 5-9: retry%2==0 means retries 6, 8 nudge = 2 calls
	// Total: 5 + 2 = 7
	// (retry 5 is not < 5 and 5%2 != 0; retry 7, 9 likewise skip.)
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 7 {
		t.Fatalf("expected 7 SendEnter calls (5 early + 2 even), got %d", got)
	}
}

// TestSendWithRetryTarget_IncreasedAmbiguousBudget guards the
// ambiguous-status Enter budget (4, up from 2) AND the post-#876 silent-drop
// contract. With "error" GetStatus and empty panes, no evidence axis fires —
// verifyDelivery must error.
func TestSendWithRetryTarget_IncreasedAmbiguousBudget(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"error", "error", "error", "error", "error"},
		panes:    []string{"", "", "", "", ""},
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 5, checkDelay: 0, verifyDelivery: true,
	})
	if err == nil {
		t.Fatal("issue #876: ambiguous-only run with no evidence must error under verifyDelivery")
	}
	if !strings.Contains(err.Error(), "876") {
		t.Errorf("expected error to reference issue #876, got: %v", err)
	}
	// Retries 0, 1, 2, 3 are < 4 so SendEnter is called 4 times; retry 4 is not.
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 4 {
		t.Fatalf("expected 4 SendEnter calls for increased ambiguous budget, got %d", got)
	}
}

func TestSendWithRetryTarget_NeverInterruptsBeforeDelayedActivity(t *testing.T) {
	statuses := make([]string, 12)
	panes := make([]string, 12)
	for i := range statuses {
		statuses[i] = "waiting"
		panes[i] = ""
	}
	statuses[10] = "active"
	statuses[11] = "active"

	mock := &mockSendRetryTarget{
		statuses: statuses,
		panes:    panes,
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{maxRetries: 12, checkDelay: 0})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := atomic.LoadInt32(&mock.sendCtrlCCalls); got != 0 {
		t.Fatalf("expected 0 SendCtrlC calls, got %d", got)
	}
	if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
		t.Fatalf("expected 1 SendKeysAndEnter call, got %d", got)
	}
}

func TestSendWithRetryTarget_NeverInterruptsOrResendsAfterUnconfirmedDelivery(t *testing.T) {
	n := 40
	statuses := make([]string, n)
	panes := make([]string, n)
	for i := range statuses {
		statuses[i] = "waiting"
		panes[i] = ""
	}
	mock := &mockSendRetryTarget{
		statuses: statuses,
		panes:    panes,
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: n, checkDelay: 0, verifyDelivery: true,
	})
	if err == nil {
		t.Fatal("issue #876: 40 waiting checks with 3 unacknowledged resends and no " +
			"evidence axis firing must error under verifyDelivery")
	}
	if !strings.Contains(err.Error(), "876") {
		t.Errorf("expected error to reference issue #876, got: %v", err)
	}
	if got := atomic.LoadInt32(&mock.sendCtrlCCalls); got != 0 {
		t.Fatalf("expected 0 SendCtrlC calls, got %d", got)
	}
	if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
		t.Fatalf("expected 1 SendKeysAndEnter call, got %d", got)
	}
}

// --- Issue #616 regression tests ---------------------------------------
//
// Bug: `session send --no-wait` on a freshly-launched Claude session can
// exit the verification loop on `activeChecks>=2` (status="active" from
// startup animations) BEFORE Claude's composer has rendered. By the time
// the composer shows the still-unsent message, the loop has already
// returned "success" — leaving the prompt typed-but-not-submitted.
//
// Fix: preflight readiness barrier (capped) + extended verification
// budget in `noWaitSendOptions`. Tests verify both.
// -----------------------------------------------------------------------

// TestSendNoWait_ReEntersWhenComposerRendersLate simulates the #616 race:
// Claude reports "active" (loading) while the composer is blank, then the
// composer renders with the unsent message. On main, the --no-wait
// verification loop exits on `activeChecks>=2` before the composer
// renders, so no re-Enter fires.
//
// RED on main (v1.7.9): SendEnter fires 0 times.
// GREEN after fix (v1.7.10): the preflight barrier waits for the composer
// to render, then the verification loop detects the unsent prompt and
// fires SendEnter.
func TestSendNoWait_ReEntersWhenComposerRendersLate(t *testing.T) {
	// Preflight barrier polls the pane until the composer renders; the guard
	// then checks for an operator draft; the verification loop polls again.
	// Build a pane track where the composer renders empty at index 5
	// (preflight passes, guard passes), then — after the send — shows the
	// message typed-but-unsent (swallowed Enter, the #616 late-mount race)
	// until the retry Enter is accepted.
	const lateRenderAt = 5
	n := 40 // generous so preflight + guard + verification have fuel
	statuses := make([]string, n)
	panes := make([]string, n)
	for i := 0; i < lateRenderAt; i++ {
		statuses[i] = "waiting"
		panes[i] = "" // no composer yet
	}
	// Index 5: composer renders empty (preflight returns; guard sees no
	// draft). Index 6: guard capture. Index 7: the input gate before the
	// paste. Indices 8-11: the sent message sits unsent at the prompt.
	// Index 12+: Enter accepted, composer clear.
	for i := lateRenderAt; i < n; i++ {
		statuses[i] = "waiting"
		panes[i] = "❯ "
	}
	for i := 8; i <= 11 && i < n; i++ {
		panes[i] = "❯ TEST_MSG_616"
	}
	mock := &mockSendRetryTarget{statuses: statuses, panes: panes}

	tun := noWaitSendTuning()
	tun.preflightPoll = time.Millisecond
	tun.guardPoll = time.Millisecond
	tun.guardHold = 50 * time.Millisecond
	tun.guardClearWait = 10 * time.Millisecond
	tun.settleDelay = 0
	tun.retry.checkDelay = 0
	_, err := executeSend(mock, "claude", "TEST_MSG_616", true, tun)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := atomic.LoadInt32(&mock.sendEnterCalls); got == 0 {
		t.Fatalf("issue #616 regression: sendNoWait returned without firing "+
			"SendEnter when the composer showed the unsent message after a "+
			"late render (SendEnter calls = %d, expected ≥1)", got)
	}
	// Belt-and-suspenders: message must not have been re-sent (would
	// regress #479). Only one initial SendKeysAndEnter is allowed.
	if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
		t.Fatalf("expected exactly 1 SendKeysAndEnter (initial send), got %d "+
			"— #479 regression: --no-wait must never re-paste the payload", got)
	}
}

// TestSendWithRetryTarget_NoWait_BudgetSpansRealisticClaudeStartup asserts
// that `noWaitSendOptions()` has enough retries to cover ~5+ seconds of
// Claude startup. Guard against silent budget shrinkage in future refactors.
func TestSendWithRetryTarget_NoWait_BudgetSpansRealisticClaudeStartup(t *testing.T) {
	opts := noWaitSendOptions()
	total := time.Duration(opts.maxRetries) * opts.checkDelay
	if total < 4*time.Second {
		t.Fatalf("--no-wait verification budget too short to span Claude "+
			"startup: %v (need ≥4s). Issue #616 repro window is 5-40s.", total)
	}
	if opts.maxFullResends >= 0 {
		t.Fatalf("--no-wait must have maxFullResends=-1 to preserve #479 "+
			"(double-send regression), got %d", opts.maxFullResends)
	}
}

// TestAwaitComposerReadyBestEffort_ReturnsTrueWhenComposerAppears verifies
// the new preflight barrier detects the Claude composer prompt appearing
// within the cap.
func TestAwaitComposerReadyBestEffort_ReturnsTrueWhenComposerAppears(t *testing.T) {
	// 3 empty polls, then composer.
	mock := &mockSendRetryTarget{
		panes: []string{"", "", "", "❯ ", "❯ "},
	}
	ok := awaitComposerReadyBestEffort(mock, 2*time.Second, 10*time.Millisecond)
	if !ok {
		t.Fatal("expected true when composer appears within cap")
	}
}

// TestAwaitComposerReadyBestEffort_CappedAtMaxWait verifies the preflight
// barrier respects the cap and does NOT block --no-wait indefinitely if
// Claude never gets ready (e.g. the session is broken).
func TestAwaitComposerReadyBestEffort_CappedAtMaxWait(t *testing.T) {
	panes := make([]string, 100)
	for i := range panes {
		panes[i] = "loading..."
	}
	mock := &mockSendRetryTarget{panes: panes}

	const maxWait = 300 * time.Millisecond
	start := time.Now()
	ok := awaitComposerReadyBestEffort(mock, maxWait, 25*time.Millisecond)
	elapsed := time.Since(start)

	if ok {
		t.Fatal("expected false when composer never appears")
	}
	if elapsed < maxWait || elapsed > maxWait+200*time.Millisecond {
		t.Fatalf("expected barrier to return at ~%v, got %v", maxWait, elapsed)
	}
}

// TestAwaitComposerReadyBestEffort_ImmediateReturnWhenAlreadyReady verifies
// that warm sessions pay near-zero latency for the preflight barrier.
func TestAwaitComposerReadyBestEffort_ImmediateReturnWhenAlreadyReady(t *testing.T) {
	mock := &mockSendRetryTarget{
		panes: []string{"❯ "}, // already ready on first poll
	}
	start := time.Now()
	ok := awaitComposerReadyBestEffort(mock, 2*time.Second, 50*time.Millisecond)
	elapsed := time.Since(start)

	if !ok {
		t.Fatal("expected true when composer visible on first poll")
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("expected near-zero latency on warm session, got %v", elapsed)
	}
}

// TestSendWithRetryTarget_NoWaitDoesNotResend guards the #479 contract
// (maxFullResends=-1 → never Ctrl+C + re-send, exactly one initial send) AND
// the post-#876 silent-drop contract. With waiting-only state and no
// evidence, verifyDelivery must error — note this is the same shape that
// noWaitSendOptions() now uses in production (see
// TestNoWaitSendOptions_EnablesVerifyDelivery for that contract).
func TestSendWithRetryTarget_NoWaitDoesNotResend(t *testing.T) {
	n := 12
	statuses := make([]string, n)
	panes := make([]string, n)
	for i := range statuses {
		statuses[i] = "waiting"
		panes[i] = ""
	}
	mock := &mockSendRetryTarget{
		statuses: statuses,
		panes:    panes,
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries:     n,
		checkDelay:     0,
		maxFullResends: -1, // disabled, as used by --no-wait
		verifyDelivery: true,
	})
	if err == nil {
		t.Fatal("issue #876: --no-wait shape with no evidence must error under verifyDelivery")
	}
	if !strings.Contains(err.Error(), "876") {
		t.Errorf("expected error to reference issue #876, got: %v", err)
	}
	// #479 regression guard: never Ctrl+C + resend on the --no-wait path.
	if got := atomic.LoadInt32(&mock.sendCtrlCCalls); got != 0 {
		t.Fatalf("expected 0 SendCtrlC calls (resend disabled), got %d", got)
	}
	if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
		t.Fatalf("expected 1 SendKeysAndEnter call (initial only), got %d", got)
	}
}

// TestExecuteDraft_SendsKeysWithoutEnter verifies --draft calls SendKeysChunked
// with the message and does not press Enter.
func TestExecuteDraft_SendsKeysWithoutEnter(t *testing.T) {
	mock := &mockDraftSender{}
	err := executeDraft(mock, "my draft message")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.calledWith != "my draft message" {
		t.Errorf("expected SendKeysChunked called with %q, got %q", "my draft message", mock.calledWith)
	}
}

func TestExecuteDraft_PropagatesError(t *testing.T) {
	mock := &mockDraftSender{err: fmt.Errorf("tmux send failed")}
	err := executeDraft(mock, "hello")
	if err == nil {
		t.Fatal("expected error from SendKeysChunked, got nil")
	}
	if !strings.Contains(err.Error(), "tmux send failed") {
		t.Errorf("unexpected error: %v", err)
	}
}

type mockDraftSender struct {
	calledWith string
	err        error
}

func (m *mockDraftSender) SendKeysChunked(keys string) error {
	m.calledWith = keys
	return m.err
}

// skipIfNoTmuxServer skips the test if tmux is not available or not running.
func skipIfNoTmuxServer(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	if err := exec.Command("tmux", "list-sessions").Run(); err != nil {
		t.Skip("tmux server not running")
	}
}

// TestSendWithRetry_DelayedInputHandler_Integration reproduces the bug where
// session send reports success but the message is silently dropped.
//
// The bug scenario: Claude Code renders the ❯ prompt (causing GetStatus to
// report "waiting") before its Ink-based TUI input handler is ready to accept
// keystrokes. waitForAgentReady returns, sendWithRetry sends keys, but the TUI
// discards them because it hasn't finished initializing.
//
// This test simulates that race by running a script that:
// 1. Immediately prints a ❯ prompt (so status detection sees "waiting")
// 2. Sleeps before starting to read input (simulating TUI init delay)
// 3. After the delay, reads a line and echoes it with a marker
func TestSendWithRetry_DelayedInputHandler_Integration(t *testing.T) {
	skipIfNoTmuxServer(t)
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv("AGENT_DECK_INTEGRATION_TESTS") == "" {
		t.Skip("skipping flaky tmux integration test (set AGENT_DECK_INTEGRATION_TESTS=1 to enable)")
	}

	sess := tmux.NewSession("send-test-delayed", "/tmp")

	// Script that simulates Claude's startup race condition.
	// Traps SIGINT so Ctrl+C doesn't kill it (like real Claude TUI).
	// The inner loop discards empty lines (simulating how Claude's Ink TUI
	// ignores empty Enter presses) and only accepts non-empty input.
	script := `bash -c '
		trap "" INT   # Ignore Ctrl+C (like Claude Ink TUI)

		# Phase 1: Show prompt before input handler is ready
		printf "❯ "

		# Phase 2: TUI init delay — drain all input that arrives
		sleep 2
		while read -t 0.1 -r _discard 2>/dev/null; do :; done

		# Phase 3: TUI ready — show fresh prompt, accept non-empty input only
		# (Claude ignores empty Enter presses at the prompt)
		while true; do
			printf "\n❯ "
			read -r line
			if [ -n "$line" ]; then
				echo "GOT: $line"
				break
			fi
		done
		sleep 2
	'`

	if err := sess.Start(script); err != nil {
		t.Fatalf("Failed to start session: %v", err)
	}
	defer func() { _ = sess.Kill() }()

	// Wait for the ❯ prompt to appear (simulates what waitForAgentReady sees)
	time.Sleep(500 * time.Millisecond)

	message := "DELAYED_HANDLER_TEST_MSG"
	_, err := executeSend(sess, "claude", message, false, defaultSendTuning())
	if err != nil {
		t.Fatalf("executeSend failed: %v", err)
	}

	// Wait for the script to process the re-sent message
	time.Sleep(3 * time.Second)

	content, err := sess.CapturePane()
	if err != nil {
		t.Fatalf("CapturePane failed: %v", err)
	}

	t.Logf("Pane content after send:\n%s", content)

	if !strings.Contains(content, "GOT: "+message) {
		t.Errorf("Message was sent but never delivered to the input handler.\n"+
			"sendWithRetry reported success but the message was lost during the TUI init window.\n"+
			"Pane content:\n%s", content)
	}
}

// Integration test coverage for Codex readiness: waitForAgentReady uses a
// concrete *tmux.Session so it cannot be unit tested with mocks here.
// See TestSend_CodexReadiness in internal/integration/send_reliability_test.go
// (Plan 02) for integration test coverage of Codex prompt gating.

// NOTE: Issue #616 is verified via:
//   - Mock-level tests above (deterministic, always run):
//     TestSendNoWait_ReEntersWhenComposerRendersLate,
//     TestSendWithRetryTarget_NoWait_BudgetSpansRealisticClaudeStartup,
//     TestAwaitComposerReadyBestEffort_*
//   - Live-boundary verification against a real Claude session (Phase 7
//     of the release process, scripted in .claude/release-tests.yaml).
//
// A bash-based integration simulator was attempted but bash `read` is not
// a faithful model of Claude's Ink TUI (no bracketed-paste handling, no
// Unicode line editing), so it produced false negatives unrelated to the
// fix. The existing TestSendWithRetry_DelayedInputHandler_Integration
// covers the non-no-wait path via sendWithRetry's full retry budget.

// TestWaitOutputRetrieval_StaleSessionID verifies that --wait correctly
// retrieves output even when the initially-loaded ClaudeSessionID is stale.
// This simulates the bug where inst.GetLastResponse() fails because the
// session ID stored in the DB doesn't match the actual JSONL file on disk.
func TestWaitOutputRetrieval_StaleSessionID(t *testing.T) {
	// Set up a temp Claude config dir with a JSONL file
	tmpDir := t.TempDir()
	projectPath := "/test/wait-project"
	encodedPath := session.ConvertToClaudeDirName(projectPath)

	projectsDir := filepath.Join(tmpDir, "projects", encodedPath)
	if err := os.MkdirAll(projectsDir, 0755); err != nil {
		t.Fatalf("failed to create projects dir: %v", err)
	}

	// Override config dir for test
	origConfigDir := os.Getenv("CLAUDE_CONFIG_DIR")
	os.Setenv("CLAUDE_CONFIG_DIR", tmpDir)
	defer os.Setenv("CLAUDE_CONFIG_DIR", origConfigDir)
	session.ClearUserConfigCache()
	defer session.ClearUserConfigCache()

	// Create the "real" session JSONL file (what Claude actually wrote to)
	realSessionID := "real-session-id-after-start"
	realJSONL := filepath.Join(projectsDir, realSessionID+".jsonl")
	jsonlContent := `{"type":"summary","sessionId":"` + realSessionID + `"}
{"message":{"role":"user","content":"hello"},"sessionId":"` + realSessionID + `","type":"user","timestamp":"2026-01-01T00:00:00Z"}
{"message":{"role":"assistant","content":[{"type":"text","text":"Hello! How can I help?"}]},"sessionId":"` + realSessionID + `","type":"assistant","timestamp":"2026-01-01T00:00:01Z"}`
	if err := os.WriteFile(realJSONL, []byte(jsonlContent), 0644); err != nil {
		t.Fatalf("failed to write JSONL: %v", err)
	}

	t.Run("stale session ID fails to find file", func(t *testing.T) {
		// Instance with stale session ID (doesn't match any JSONL file)
		inst := session.NewInstance("wait-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = "stale-old-session-id"

		_, err := inst.GetLastResponse()
		if err == nil {
			t.Fatal("expected error with stale session ID, got nil")
		}
	})

	t.Run("correct session ID finds file", func(t *testing.T) {
		// Instance with correct session ID
		inst := session.NewInstance("wait-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = realSessionID

		resp, err := inst.GetLastResponse()
		if err != nil {
			t.Fatalf("unexpected error with correct session ID: %v", err)
		}
		if resp.Content != "Hello! How can I help?" {
			t.Errorf("expected 'Hello! How can I help?', got %q", resp.Content)
		}
	})

	t.Run("refreshing session ID fixes retrieval", func(t *testing.T) {
		// Simulates the --wait fix: start with stale ID, then refresh
		inst := session.NewInstance("wait-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = "stale-old-session-id"

		// First attempt fails (stale ID)
		_, err := inst.GetLastResponse()
		if err == nil {
			t.Fatal("expected error with stale session ID")
		}

		// Simulate refreshing session ID (as the fix does from tmux env)
		inst.ClaudeSessionID = realSessionID
		inst.ClaudeDetectedAt = time.Now()

		// Second attempt succeeds with refreshed ID
		resp, err := inst.GetLastResponse()
		if err != nil {
			t.Fatalf("unexpected error after refresh: %v", err)
		}
		if resp.Content != "Hello! How can I help?" {
			t.Errorf("expected 'Hello! How can I help?', got %q", resp.Content)
		}
	})
}

// writeClaudeJSONL creates a JSONL file with a user message and an assistant response
// at the given timestamp. Returns the file path.
func writeClaudeJSONL(t *testing.T, projectsDir, sessionID, userMsg, assistantMsg, timestamp string) string {
	t.Helper()
	file := filepath.Join(projectsDir, sessionID+".jsonl")

	type message struct {
		Role    string      `json:"role"`
		Content interface{} `json:"content"`
	}
	type record struct {
		SessionID string   `json:"sessionId"`
		Type      string   `json:"type"`
		Message   *message `json:"message,omitempty"`
		Timestamp string   `json:"timestamp,omitempty"`
	}

	var lines []string

	// Summary line
	summaryBytes, _ := json.Marshal(record{SessionID: sessionID, Type: "summary"})
	lines = append(lines, string(summaryBytes))

	// User message
	userRec, _ := json.Marshal(record{
		SessionID: sessionID,
		Type:      "user",
		Message:   &message{Role: "user", Content: userMsg},
		Timestamp: timestamp,
	})
	lines = append(lines, string(userRec))

	// Assistant message (content as array of blocks, matching real Claude format)
	blocks := []map[string]string{{"type": "text", "text": assistantMsg}}
	assistantRec, _ := json.Marshal(record{
		SessionID: sessionID,
		Type:      "assistant",
		Message:   &message{Role: "assistant", Content: blocks},
		Timestamp: timestamp,
	})
	lines = append(lines, string(assistantRec))

	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")), 0644); err != nil {
		t.Fatalf("failed to write JSONL: %v", err)
	}
	return file
}

// setFastFreshOutputConfig overrides waitForFreshOutput timing for fast tests.
func setFastFreshOutputConfig(t *testing.T, timeout time.Duration) {
	t.Helper()
	freshOutputTestConfig = &freshOutputConfig{
		pollInterval: 50 * time.Millisecond,
		timeout:      timeout,
	}
	t.Cleanup(func() { freshOutputTestConfig = nil })
}

// TestWaitForFreshOutput_ReturnsNewResponse verifies that waitForFreshOutput
// polls until a response newer than sentAt appears in the JSONL file.
func TestWaitForFreshOutput_ReturnsNewResponse(t *testing.T) {
	tmpDir := t.TempDir()
	projectPath := "/test/fresh-output"
	encodedPath := session.ConvertToClaudeDirName(projectPath)
	projectsDir := filepath.Join(tmpDir, "projects", encodedPath)
	if err := os.MkdirAll(projectsDir, 0755); err != nil {
		t.Fatalf("failed to create projects dir: %v", err)
	}

	origConfigDir := os.Getenv("CLAUDE_CONFIG_DIR")
	os.Setenv("CLAUDE_CONFIG_DIR", tmpDir)
	t.Cleanup(func() {
		os.Setenv("CLAUDE_CONFIG_DIR", origConfigDir)
		session.ClearUserConfigCache()
	})
	session.ClearUserConfigCache()

	sessionID := "fresh-output-session-id"

	t.Run("stale response is skipped until fresh one appears", func(t *testing.T) {
		setFastFreshOutputConfig(t, 2*time.Second)

		// Write an OLD response (before sentAt)
		oldTimestamp := "2026-01-01T00:00:00Z"
		writeClaudeJSONL(t, projectsDir, sessionID, "old question", "old answer", oldTimestamp)

		inst := session.NewInstance("fresh-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = sessionID

		sentAt := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

		// In a goroutine, simulate Claude flushing a new response after a short delay
		go func() {
			time.Sleep(200 * time.Millisecond)
			newTimestamp := "2026-03-01T00:00:05Z"
			writeClaudeJSONL(t, projectsDir, sessionID, "new question", "new answer", newTimestamp)
		}()

		resp, err := waitForFreshOutput(inst, sentAt, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Content != "new answer" {
			t.Errorf("expected 'new answer', got %q", resp.Content)
		}
	})

	t.Run("returns stale response on timeout rather than failing", func(t *testing.T) {
		setFastFreshOutputConfig(t, 300*time.Millisecond)

		// Write a response that will always be older than sentAt
		oldTimestamp := "2026-01-01T00:00:00Z"
		writeClaudeJSONL(t, projectsDir, sessionID, "only question", "only answer", oldTimestamp)

		inst := session.NewInstance("timeout-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = sessionID

		// sentAt is well after the only response — freshness poll will time out
		sentAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

		resp, err := waitForFreshOutput(inst, sentAt, nil)
		if err != nil {
			t.Fatalf("should not error even on timeout, got: %v", err)
		}
		// Should still return the stale response rather than nil
		if resp.Content != "only answer" {
			t.Errorf("expected fallback to 'only answer', got %q", resp.Content)
		}
	})

	t.Run("immediately returns if response is already fresh", func(t *testing.T) {
		setFastFreshOutputConfig(t, 2*time.Second)

		freshTimestamp := "2026-06-01T12:00:00Z"
		writeClaudeJSONL(t, projectsDir, sessionID, "question", "instant answer", freshTimestamp)

		inst := session.NewInstance("instant-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = sessionID

		sentAt := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC) // 1 hour before response

		start := time.Now()
		resp, err := waitForFreshOutput(inst, sentAt, nil)
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Content != "instant answer" {
			t.Errorf("expected 'instant answer', got %q", resp.Content)
		}
		if elapsed > 500*time.Millisecond {
			t.Errorf("expected fast return for already-fresh response, took %v", elapsed)
		}
	})

	t.Run("same-second timestamp accepted via skew tolerance", func(t *testing.T) {
		setFastFreshOutputConfig(t, 2*time.Second)

		// Timestamp is exactly the same second as sentAt (second precision)
		writeClaudeJSONL(t, projectsDir, sessionID, "q", "same-second answer", "2026-04-01T10:00:00Z")

		inst := session.NewInstance("skew-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = sessionID

		// sentAt at the exact same second — the 250ms tolerance should accept it
		// because the timestamp (whole-second) is only 0ms "before" sentAt.
		sentAt := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)

		resp, err := waitForFreshOutput(inst, sentAt, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Content != "same-second answer" {
			t.Errorf("expected 'same-second answer', got %q", resp.Content)
		}
	})

	t.Run("response 1s before sentAt rejected with tighter tolerance", func(t *testing.T) {
		setFastFreshOutputConfig(t, 300*time.Millisecond)

		// Response timestamp is 1 second BEFORE sentAt — outside the 250ms tolerance
		writeClaudeJSONL(t, projectsDir, sessionID, "q", "old-ish answer", "2026-04-01T09:59:59Z")

		inst := session.NewInstance("tight-skew-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = sessionID

		sentAt := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)

		resp, err := waitForFreshOutput(inst, sentAt, nil)
		if err != nil {
			t.Fatalf("should not error even on timeout, got: %v", err)
		}
		// Falls through to timeout since 1s > 250ms tolerance, returns stale
		if resp.Content != "old-ish answer" {
			t.Errorf("expected fallback to 'old-ish answer', got %q", resp.Content)
		}
	})

	t.Run("non-claude tool skips freshness polling", func(t *testing.T) {
		setFastFreshOutputConfig(t, 2*time.Second)

		inst := session.NewInstance("codex-test", projectPath)
		inst.Tool = "codex"

		start := time.Now()
		resp, err := waitForFreshOutput(inst, time.Now(), nil)
		elapsed := time.Since(start)

		// Codex path goes straight to GetLastResponseBestEffort, no polling
		if elapsed > 500*time.Millisecond {
			t.Errorf("non-claude tool should skip polling, took %v", elapsed)
		}
		// Just verify no crash; response content depends on codex session state
		_ = resp
		_ = err
	})

	t.Run("unparseable timestamp falls through to timeout", func(t *testing.T) {
		setFastFreshOutputConfig(t, 300*time.Millisecond)

		// Write JSONL with a non-RFC3339 timestamp
		writeClaudeJSONL(t, projectsDir, sessionID, "q", "bad-ts answer", "not-a-timestamp")

		inst := session.NewInstance("bad-ts-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = sessionID

		sentAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

		resp, err := waitForFreshOutput(inst, sentAt, nil)
		if err != nil {
			t.Fatalf("should not error, got: %v", err)
		}
		// Falls through to timeout, returns last response
		if resp.Content != "bad-ts answer" {
			t.Errorf("expected 'bad-ts answer', got %q", resp.Content)
		}
	})
}

// TestSessionOutput_RefreshesSessionID verifies that the session ID refresh
// logic would correctly update a stale ClaudeSessionID before reading output.
func TestSessionOutput_RefreshesSessionID(t *testing.T) {
	tmpDir := t.TempDir()
	projectPath := "/test/output-refresh"
	encodedPath := session.ConvertToClaudeDirName(projectPath)
	projectsDir := filepath.Join(tmpDir, "projects", encodedPath)
	if err := os.MkdirAll(projectsDir, 0755); err != nil {
		t.Fatalf("failed to create projects dir: %v", err)
	}

	origConfigDir := os.Getenv("CLAUDE_CONFIG_DIR")
	os.Setenv("CLAUDE_CONFIG_DIR", tmpDir)
	t.Cleanup(func() {
		os.Setenv("CLAUDE_CONFIG_DIR", origConfigDir)
		session.ClearUserConfigCache()
	})
	session.ClearUserConfigCache()

	// Create the "real" current session JSONL
	realSessionID := "current-active-session"
	writeClaudeJSONL(t, projectsDir, realSessionID, "hello", "Hi there!", "2026-03-01T00:00:01Z")

	t.Run("stale ID fails then refreshed ID succeeds", func(t *testing.T) {
		inst := session.NewInstance("output-refresh-test", projectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = "stale-nonexistent-id"

		// Direct read with stale ID fails
		_, err := inst.GetLastResponse()
		if err == nil {
			t.Fatal("expected error with stale session ID, got nil")
		}

		// Simulate the refresh that handleSessionOutput now does
		inst.ClaudeSessionID = realSessionID
		inst.ClaudeDetectedAt = time.Now()

		resp, err := inst.GetLastResponseBestEffort()
		if err != nil {
			t.Fatalf("unexpected error after refresh: %v", err)
		}
		if resp.Content != "Hi there!" {
			t.Errorf("expected 'Hi there!', got %q", resp.Content)
		}
	})

	t.Run("best-effort returns graceful empty when disk scan cannot recover", func(t *testing.T) {
		// Isolate this subtest in its own empty config dir. The parent test seeds
		// the shared projects dir with a "Hi there!" transcript, which the #1237
		// disk-scan recovery in GetLastResponseBestEffort would correctly find.
		// To genuinely exercise the "disk scan CANNOT recover -> graceful empty"
		// path, point CLAUDE_CONFIG_DIR at a fresh tempdir with no JSONL files for
		// this project, so the disk scan has nothing to recover.
		isolatedDir := t.TempDir()
		isolatedProjectPath := "/test/output-disk-fallback-isolated"
		isolatedProjectsDir := filepath.Join(isolatedDir, "projects", session.ConvertToClaudeDirName(isolatedProjectPath))
		if err := os.MkdirAll(isolatedProjectsDir, 0755); err != nil {
			t.Fatalf("failed to create isolated projects dir: %v", err)
		}
		os.Setenv("CLAUDE_CONFIG_DIR", isolatedDir)
		session.ClearUserConfigCache()
		t.Cleanup(func() {
			os.Setenv("CLAUDE_CONFIG_DIR", tmpDir)
			session.ClearUserConfigCache()
		})

		inst := session.NewInstance("output-disk-fallback", isolatedProjectPath)
		inst.Tool = "claude"
		inst.ClaudeSessionID = "totally-bogus-id"

		resp, err := inst.GetLastResponseBestEffort()
		if err != nil {
			t.Fatalf("best-effort should not error for Claude, got: %v", err)
		}
		if resp.Content != "" {
			t.Errorf("expected empty graceful response, got %q", resp.Content)
		}
	})
}

// Issue #876 regression tests. Reported by @DOKoenegras (v1.7.71): when running
// `agent-deck session send` to sub-sessions in quick succession, prompts could
// be silently dropped — the CLI returned success but the inner agent never
// received the input. Root cause: sendWithRetryTarget exhausted its
// verification budget and fell through to `return nil` even when no evidence
// of delivery was ever observed. Fix: opt-in `verifyDelivery` flag tracks
// positive evidence and surfaces an error if none is seen.

func TestSendWithRetryTarget_VerifyDelivery_ErrorsWhenNoEvidenceOfReceipt(t *testing.T) {
	statuses := make([]string, 12)
	panes := make([]string, 12)
	for i := range statuses {
		statuses[i] = "waiting"
		panes[i] = ""
	}
	mock := &mockSendRetryTarget{statuses: statuses, panes: panes}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 12, checkDelay: 0, verifyDelivery: true,
	})
	if err == nil {
		t.Fatal("issue #876: expected delivery-verification error when " +
			"agent never showed evidence of receiving the message, got nil")
	}
	if !strings.Contains(err.Error(), "876") {
		t.Errorf("expected error to reference issue #876, got: %v", err)
	}
}

func TestSendWithRetryTarget_VerifyDelivery_AcceptsActiveStatus(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"active", "active"},
		panes:    []string{"", ""},
	}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 4, checkDelay: 0, verifyDelivery: true,
	})
	if err != nil {
		t.Fatalf("verifyDelivery must accept active-status as receipt evidence: %v", err)
	}
}

func TestSendWithRetryTarget_VerifyDelivery_AcceptsUnsentMarker(t *testing.T) {
	// The unsent-paste marker is receipt evidence (no #876 error), and since
	// #1413 the send counts as submitted once the marker clears by the final
	// post-budget check. A marker that never clears is typed_not_submitted.
	statuses := make([]string, 6)
	panes := make([]string, 7)
	for i := range statuses {
		statuses[i] = "waiting"
		panes[i] = "[Pasted text #1 +89 lines]"
	}
	panes[6] = "" // final post-budget check: paste accepted
	mock := &mockSendRetryTarget{statuses: statuses, panes: panes}
	delivery, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 6, checkDelay: 0, verifyDelivery: true,
	})
	if err != nil {
		t.Fatalf("verifyDelivery must accept unsent-prompt marker as receipt evidence: %v", err)
	}
	if delivery != deliverySubmitted {
		t.Fatalf("delivery: want %q, got %q", deliverySubmitted, delivery)
	}
}

func TestSendWithRetryTarget_VerifyDelivery_MessageInPaneIsReceiptNotSubmission(t *testing.T) {
	// If the message body itself shows up in the captured pane (e.g. behind a
	// non-Claude composer that doesn't render an "unsent paste" marker), that
	// is direct evidence the keystrokes were RECEIVED — so this must never be
	// reported as the #876 silent drop.
	//
	// Updated for issue #1793: it is not evidence the message was SUBMITTED,
	// so it is never `submitted`. Nor is it evidence of a failure: the body is
	// not sitting at a composer glyph, no menu is open, the pane is alive. The
	// honest verdict is `delivered` with confirmation unknown — exit 0,
	// submitted=false — and the CLI says so instead of "NOT delivered".
	statuses := make([]string, 6)
	panes := make([]string, 6)
	for i := range statuses {
		statuses[i] = "waiting"
		panes[i] = "DELIVERY_TOKEN_876 — verbatim message body in pane"
	}
	mock := &mockSendRetryTarget{statuses: statuses, panes: panes}
	delivery, err := sendWithRetryTarget(mock, "DELIVERY_TOKEN_876", false, sendRetryOptions{
		maxRetries: 6, checkDelay: 0, verifyDelivery: true,
	})
	if delivery == deliveryNoEvidence {
		t.Fatal("#876: a verbatim body in the pane is receipt evidence and must not be a silent drop")
	}
	if err != nil && strings.Contains(err.Error(), "dropped silently") {
		t.Fatalf("#876: must not report a silent drop when the body is visible: %v", err)
	}
	if delivery == deliverySubmitted {
		t.Fatal("issue #1793: a visible body is receipt, not submission")
	}
	if delivery != deliveryDelivered {
		t.Fatalf("delivery: want %q (received, submission unconfirmed), got %q", deliveryDelivered, delivery)
	}
	if err != nil {
		t.Fatalf("issue #1793: received-but-unconfirmed is not a failure without positive evidence: %v", err)
	}
}

func TestSendWithRetryTarget_VerifyDelivery_OffPreservesLegacyBestEffort(t *testing.T) {
	// Without verifyDelivery, the legacy best-effort contract is preserved:
	// the function returns nil even when no evidence is observed. This guards
	// the existing test surface from accidental contract drift.
	statuses := []string{"waiting", "waiting", "waiting", "waiting"}
	panes := []string{"", "", "", ""}
	mock := &mockSendRetryTarget{statuses: statuses, panes: panes}
	_, err := sendWithRetryTarget(mock, "hello", false, sendRetryOptions{
		maxRetries: 4, checkDelay: 0, // verifyDelivery omitted (= false)
	})
	if err != nil {
		t.Fatalf("legacy best-effort path must remain non-erroring without verifyDelivery: %v", err)
	}
}

func TestDefaultSendOptions_EnablesVerifyDelivery(t *testing.T) {
	// The CLI's default send path (sendWithRetry → defaultSendOptions) MUST
	// opt into delivery verification so callers of `agent-deck session send`
	// receive a strict success contract.
	opts := defaultSendOptions()
	if !opts.verifyDelivery {
		t.Fatal("issue #876: defaultSendOptions().verifyDelivery must be true " +
			"so the CLI surfaces silent drops as errors")
	}
	if opts.maxRetries < 30 {
		t.Errorf("defaultSendOptions().maxRetries unexpectedly small: %d", opts.maxRetries)
	}
}

func TestNoWaitSendOptions_EnablesVerifyDelivery(t *testing.T) {
	// `--no-wait` callers also need the strict contract — silent drops are
	// the entire reason the workaround in #876 exists.
	opts := noWaitSendOptions()
	if !opts.verifyDelivery {
		t.Fatal("issue #876: noWaitSendOptions().verifyDelivery must be true")
	}
}

// --- #2148 item 4b: `session send` gets #2079's truncation guard too -------
//
// Before this, only the launch/instance send path (Instance.
// sendMessageWhenReady) compared Claude's collapsed "[Pasted text #N +M
// lines]" marker against the message's hard line-break count before
// pressing Enter. `session send` (and its `--message-file` form, which most
// commonly carries a multi-line body) called SendKeysAndEnter directly and
// had no such guard: a paste truncated in transit would submit whatever
// fragment landed and report success.

func TestSendInitialKeysChecked_SingleLineMessageSendsUnchecked(t *testing.T) {
	mock := &mockSendRetryTarget{}
	if err := send.TypeAndSubmit(mock, "one line", send.ExpectedPasteMarkerLineBreaks("one line"), false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
		t.Fatalf("want 1 SendKeysAndEnter-family call, got %d", got)
	}
}

func TestSendInitialKeysChecked_WithholdsEnterOnTruncatedMarker(t *testing.T) {
	message := "line one\nline two\nline three"
	expected := send.ExpectedPasteMarkerLineBreaks(message)
	mock := &mockSendRetryTarget{panes: []string{"❯ [Pasted text #1 +1 lines]\n"}}
	err := send.TypeAndSubmit(mock, message, expected, false)
	if err == nil || !strings.Contains(err.Error(), "prompt truncated in transit") {
		t.Fatalf("want a truncation error, got %v", err)
	}
}

func TestSendInitialKeysChecked_IntactMarkerSendsCleanly(t *testing.T) {
	message := "line one\nline two\nline three"
	expected := send.ExpectedPasteMarkerLineBreaks(message)
	mock := &mockSendRetryTarget{panes: []string{"❯ [Pasted text #1 +2 lines]\n"}}
	if err := send.TypeAndSubmit(mock, message, expected, false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestExecuteSend_MultilineMessageRefusedOnTruncatedPasteMarker is the
// end-to-end regression: a Claude `session send` (as `--message-file` would
// produce) with a multi-line body must be refused, not silently submitted,
// when the composer's collapsed marker declares fewer hard breaks than the
// message has. Before wiring expectedPasteBreaks into executeSend, this send
// went through unchecked and reported deliverySubmitted on a fragment.
func TestExecuteSend_MultilineMessageRefusedOnTruncatedPasteMarker(t *testing.T) {
	mock := &mockSendRetryTarget{
		statuses: []string{"waiting"},
		panes: []string{
			claudeComposer(""),              // guard: composer empty, not busy
			claudeComposer(""),              // input gate: before the paste
			"❯ [Pasted text #1 +1 lines]\n", // post-send: truncated marker (message has 2 breaks)
		},
	}
	tun := testGuardTuning(sendRetryOptions{maxRetries: 5, checkDelay: 0, verifyDelivery: true})
	res, err := executeSend(mock, "claude", "line one\nline two\nline three", false, tun)
	if err == nil || !strings.Contains(err.Error(), "prompt truncated in transit") {
		t.Fatalf("want a truncation error, got %v (res=%+v)", err, res)
	}
	// The fragment was typed and Enter withheld; it stays in the input box
	// (agent-deck never deletes) and the report says so (it used to be
	// send_failed, "not sent", with the text left behind unmentioned).
	if res.delivery != deliveryTypedNotSubmitted || res.jsonFields()["composer_residue"] != composerResidueLeft {
		t.Fatalf("delivery: want %q with composer_residue left, got %q (%v)", deliveryTypedNotSubmitted, res.delivery, res.jsonFields())
	}
	if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 0 {
		t.Fatalf("Enter must be withheld on a truncated paste, got %d SendEnter calls", got)
	}
}
