package autostart

import (
	"context"
	"errors"
	"path/filepath"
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
	fn    func(id string) (bool, error)
}

func (f *fakeStarter) StartSession(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	f.calls = append(f.calls, id)
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(id)
	}
	return false, nil
}

func TestReconcilerOncePerBootAndReboot(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	now := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	boot := "boot-1"

	provider := &fakeProvider{
		sessions: map[string]SessionInfo{
			"s1": {ID: "s1", Title: "pm", Status: "stopped"},
			"s2": {ID: "s2", Title: "alive", Status: "running", Exists: true},
			"s3": {ID: "s3", Title: "unselected", Status: "stopped"},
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
	provider.sessions["s1"] = SessionInfo{ID: "s1", Title: "pm", Status: "stopped"}
	callsBefore := provider.calls
	res2, err := rec.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce #2 failed: %v", err)
	}
	if res2.Started != 0 || provider.calls != callsBefore {
		t.Fatalf("expected no work on steady-state pass; res=%+v providerCalls=%d->%d", res2, callsBefore, provider.calls)
	}

	// Simulate reboot: new boot ID resets ledger and starts s1 again.
	boot = "boot-2"
	provider.sessions["s2"] = SessionInfo{ID: "s2", Title: "alive", Status: "stopped"}
	res3, err := rec.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce after reboot failed: %v", err)
	}
	if res3.Started != 2 {
		t.Fatalf("expected 2 starts after reboot, got %+v", res3)
	}
}

func TestReconcilerRetriesBackoffAndToggleReset(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	now := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)

	provider := &fakeProvider{
		sessions: map[string]SessionInfo{
			"s1": {ID: "s1", Title: "flaky", Status: "stopped"},
		},
	}
	if _, err := store.Enable("flaky", provider.sessions); err != nil {
		t.Fatal(err)
	}

	failStart := true
	starter := &fakeStarter{
		fn: func(string) (bool, error) {
			if failStart {
				return false, errors.New("tmux boom")
			}
			return false, nil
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

	// Attempt 1 fails.
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.Failed != 1 {
		t.Fatalf("attempt 1: res=%+v err=%v", res, err)
	}

	// Within retry backoff (30s < 60s): skipped, no second call.
	now = now.Add(30 * time.Second)
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.Skipped != 1 || len(starter.calls) != 1 {
		t.Fatalf("backoff check: res=%+v calls=%v err=%v", res, starter.calls, err)
	}

	// Attempt 2 and 3 fail, reaching maxAttempts.
	now = now.Add(60 * time.Second)
	if _, err := rec.ReconcileOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(60 * time.Second)
	if res, err := rec.ReconcileOnce(context.Background()); err != nil || res.RetryExhausted != 1 {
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

func TestReconcilerSkipsArchivedQueuedMissingAndConcurrentDisable(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	sessions := map[string]SessionInfo{
		"s-arch":   {ID: "s-arch", Title: "arch", Status: "stopped"},
		"s-queued": {ID: "s-queued", Title: "queued", Status: "queued", Queued: true},
		"s-race":   {ID: "s-race", Title: "race", Status: "stopped"},
	}
	for _, id := range []string{"s-arch", "s-queued", "s-race"} {
		if _, err := store.Enable(id, sessions); err != nil {
			t.Fatal(err)
		}
	}
	// Now archive s-arch and simulate disabling s-race right when provider lists.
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

	// Second concurrent daemon must fail immediately with ErrLockBusy.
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
