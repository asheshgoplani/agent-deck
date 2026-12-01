package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

// web --no-tui with [updates] check_enabled = false: no check runs (see
// TestHeadlessAutoInstaller_CheckDisabled_NeverChecks), and the timer heal
// runs once per process so a timer that reads another, updates-on
// config.toml is pointed here.

// web --no-tui with updates off: the timer heal runs once per process, at
// start, and never again; no check runs (the installer's own off test).
func TestHeadlessTimerRepoint_UpdatesOffRepointsOnce(t *testing.T) {
	stubHeadlessSuppression(t, "")
	writeUpdatesConfig(t, "[updates]\ncheck_enabled = false\n")
	heals := stubHeadlessHeal(t)
	p := newHeadlessTimerRepoint()
	if p == nil {
		t.Fatal("web --no-tui with updates off built no timer repoint")
	}
	p.interval = 5 * time.Millisecond
	runHeadlessRepoint(t, p, 300*time.Millisecond)
	if n := heals.Load(); n != 1 {
		t.Fatalf("heals=%d; want exactly one per process", n)
	}
}

// Turned off while it runs: the heal follows on the next interval.
func TestHeadlessTimerRepoint_TurnedOffLaterRepointsOnce(t *testing.T) {
	stubHeadlessSuppression(t, "")
	var off atomic.Bool
	heals := stubHeadlessHeal(t)
	p := newHeadlessTimerRepoint()
	if p == nil {
		t.Fatal("no timer repoint built")
	}
	p.interval = 5 * time.Millisecond
	p.off = func() string {
		if off.Load() {
			return update.ChecksDisabledReason
		}
		return ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); p.run(ctx) }()
	time.Sleep(50 * time.Millisecond)
	if n := heals.Load(); n != 0 {
		cancel()
		wg.Wait()
		t.Fatalf("updates on: heals=%d; want none", n)
	}
	off.Store(true)
	deadline := time.Now().Add(5 * time.Second)
	for heals.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	cancel()
	wg.Wait()
	if n := heals.Load(); n != 1 {
		t.Fatalf("heals=%d; want one once updates were turned off", n)
	}
}

// web --no-tui with updates on: this path never heals (the unattended
// child of an install does, as before).
func TestHeadlessTimerRepoint_UpdatesOnNeverRepoints(t *testing.T) {
	stubHeadlessSuppression(t, "")
	writeUpdatesConfig(t, "[updates]\ncheck_enabled = true\n")
	heals := stubHeadlessHeal(t)
	p := newHeadlessTimerRepoint()
	if p == nil {
		t.Fatal("no timer repoint built")
	}
	p.interval = 5 * time.Millisecond
	runHeadlessRepoint(t, p, 100*time.Millisecond)
	if n := heals.Load(); n != 0 {
		t.Fatalf("updates on: heals=%d; want none", n)
	}
}

// A test-, CI- or script-driven web --no-tui never touches the timer.
func TestHeadlessTimerRepoint_SuppressedIsNotBuilt(t *testing.T) {
	stubHeadlessSuppression(t, "CI=true")
	writeUpdatesConfig(t, "[updates]\ncheck_enabled = false\n")
	if p := newHeadlessTimerRepoint(); p != nil {
		t.Fatal("a suppressed process built a timer repoint")
	}
}

func stubHeadlessHeal(t *testing.T) *atomic.Int32 {
	t.Helper()
	var heals atomic.Int32
	prev := headlessEnsureUpdateTimer
	headlessEnsureUpdateTimer = func(*slog.Logger) (update.TimerEnsureResult, error) {
		heals.Add(1)
		return update.TimerEnsureResult{Action: update.TimerActionRepointed}, nil
	}
	t.Cleanup(func() { headlessEnsureUpdateTimer = prev })
	return &heals
}

func runHeadlessRepoint(t *testing.T, p *headlessTimerRepoint, wait time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.run(ctx) }()
	select {
	case <-done:
	case <-time.After(wait + 5*time.Second):
		t.Fatal("the timer repoint did not stop with its context")
	}
}

