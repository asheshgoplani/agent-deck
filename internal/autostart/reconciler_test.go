package autostart

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeProvider struct {
	mu       sync.Mutex
	sessions map[string]SessionInfo
	calls    int
	err      error
}

func (f *fakeProvider) ListLocalSessions(_ context.Context) (map[string]SessionInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	cp := make(map[string]SessionInfo, len(f.sessions))
	for k, v := range f.sessions {
		cp[k] = v
	}
	return cp, nil
}

type fakeStarter struct {
	mu    sync.Mutex
	calls []string
	fn    func(id string) (StartOutcome, error)
}

func (f *fakeStarter) StartSession(_ context.Context, id string) (StartOutcome, error) {
	f.mu.Lock()
	f.calls = append(f.calls, id)
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(id)
	}
	return StartOutcomeStarted, nil
}

func TestReconcilerOncePerBootAndReboot(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	now := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	boot := "boot-1"

	provider := &fakeProvider{
		sessions: map[string]SessionInfo{
			"s1": {ID: "s1", Title: "pm", Status: "idle"},
			"s2": {ID: "s2", Title: "alive", Status: "running", Exists: true},
			"s3": {ID: "s3", Title: "unselected", Status: "idle"},
		},
	}
	starter := &fakeStarter{}

	if _, err := store.Enable("pm", provider.sessions); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable("alive", provider.sessions); err != nil {
		t.Fatal(err)
	}

	rec := &Reconciler{
		Store:         store,
		Provider:      provider,
		Starter:       starter,
		BootID:        func() (string, error) { return boot, nil },
		Now:           func() time.Time { return now },
		RetryInterval: 60 * time.Second,
		MaxAttempts:   3,
		StartTimeout:  5 * time.Second,
	}

	// Pass 1: starts s1, marks s2 already running, ignores s3.
	res, err := rec.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce #1 failed: %v", err)
	}
	if res.Started != 1 || res.AlreadyRunning != 1 || res.Failed != 0 {
		t.Fatalf("unexpected pass #1 result: %+v", res)
	}
	if len(starter.calls) != 1 || starter.calls[0] != "s1" {
		t.Fatalf("starter calls = %v, want [s1]", starter.calls)
	}

	// User stops s1 during the same boot: next pass must NOT restart it and must
	// not even query ListLocalSessions because nothing is pending.
	provider.sessions["s1"] = SessionInfo{ID: "s1", Title: "pm", Status: "stopped", DeliberatelyStopped: true}
	callsBefore := provider.calls
	res2, err := rec.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce #2 failed: %v", err)
	}
	if res2.Started != 0 || provider.calls != callsBefore {
		t.Fatalf("expected no work on steady-state pass; res=%+v providerCalls=%d->%d", res2, callsBefore, provider.calls)
	}

	// Simulate reboot: s1 was stopped deliberately so it MUST stay stopped across
	// reboot; s2 was running before reboot (status=error/idle, not deliberately
	// stopped) so it starts again.
	boot = "boot-2"
	provider.sessions["s2"] = SessionInfo{ID: "s2", Title: "alive", Status: "error"}
	res3, err := rec.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce after reboot failed: %v", err)
	}
	if res3.Started != 1 || res3.Skipped != 1 {
		t.Fatalf("expected s2 started and deliberately-stopped s1 skipped after reboot, got %+v", res3)
	}

	// Once the user starts s1 again (clearing DeliberatelyStopped) and another
	// reboot occurs, s1 becomes eligible for autostart again.
	boot = "boot-3"
	provider.sessions["s1"] = SessionInfo{ID: "s1", Title: "pm", Status: "error", DeliberatelyStopped: false}
	res4, err := rec.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce after user re-start and reboot failed: %v", err)
	}
	if res4.Started != 2 {
		t.Fatalf("expected both s1 and s2 started after re-start + reboot, got %+v", res4)
	}
}

func TestReconcilerObservesLiveSessionDuringBackoff(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	now := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)

	provider := &fakeProvider{
		sessions: map[string]SessionInfo{
			"s1": {ID: "s1", Title: "flaky", Status: "idle"},
		},
	}
	if _, err := store.Enable("flaky", provider.sessions); err != nil {
		t.Fatal(err)
	}

	starter := &fakeStarter{
		fn: func(string) (StartOutcome, error) {
			return StartOutcomeFailed, errors.New("boot race")
		},
	}

	rec := &Reconciler{
		Store:         store,
		Provider:      provider,
		Starter:       starter,
		BootID:        func() (string, error) { return "boot-1", nil },
		Now:           func() time.Time { return now },
		RetryInterval: 60 * time.Second,
		MaxAttempts:   3,
	}

	// Attempt 1 fails at t=0.
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.Failed != 1 {
		t.Fatalf("attempt 1: res=%+v err=%v", res, err)
	}

	// User starts the session manually at t=10s; pass at t=15s (still inside 60s
	// backoff) MUST observe Exists=true and mark the token handled.
	now = now.Add(15 * time.Second)
	provider.sessions["s1"] = SessionInfo{ID: "s1", Title: "flaky", Status: "running", Exists: true}
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.AlreadyRunning != 1 {
		t.Fatalf("live observation during backoff: res=%+v err=%v", res, err)
	}

	// User stops the session at t=30s; pass at t=90s (past backoff) must NOT
	// restart it because the token is already handled for this boot.
	now = now.Add(75 * time.Second)
	provider.sessions["s1"] = SessionInfo{ID: "s1", Title: "flaky", Status: "idle", Exists: false}
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.Started != 0 || len(starter.calls) != 1 {
		t.Fatalf("after manual start+stop: res=%+v calls=%v err=%v", res, starter.calls, err)
	}
}

func TestReconcilerRetriesBackoffAndToggleReset(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	now := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)

	provider := &fakeProvider{
		sessions: map[string]SessionInfo{
			"s1": {ID: "s1", Title: "flaky", Status: "idle"},
		},
	}
	if _, err := store.Enable("flaky", provider.sessions); err != nil {
		t.Fatal(err)
	}

	failStart := true
	starter := &fakeStarter{
		fn: func(string) (StartOutcome, error) {
			if failStart {
				return StartOutcomeFailed, errors.New("tmux boom")
			}
			return StartOutcomeStarted, nil
		},
	}

	rec := &Reconciler{
		Store:         store,
		Provider:      provider,
		Starter:       starter,
		BootID:        func() (string, error) { return "boot-1", nil },
		Now:           func() time.Time { return now },
		RetryInterval: 60 * time.Second,
		MaxAttempts:   3,
		StartTimeout:  5 * time.Second,
	}

	// Attempt 1 fails (retryable).
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.Failed != 1 || res.Retryable != 1 {
		t.Fatalf("attempt 1: res=%+v err=%v", res, err)
	}

	// Within retry backoff (30s < 60s): skipped, no second call.
	now = now.Add(30 * time.Second)
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.Skipped != 1 || res.Retryable != 1 || len(starter.calls) != 1 {
		t.Fatalf("backoff check: res=%+v calls=%v err=%v", res, starter.calls, err)
	}

	// Attempt 2 and 3 fail, reaching maxAttempts.
	now = now.Add(60 * time.Second)
	if _, err := rec.ReconcileOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(60 * time.Second)
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.RetryExhausted != 1 || res.Retryable != 0 {
		t.Fatalf("attempt 3: res=%+v err=%v", res, err)
	}

	// Attempt 4 does NOT run even after backoff passes.
	now = now.Add(5 * time.Minute)
	failStart = false
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.Started != 0 || res.RetryExhausted != 1 || len(starter.calls) != 3 {
		t.Fatalf("after limit: res=%+v calls=%v err=%v", res, starter.calls, err)
	}

	// Toggling off then on grants a fresh token and starts cleanly.
	if _, err := store.Disable("flaky", provider.sessions); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable("flaky", provider.sessions); err != nil {
		t.Fatal(err)
	}
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.Started != 1 {
		t.Fatalf("after toggle reset: res=%+v err=%v", res, err)
	}
}

func TestReconcilerQueuedAndSpawnedUnsavedOutcomes(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	sessions := map[string]SessionInfo{
		"s-queued":  {ID: "s-queued", Title: "capped", Status: "idle"},
		"s-unsaved": {ID: "s-unsaved", Title: "unsaved", Status: "idle"},
	}
	for _, id := range []string{"s-queued", "s-unsaved"} {
		if _, err := store.Enable(id, sessions); err != nil {
			t.Fatal(err)
		}
	}

	provider := &fakeProvider{sessions: sessions}
	starter := &fakeStarter{
		fn: func(id string) (StartOutcome, error) {
			if id == "s-queued" {
				return StartOutcomeQueued, nil
			}
			return StartOutcomeSpawnedUnsaved, errors.New("failed to save session state: disk full")
		},
	}

	rec := &Reconciler{
		Store:    store,
		Provider: provider,
		Starter:  starter,
		BootID:   func() (string, error) { return "boot-1", nil },
	}
	res, err := rec.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce failed: %v", err)
	}
	if res.Queued != 1 || res.Failed != 1 || res.Started != 0 {
		t.Fatalf("unexpected outcome counts: %+v", res)
	}

	ledger, err := store.ReadLedger()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := store.ReadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Handled[reg["s-queued"].Token] {
		t.Fatal("queued session must NOT be marked handled")
	}
	if _, hasAttempt := ledger.Attempts[reg["s-queued"].Token]; hasAttempt {
		t.Fatal("queued session must NOT consume a retry attempt")
	}
	if !ledger.Handled[reg["s-unsaved"].Token] {
		t.Fatal("confirmed spawn with save error MUST be marked handled to prevent double-start")
	}
}

func TestReconcilerSkipsArchivedQueuedMissingAndConcurrentDisable(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	sessions := map[string]SessionInfo{
		"s-arch":   {ID: "s-arch", Title: "arch", Status: "idle"},
		"s-queued": {ID: "s-queued", Title: "queued", Status: "queued", Queued: true},
		"s-race":   {ID: "s-race", Title: "race", Status: "idle"},
	}
	for _, id := range []string{"s-arch", "s-queued", "s-race"} {
		if _, err := store.Enable(id, sessions); err != nil {
			t.Fatal(err)
		}
	}
	sessions["s-arch"] = SessionInfo{ID: "s-arch", Title: "arch", Status: "stopped", Archived: true}

	provider := &raceProvider{
		sessions: sessions,
		onList: func() {
			_, _ = store.Disable("s-race", sessions)
		},
	}
	starter := &fakeStarter{}

	rec := &Reconciler{
		Store:    store,
		Provider: provider,
		Starter:  starter,
		BootID:   func() (string, error) { return "boot-1", nil },
	}
	res, err := rec.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce failed: %v", err)
	}
	if res.Started != 0 || len(starter.calls) != 0 || res.Skipped != 3 {
		t.Fatalf("expected all 3 skipped, got res=%+v calls=%v", res, starter.calls)
	}
}

func TestReconcilerSerializesConcurrentCalls(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	sessions := map[string]SessionInfo{
		"s1": {ID: "s1", Title: "solo", Status: "idle"},
	}
	if _, err := store.Enable("solo", sessions); err != nil {
		t.Fatal(err)
	}

	var starts atomic.Int32
	provider := &fakeProvider{sessions: sessions}
	starter := &fakeStarter{
		fn: func(string) (StartOutcome, error) {
			starts.Add(1)
			time.Sleep(40 * time.Millisecond)
			return StartOutcomeStarted, nil
		},
	}

	rec := &Reconciler{
		Store:    store,
		Provider: provider,
		Starter:  starter,
		BootID:   func() (string, error) { return "boot-1", nil },
	}

	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := rec.ReconcileOnce(context.Background()); err != nil {
				t.Errorf("concurrent ReconcileOnce error: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := starts.Load(); got != 1 {
		t.Fatalf("concurrent passes started session %d times, want 1", got)
	}
}

func TestRunBootPassExitsWhenDoneOrExhausted(t *testing.T) {
	var rounds atomic.Int32
	err := RunBootPass(context.Background(), 5*time.Millisecond, 3, nil, func(context.Context) (bool, error) {
		n := rounds.Add(1)
		return n < 2, nil
	})
	if err != nil {
		t.Fatalf("RunBootPass failed: %v", err)
	}
	if got := rounds.Load(); got != 2 {
		t.Fatalf("rounds = %d, want 2", got)
	}
}

func TestRunBootPassRetriesScanErrorsAndPropagatesFinalFailure(t *testing.T) {
	var rounds atomic.Int32
	boom := errors.New("storage busy")
	err := RunBootPass(context.Background(), 5*time.Millisecond, 3, nil, func(context.Context) (bool, error) {
		rounds.Add(1)
		return false, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("RunBootPass err = %v, want %v", err, boom)
	}
	if got := rounds.Load(); got != 3 {
		t.Fatalf("rounds = %d, want 3 retries on scan errors", got)
	}
}

func TestReconcilerLockWaitHonorsContextCancel(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	held := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = store.WithReconcileLock(context.Background(), func() error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	rec := &Reconciler{
		Store:    store,
		Provider: &fakeProvider{},
		Starter:  &fakeStarter{},
		BootID:   func() (string, error) { return "boot-1", nil },
	}
	_, err := rec.ReconcileOnce(ctx)
	close(release)
	<-done
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ReconcileOnce err = %v, want context.DeadlineExceeded", err)
	}
}

type refreshStopProvider struct {
	initial    map[string]SessionInfo
	fresh      map[string]SessionInfo
	onRefresh  func()
	refreshErr error
}

func (p *refreshStopProvider) ListLocalSessions(_ context.Context) (map[string]SessionInfo, error) {
	return p.initial, nil
}

func (p *refreshStopProvider) RefreshSession(_ context.Context, id string) (SessionInfo, bool, error) {
	s, ok := p.fresh[id]
	if p.onRefresh != nil {
		p.onRefresh()
	}
	return s, ok, p.refreshErr
}

func TestReconcilerRetriesUnstableRefresh(t *testing.T) {
	store := NewStore(t.TempDir())
	sessions := map[string]SessionInfo{"s1": {ID: "s1", Status: "idle"}}
	entry, err := store.Enable("s1", sessions)
	if err != nil {
		t.Fatal(err)
	}
	provider := &refreshStopProvider{
		initial:    sessions,
		refreshErr: ErrSessionUnstable,
	}
	starter := &fakeStarter{}
	rec := &Reconciler{
		Store:    store,
		Provider: provider,
		Starter:  starter,
		BootID:   func() (string, error) { return "boot", nil },
	}
	res, err := rec.ReconcileOnce(context.Background())
	if err != nil || res.Retryable != 1 || res.Skipped != 1 || len(starter.calls) != 0 {
		t.Fatalf("unstable refresh: res=%+v calls=%v err=%v", res, starter.calls, err)
	}
	ledger, err := store.ReadLedger()
	if err != nil || ledger.Handled[entry.Token] || ledger.Attempts[entry.Token].Count != 0 {
		t.Fatalf("unstable refresh consumed attempt: ledger=%+v err=%v", ledger, err)
	}

	provider.refreshErr = nil
	provider.fresh = map[string]SessionInfo{"s1": {ID: "s1", Exists: true}}
	res, err = rec.ReconcileOnce(context.Background())
	if err != nil || res.AlreadyRunning != 1 || len(starter.calls) != 0 {
		t.Fatalf("live refresh: res=%+v calls=%v err=%v", res, starter.calls, err)
	}
	ledger, err = store.ReadLedger()
	if err != nil || !ledger.Handled[entry.Token] {
		t.Fatalf("live session not handled: ledger=%+v err=%v", ledger, err)
	}
}

// (b) Change policy after the initial token check, while refresh is returning.
func TestReconcilerRechecksTokenAfterRefresh(t *testing.T) {
	for _, mode := range []string{"disable", "replace", "unchanged"} {
		t.Run(mode, func(t *testing.T) {
			store := NewStore(t.TempDir())
			sessions := map[string]SessionInfo{
				"s1": {ID: "s1", Title: "desk", Status: "idle"},
			}
			original, err := store.Enable("s1", sessions)
			if err != nil {
				t.Fatal(err)
			}
			refreshed := false
			provider := &refreshStopProvider{
				initial: sessions,
				fresh:   sessions,
				onRefresh: func() {
					refreshed = true
					if mode == "unchanged" {
						return
					}
					if _, err := store.Disable("s1", sessions); err != nil {
						t.Fatal(err)
					}
					if mode == "replace" {
						replacement, err := store.Enable("s1", sessions)
						if err != nil || replacement.Token == original.Token {
							t.Fatalf("replacement=%+v err=%v", replacement, err)
						}
					}
				},
			}
			starter := &fakeStarter{
				fn: func(string) (StartOutcome, error) {
					err := withFileLock(store.RegistryLockPath(), true, func() error {
						ledger, err := store.ReadLedger()
						if err != nil {
							return err
						}
						if !ledger.Handled[original.Token] || ledger.Attempts[original.Token].Count != 1 {
							t.Fatalf("missing reservation at start: %+v", ledger)
						}
						return nil
					})
					if err != nil {
						t.Fatalf("registry lock unavailable during start: %v", err)
					}
					if _, err := store.Disable("s1", sessions); err != nil {
						t.Fatal(err)
					}
					return StartOutcomeStarted, nil
				},
			}
			rec := &Reconciler{
				Store:    store,
				Provider: provider,
				Starter:  starter,
				BootID:   func() (string, error) { return "boot", nil },
			}
			res, err := rec.ReconcileOnce(context.Background())
			if err != nil || !refreshed {
				t.Fatalf("refreshed=%v err=%v", refreshed, err)
			}
			if mode == "unchanged" {
				if res.Started != 1 || len(starter.calls) != 1 {
					t.Fatalf("unchanged policy: %+v", res)
				}
			} else if res.Skipped != 1 || len(starter.calls) != 0 {
				t.Fatalf("obsolete token started: %+v calls=%v", res, starter.calls)
			}
		})
	}
}

// (i) Panic at the spawn boundary to model process loss before the starter
// returns. The next pass reads only the ledger that existed at that point.
func TestAutostartReservationSurvivesInterruptedStart(t *testing.T) {
	store := NewStore(t.TempDir())
	sessions := map[string]SessionInfo{
		"s1": {ID: "s1", Title: "desk", Status: "idle"},
	}
	entry, err := store.Enable("s1", sessions)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	crash := errors.New("simulated process loss")
	starter := &fakeStarter{
		fn: func(string) (StartOutcome, error) {
			ledger, err := store.ReadLedger()
			if err != nil || !ledger.Handled[entry.Token] {
				t.Fatalf("missing durable intent at spawn: ledger=%+v err=%v", ledger, err)
			}
			panic(crash)
		},
	}
	rec := &Reconciler{
		Store:    store,
		Provider: &fakeProvider{sessions: sessions},
		Starter:  starter,
		BootID:   func() (string, error) { return "boot", nil },
		Now:      func() time.Time { return now },
	}
	func() {
		defer func() {
			if got := recover(); got != crash {
				t.Fatalf("unexpected interruption: %v", got)
			}
		}()
		_, _ = rec.ReconcileOnce(context.Background())
	}()

	now = now.Add(time.Hour)
	rec.Store = NewStore(store.Dir())
	starter.fn = nil
	res, err := rec.ReconcileOnce(context.Background())
	if err != nil || res.Started != 0 || len(starter.calls) != 1 {
		t.Fatalf("repeated interrupted start: res=%+v calls=%v err=%v", res, starter.calls, err)
	}

	if _, err := store.Disable("s1", sessions); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable("s1", sessions); err != nil {
		t.Fatal(err)
	}
	starter.fn = func(string) (StartOutcome, error) {
		return StartOutcomeUncertain, errors.New("child response lost")
	}
	res, err = rec.ReconcileOnce(context.Background())
	if err != nil || res.Failed != 1 || res.Retryable != 0 {
		t.Fatalf("uncertain outcome: res=%+v err=%v", res, err)
	}
	now = now.Add(time.Hour)
	starter.fn = nil
	res, err = rec.ReconcileOnce(context.Background())
	if err != nil || res.Started != 0 || len(starter.calls) != 2 {
		t.Fatalf("uncertain start repeated: res=%+v calls=%v err=%v", res, starter.calls, err)
	}
}

// (k) Foreign-server absence suppresses local spawn at either observation.
func TestReconcilerSkipsForeignServerEvenWhenIdle(t *testing.T) {
	for _, stage := range []string{"list", "refresh"} {
		t.Run(stage, func(t *testing.T) {
			store := NewStore(t.TempDir())
			local := SessionInfo{ID: "s1", Title: "desk", Status: "idle"}
			foreign := local
			foreign.ForeignServer = true
			initial := map[string]SessionInfo{"s1": local}
			fresh := map[string]SessionInfo{"s1": local}
			if stage == "list" {
				initial["s1"] = foreign
			} else {
				fresh["s1"] = foreign
			}
			if _, err := store.Enable("s1", initial); err != nil {
				t.Fatal(err)
			}
			starter := &fakeStarter{}
			rec := &Reconciler{
				Store:    store,
				Provider: &refreshStopProvider{initial: initial, fresh: fresh},
				Starter:  starter,
				BootID:   func() (string, error) { return "boot", nil },
			}
			res, err := rec.ReconcileOnce(context.Background())
			if err != nil || res.Skipped != 1 || len(starter.calls) != 0 {
				t.Fatalf("foreign session started: res=%+v calls=%v err=%v", res, starter.calls, err)
			}
		})
	}
}

// (m) Reject a provider resolving a deleted ID to a different session whose
// title happens to equal the selected ID.
func TestReconcilerRejectsTitleFallbackDuringRefresh(t *testing.T) {
	store := NewStore(t.TempDir())
	initial := map[string]SessionInfo{
		"selected-id": {ID: "selected-id", Title: "original", Status: "idle"},
	}
	if _, err := store.Enable("selected-id", initial); err != nil {
		t.Fatal(err)
	}
	provider := &refreshStopProvider{
		initial: initial,
		fresh: map[string]SessionInfo{
			"selected-id": {ID: "other-id", Title: "selected-id", Status: "idle"},
		},
	}
	starter := &fakeStarter{}
	rec := &Reconciler{
		Store:    store,
		Provider: provider,
		Starter:  starter,
		BootID:   func() (string, error) { return "boot", nil },
	}
	res, err := rec.ReconcileOnce(context.Background())
	if err != nil || res.Skipped != 1 || len(starter.calls) != 0 {
		t.Fatalf("title fallback accepted: res=%+v calls=%v err=%v", res, starter.calls, err)
	}
}

func TestReconcilerRechecksDeliberateStopBeforeSpawn(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	initial := map[string]SessionInfo{
		"s1": {ID: "s1", Title: "pm", Status: "idle"},
	}
	if _, err := store.Enable("pm", initial); err != nil {
		t.Fatal(err)
	}
	provider := &refreshStopProvider{
		initial: initial,
		fresh: map[string]SessionInfo{
			"s1": {ID: "s1", Title: "pm", Status: "stopped", DeliberatelyStopped: true},
		},
	}
	starter := &fakeStarter{}
	rec := &Reconciler{
		Store:    store,
		Provider: provider,
		Starter:  starter,
		BootID:   func() (string, error) { return "boot-1", nil },
	}
	res, err := rec.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce failed: %v", err)
	}
	if res.Started != 0 || res.Skipped != 1 || len(starter.calls) != 0 {
		t.Fatalf("expected stop observed on pre-spawn refresh; res=%+v calls=%v", res, starter.calls)
	}
}

type raceProvider struct {
	sessions map[string]SessionInfo
	onList   func()
}

func (r *raceProvider) ListLocalSessions(_ context.Context) (map[string]SessionInfo, error) {
	if r.onList != nil {
		r.onList()
	}
	return r.sessions, nil
}

func TestRunLoopSingleInstanceAndCleanStop(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "daemon.lock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	entered := make(chan struct{})
	var ticks atomic.Int32

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunLoop(ctx, lockPath, 10*time.Millisecond, nil, func(_ context.Context) error {
			if ticks.Add(1) == 1 {
				close(entered)
			}
			return nil
		})
	}()

	<-entered

	err := RunLoop(context.Background(), lockPath, 10*time.Millisecond, nil, func(_ context.Context) error {
		return nil
	})
	if !errors.Is(err, ErrLockBusy) {
		t.Fatalf("second RunLoop err = %v, want ErrLockBusy", err)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("first RunLoop returned error on cancel: %v", err)
	}
}

func TestReconcilerSkipsAuthHeldAndReportsRemedy(t *testing.T) {
	remedy := "the agent exited because it could not authenticate — run /login, then press R to restart."
	for _, stage := range []string{"list", "refresh"} {
		t.Run(stage, func(t *testing.T) {
			store := NewStore(t.TempDir())
			plain := SessionInfo{ID: "s1", Title: "claude-desk", Status: "error"}
			held := plain
			held.AuthHeld = true
			held.AuthRemedy = remedy
			initial := map[string]SessionInfo{"s1": plain}
			fresh := map[string]SessionInfo{"s1": plain}
			if stage == "list" {
				initial["s1"] = held
			} else {
				fresh["s1"] = held
			}
			entry, err := store.Enable("s1", initial)
			if err != nil {
				t.Fatal(err)
			}
			starter := &fakeStarter{}
			rec := &Reconciler{
				Store:    store,
				Provider: &refreshStopProvider{initial: initial, fresh: fresh},
				Starter:  starter,
				BootID:   func() (string, error) { return "boot-auth", nil },
			}
			res, err := rec.ReconcileOnce(context.Background())
			if err != nil {
				t.Fatalf("ReconcileOnce: %v", err)
			}
			if res.AuthHeld != 1 || res.Skipped != 1 || res.Started != 0 || res.Retryable != 0 || len(starter.calls) != 0 {
				t.Fatalf("auth-held session not skipped cleanly: res=%+v calls=%v", res, starter.calls)
			}
			if len(res.AuthHoldNotes) != 1 || !strings.Contains(res.AuthHoldNotes[0], "claude-desk") || !strings.Contains(res.AuthHoldNotes[0], "/login") {
				t.Fatalf("unexpected AuthHoldNotes: %v", res.AuthHoldNotes)
			}
			ledger, err := store.ReadLedger()
			if err != nil {
				t.Fatal(err)
			}
			if ledger.Handled[entry.Token] {
				t.Fatal("auth-held session must not be marked handled in boot ledger")
			}
		})
	}
}

func TestReconcilerRetriesImmediatelyWhenClockStepsBackwards(t *testing.T) {
	store := NewStore(t.TempDir())
	sessions := map[string]SessionInfo{
		"s1": {ID: "s1", Title: "desk", Status: "error"},
	}
	if _, err := store.Enable("s1", sessions); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	attempts := 0
	starter := &fakeStarter{
		fn: func(string) (StartOutcome, error) {
			attempts++
			if attempts == 1 {
				return StartOutcomeFailed, errors.New("transient failure")
			}
			return StartOutcomeStarted, nil
		},
	}
	rec := &Reconciler{
		Store:         store,
		Provider:      &fakeProvider{sessions: sessions},
		Starter:       starter,
		BootID:        func() (string, error) { return "boot-clock", nil },
		Now:           func() time.Time { return now },
		RetryInterval: 5 * time.Minute,
		MaxAttempts:   3,
	}

	res1, err := rec.ReconcileOnce(context.Background())
	if err != nil || res1.Failed != 1 || res1.Retryable != 1 {
		t.Fatalf("first pass: res=%+v err=%v", res1, err)
	}

	// Simulate NTP stepping the wall clock backwards after the failed attempt.
	now = now.Add(-10 * time.Minute)
	res2, err := rec.ReconcileOnce(context.Background())
	if err != nil || res2.Started != 1 || len(starter.calls) != 2 {
		t.Fatalf("expected immediate retry after backwards clock step: res=%+v calls=%v err=%v", res2, starter.calls, err)
	}
}

type perSessionRefreshErrProvider struct {
	sessions map[string]SessionInfo
	failID   string
	err      error
}

func (p *perSessionRefreshErrProvider) ListLocalSessions(_ context.Context) (map[string]SessionInfo, error) {
	return p.sessions, nil
}

func (p *perSessionRefreshErrProvider) RefreshSession(_ context.Context, id string) (SessionInfo, bool, error) {
	if id == p.failID {
		return SessionInfo{}, false, p.err
	}
	s, ok := p.sessions[id]
	return s, ok, nil
}

func TestReconcilerContinuesAfterPerSessionRefreshError(t *testing.T) {
	store := NewStore(t.TempDir())
	sessions := map[string]SessionInfo{
		"a": {ID: "a", Title: "alpha", Status: "error"},
		"b": {ID: "b", Title: "beta", Status: "error"},
	}
	if _, err := store.Enable("a", sessions); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable("b", sessions); err != nil {
		t.Fatal(err)
	}
	starter := &fakeStarter{}
	rec := &Reconciler{
		Store: store,
		Provider: &perSessionRefreshErrProvider{
			sessions: sessions,
			failID:   "a",
			err:      errors.New("probe timeout"),
		},
		Starter: starter,
		BootID:  func() (string, error) { return "boot-refresh-err", nil },
	}
	res, err := rec.ReconcileOnce(context.Background())
	if err == nil {
		t.Fatal("expected refresh error to be returned")
	}
	if res.Started != 1 || res.Skipped != 1 || res.Retryable != 1 {
		t.Fatalf("expected healthy sibling to start while failed refresh stays retryable: res=%+v", res)
	}
	if len(starter.calls) != 1 || starter.calls[0] != "b" {
		t.Fatalf("starter.calls = %v, want [b]", starter.calls)
	}
}
