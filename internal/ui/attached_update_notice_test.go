package ui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// TestAttachedUpdate_NoticeWhileAttachedNoRestart pins (a): while attached
// with a newer build on disk the user is told to detach to restart, the
// notice is repeated only now and then, and nothing restarts or touches
// the attach. auto_restart=false (the off switch) shows no notice, since a
// detach would not restart.
func TestAttachedUpdate_NoticeWhileAttachedNoRestart(t *testing.T) {
	h := newAutoRestartTestHome(t)
	var mu sync.Mutex
	var notices []string
	clear := tmux.SetAttachNoticeSink(func(text string) {
		mu.Lock()
		defer mu.Unlock()
		notices = append(notices, text)
	})
	defer clear()

	h.isAttaching.Store(true)
	// The last tick before the loop parks: the attach blocks the restart.
	if cmd := h.maybeAutoRestart(); cmd != nil || h.restartRequested {
		t.Fatal("no restart may start while attached")
	}
	t0 := time.Now()
	runAttachWorker(t, h, t0, t0.Add(time.Minute), t0.Add(attachUpdateNoticeEvery+time.Minute))

	mu.Lock()
	got := append([]string(nil), notices...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("notices = %q, want one at once and one repeat", got)
	}
	if !strings.Contains(got[0], "v1.16.1") || !strings.Contains(got[0], "detach to restart") {
		t.Fatalf("notice = %q, want the installed version and \"detach to restart\"", got[0])
	}
	if h.restartRequested || h.isQuitting {
		t.Fatalf("attached: requested=%v quitting=%v, want no restart", h.restartRequested, h.isQuitting)
	}

	mu.Lock()
	notices = nil
	mu.Unlock()
	h = newAutoRestartTestHome(t)
	stubUpdateSettings(t, session.UpdateSettings{AutoRestart: boolPtr(false)})
	h.isAttaching.Store(true)
	_ = h.maybeAutoRestart()
	runAttachWorker(t, h, t0)
	mu.Lock()
	defer mu.Unlock()
	if len(notices) != 0 {
		t.Fatalf("auto_restart=false: notices = %q, want none", notices)
	}
}

// captureAttachNotices collects what the attach worker shows.
func captureAttachNotices(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var notices []string
	t.Cleanup(tmux.SetAttachNoticeSink(func(text string) {
		mu.Lock()
		defer mu.Unlock()
		notices = append(notices, text)
	}))
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), notices...)
	}
}

// TestAttachedUpdate_NoNoticeWhenDetachWouldNotRestart: a build held back
// after a failed dry run, or a still running updater, keeps the detach
// from restarting, so the attach is not told to detach.
func TestAttachedUpdate_NoNoticeWhenDetachWouldNotRestart(t *testing.T) {
	for name, block := range map[string]func(h *Home){
		"held": func(h *Home) {
			h.autoRestartHoldUntil, h.autoRestartHoldReason = time.Now().Add(time.Hour), "new binary failed its dry run (x)"
		},
		"updating": func(h *Home) { h.autoInstallInFlight = "1.16.2" },
	} {
		t.Run(name, func(t *testing.T) {
			notices := captureAttachNotices(t)
			h := newAutoRestartTestHome(t)
			stubStatBinary(t, fpAt(2, 2), nil) // the held build, unchanged
			prev := probeBinaryVersion
			probeBinaryVersion = func(string) (string, error) { t.Error("unchanged file probed"); return "", nil }
			t.Cleanup(func() { probeBinaryVersion = prev })
			block(h)
			h.isAttaching.Store(true)
			_ = h.maybeAutoRestart()
			runAttachWorker(t, h, time.Now())
			if got := notices(); len(got) != 0 {
				t.Fatalf("notices = %q, want none: a detach would not restart", got)
			}
		})
	}
}

// TestAttachedUpdate_ProbeRetriedWhileAttached: a version probe of a new
// file that fails (half-written file, timeout) is retried on the next
// worker tick, like the loop's, instead of hiding the update for the rest
// of the attach.
func TestAttachedUpdate_ProbeRetriedWhileAttached(t *testing.T) {
	notices := captureAttachNotices(t)
	stubUpdateSettings(t, session.UpdateSettings{})
	h := newRestartTestHome(t)
	h.isAttaching.Store(true)
	_ = h.maybeAutoRestart() // nothing newer yet

	stubStatBinary(t, fpAt(2, 2), nil)
	var probeMu sync.Mutex
	var probes int
	prev := probeBinaryVersion
	probeBinaryVersion = func(string) (string, error) {
		probeMu.Lock()
		probes++
		n := probes
		probeMu.Unlock()
		if n == 1 {
			return "", errors.New("timed out")
		}
		return "1.16.1", nil
	}
	t.Cleanup(func() { probeBinaryVersion = prev })
	t0 := time.Now()
	runAttachWorker(t, h, t0)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.attachUpdate.mu.Lock()
		f := h.attachUpdate.failures
		h.attachUpdate.mu.Unlock()
		if f >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	runAttachWorker(t, h, t0.Add(5*time.Second))
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(notices()) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	probeMu.Lock()
	totalProbes := probes
	probeMu.Unlock()
	got := notices()
	if len(got) != 1 || !strings.Contains(got[0], "v1.16.1") {
		t.Fatalf("notices = %q after %d probes, want the retried probe's notice", got, totalProbes)
	}
}

// TestAttachedUpdate_NoNoticeWhenRestartBlocked pins AUN(2): the attach worker
// must not promise "detach to restart" when restartBlockReason would refuse at
// detach (open modal, insert mode, non-attach session action in flight, or an
// orphaned/unrunnable newly landed binary).
func TestAttachedUpdate_NoNoticeWhenRestartBlocked(t *testing.T) {
	t.Run("modal_open", func(t *testing.T) {
		notices := captureAttachNotices(t)
		h := newAutoRestartTestHome(t)
		h.jumpMode = true
		h.isAttaching.Store(true)
		_ = h.maybeAutoRestart()
		runAttachWorker(t, h, time.Now())
		if got := notices(); len(got) != 0 {
			t.Fatalf("modal open: notices = %q, want none", got)
		}
	})

	t.Run("session_action_in_flight", func(t *testing.T) {
		notices := captureAttachNotices(t)
		h := newAutoRestartTestHome(t)
		h.launchingSessions["s1"] = time.Now()
		h.isAttaching.Store(true)
		_ = h.maybeAutoRestart()
		runAttachWorker(t, h, time.Now())
		if got := notices(); len(got) != 0 {
			t.Fatalf("session action in flight: notices = %q, want none", got)
		}
	})

	t.Run("orphan_target_landed_while_attached", func(t *testing.T) {
		notices := captureAttachNotices(t)
		stubUpdateSettings(t, session.UpdateSettings{})
		h := newRestartTestHome(t)
		h.isAttaching.Store(true)
		_ = h.maybeAutoRestart()

		stubStatBinary(t, fpAt(2, 2), nil)
		prevOrphan := orphanCheck
		orphanCheck = func(string) string { return "binary is orphaned" }
		t.Cleanup(func() { orphanCheck = prevOrphan })
		prevProbe := probeBinaryVersion
		probeBinaryVersion = func(string) (string, error) { return "1.16.1", nil }
		t.Cleanup(func() { probeBinaryVersion = prevProbe })

		runAttachWorker(t, h, time.Now())
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			h.attachUpdate.mu.Lock()
			f := h.attachUpdate.failures
			h.attachUpdate.mu.Unlock()
			if f >= 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if got := notices(); len(got) != 0 {
			t.Fatalf("orphaned binary: notices = %q, want none", got)
		}
	})

	t.Run("unrunnable_target_landed_while_attached", func(t *testing.T) {
		notices := captureAttachNotices(t)
		stubUpdateSettings(t, session.UpdateSettings{})
		h := newRestartTestHome(t)
		h.isAttaching.Store(true)
		_ = h.maybeAutoRestart()

		stubStatBinary(t, fpAt(2, 2), nil)
		prevCheck := checkRestartExecutable
		checkRestartExecutable = func(string) error { return errors.New("not executable") }
		t.Cleanup(func() { checkRestartExecutable = prevCheck })
		prevProbe := probeBinaryVersion
		probeBinaryVersion = func(string) (string, error) { return "1.16.1", nil }
		t.Cleanup(func() { probeBinaryVersion = prevProbe })

		runAttachWorker(t, h, time.Now())
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			h.attachUpdate.mu.Lock()
			f := h.attachUpdate.failures
			h.attachUpdate.mu.Unlock()
			if f >= 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if got := notices(); len(got) != 0 {
			t.Fatalf("unrunnable binary: notices = %q, want none", got)
		}
	})
}

// TestAttachedUpdate_HoldExpiryAndUpdaterFinishWhileAttached pins AUN(3):
// held and updating state are not frozen at attach start.
func TestAttachedUpdate_HoldExpiryAndUpdaterFinishWhileAttached(t *testing.T) {
	t.Run("hold_expires_while_attached", func(t *testing.T) {
		notices := captureAttachNotices(t)
		h := newAutoRestartTestHome(t)
		t0 := time.Now()
		h.autoRestartHoldUntil = t0.Add(time.Minute)
		h.autoRestartHoldReason = "new binary failed its dry run (x)"
		stubStatBinary(t, fpAt(2, 2), nil)
		prevProbe := probeBinaryVersion
		probeBinaryVersion = func(string) (string, error) { return "1.16.1", nil }
		t.Cleanup(func() { probeBinaryVersion = prevProbe })

		h.isAttaching.Store(true)
		_ = h.maybeAutoRestart()
		runAttachWorker(t, h, t0)
		if got := notices(); len(got) != 0 {
			t.Fatalf("during hold: notices = %q, want none", got)
		}

		// After the hold expires while still attached, the worker notices the build.
		runAttachWorker(t, h, t0.Add(2*time.Minute))
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && len(notices()) == 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if got := notices(); len(got) != 1 || !strings.Contains(got[0], "v1.16.1") {
			t.Fatalf("after hold expiry: notices = %q, want notice for v1.16.1", got)
		}
	})

	t.Run("updater_finishes_while_attached", func(t *testing.T) {
		notices := captureAttachNotices(t)
		stubUpdateSettings(t, session.UpdateSettings{})
		h := newRestartTestHome(t)

		release := make(chan struct{})
		prevRun := runUnattendedUpdate
		runUnattendedUpdate = func(context.Context, string) (string, error) {
			<-release
			return "updated", nil
		}
		t.Cleanup(func() { runUnattendedUpdate = prevRun })

		cmd := h.startUnattendedRun("1.16.1")
		h.isAttaching.Store(true)
		_ = h.maybeAutoRestart()

		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = cmd()
		}()

		stubStatBinary(t, fpAt(2, 2), nil)
		prevProbe := probeBinaryVersion
		probeBinaryVersion = func(string) (string, error) { return "1.16.1", nil }
		t.Cleanup(func() { probeBinaryVersion = prevProbe })

		t0 := time.Now()
		runAttachWorker(t, h, t0)
		if got := notices(); len(got) != 0 {
			t.Fatalf("while updater running: notices = %q, want none", got)
		}

		close(release)
		<-done

		runAttachWorker(t, h, t0.Add(10*time.Second))
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && len(notices()) == 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if got := notices(); len(got) != 1 || !strings.Contains(got[0], "v1.16.1") {
			t.Fatalf("after updater finished while attached: notices = %q, want notice for v1.16.1", got)
		}
	})
}

// TestAttachedUpdate_SlowProbeDoesNotDelayHeartbeat pins AUN(4): a slow
// probeBinaryVersion must run off the heartbeat worker goroutine so attached
// heartbeat writes are never stalled.
func TestAttachedUpdate_SlowProbeDoesNotDelayHeartbeat(t *testing.T) {
	notices := captureAttachNotices(t)
	stubUpdateSettings(t, session.UpdateSettings{})
	h := newRestartTestHome(t)
	dir := t.TempDir()
	h.heartbeatDir = dir

	t0 := time.Now().Add(-time.Hour)
	h.maybeWriteHeartbeat(t0)
	h.isAttaching.Store(true)
	_ = h.maybeAutoRestart()

	stubStatBinary(t, fpAt(2, 2), nil)
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var startOnce sync.Once
	prevProbe := probeBinaryVersion
	probeBinaryVersion = func(string) (string, error) {
		startOnce.Do(func() { close(probeStarted) })
		<-releaseProbe
		return "1.16.1", nil
	}
	t.Cleanup(func() { probeBinaryVersion = prevProbe })

	ctx, cancel := context.WithCancel(context.Background())
	ticks := make(chan time.Time)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		h.runAttachedHeartbeat(ctx, ticks)
	}()
	defer func() {
		select {
		case <-releaseProbe:
		default:
			close(releaseProbe)
		}
		cancel()
		<-workerDone
	}()

	// First tick starts the slow probe.
	ticks <- t0.Add(time.Second)
	select {
	case <-probeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not start")
	}

	// While probeBinaryVersion is still blocked, the next heartbeat tick must
	// be processed promptly and write the attached heartbeat file.
	t1 := t0.Add(update.TUIHeartbeatEvery + 5*time.Second)
	select {
	case ticks <- t1:
	case <-time.After(time.Second):
		t.Fatal("heartbeat worker blocked on slow version probe")
	}
	// Send one more tick so we know t1's heartbeat write completed.
	select {
	case ticks <- t1.Add(time.Second):
	case <-time.After(time.Second):
		t.Fatal("heartbeat worker stalled after t1")
	}
	hb := readOnlyHeartbeat(t, dir)
	if !hb.Attached || hb.UpdatedAt.Before(t1) {
		t.Fatalf("heartbeat while probe blocked = %+v, want Attached=true UpdatedAt>=%v", hb, t1)
	}

	// Once the probe completes, the update notice is delivered.
	close(releaseProbe)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(notices()) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := notices(); len(got) != 1 || !strings.Contains(got[0], "v1.16.1") {
		t.Fatalf("after probe completed: notices = %q, want v1.16.1 notice", got)
	}
}

// Rework F3 & G3: maybeShowAttachedUpdateNotice must re-check attaching,
// blocked, and updating state under lock, and runAttachedHeartbeat must join
// any in-flight async probe goroutine before returning on ctx cancellation.
func TestAttachedUpdate_NoticeRechecksStateAndWorkerJoinsProbe(t *testing.T) {
	t.Run("notice_rechecks_blocked_and_updating_under_lock", func(t *testing.T) {
		notices := captureAttachNotices(t)
		h := newAutoRestartTestHome(t)
		h.isAttaching.Store(true)
		_ = h.maybeAutoRestart()

		h.attachUpdate.mu.Lock()
		h.attachUpdate.blocked = true
		h.attachUpdate.mu.Unlock()
		h.maybeShowAttachedUpdateNotice(time.Now(), "1.16.1")
		if got := notices(); len(got) != 0 {
			t.Fatalf("blocked notice emitted: %q, want none", got)
		}

		h.attachUpdate.mu.Lock()
		h.attachUpdate.blocked = false
		h.attachUpdate.updating = true
		h.attachUpdate.mu.Unlock()
		h.maybeShowAttachedUpdateNotice(time.Now(), "1.16.1")
		if got := notices(); len(got) != 0 {
			t.Fatalf("updating notice emitted: %q, want none", got)
		}

		h.attachUpdate.mu.Lock()
		h.attachUpdate.updating = false
		h.attachUpdate.mu.Unlock()
		h.isAttaching.Store(false)
		h.maybeShowAttachedUpdateNotice(time.Now(), "1.16.1")
		if got := notices(); len(got) != 0 {
			t.Fatalf("detached notice emitted: %q, want none", got)
		}
	})

	t.Run("worker_joins_probe_goroutine_on_shutdown", func(t *testing.T) {
		stubUpdateSettings(t, session.UpdateSettings{})
		h := newRestartTestHome(t)
		h.isAttaching.Store(true)
		_ = h.maybeAutoRestart()

		stubStatBinary(t, fpAt(2, 2), nil)
		probeStarted := make(chan struct{})
		releaseProbe := make(chan struct{})
		var startOnce sync.Once
		prevProbe := probeBinaryVersion
		probeBinaryVersion = func(string) (string, error) {
			startOnce.Do(func() { close(probeStarted) })
			<-releaseProbe
			return "1.16.1", nil
		}
		t.Cleanup(func() { probeBinaryVersion = prevProbe })

		ctx, cancel := context.WithCancel(context.Background())
		ticks := make(chan time.Time)
		workerDone := make(chan struct{})
		go func() {
			defer close(workerDone)
			h.runAttachedHeartbeat(ctx, ticks)
		}()

		ticks <- time.Now()
		select {
		case <-probeStarted:
		case <-time.After(2 * time.Second):
			close(releaseProbe)
			cancel()
			<-workerDone
			t.Fatal("probe did not start")
		}

		// Cancel the worker while the probe is still running: runAttachedHeartbeat
		// must wait to join the probe goroutine before returning.
		cancel()
		select {
		case <-workerDone:
			close(releaseProbe)
			t.Fatal("runAttachedHeartbeat returned without joining the in-flight probe goroutine")
		case <-time.After(100 * time.Millisecond):
		}

		close(releaseProbe)
		select {
		case <-workerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("runAttachedHeartbeat did not exit after probe finished")
		}
	})
}

func TestAttachedUpdate_ExpiredHoldRechecksUnchangedTarget(t *testing.T) {
	notices := captureAttachNotices(t)
	h := newAutoRestartTestHome(t)
	stubStatBinary(t, fpAt(2, 2), nil)
	stubRestartTarget(t, errors.New("still not runnable"), nil)
	_ = h.maybeAutoRestart()
	if h.autoRestartHoldUntil.IsZero() {
		t.Fatal("failed executable check should put restart on hold")
	}
	h.isAttaching.Store(true)
	_ = h.maybeAutoRestart()
	expired := h.autoRestartHoldUntil.Add(time.Second)
	runAttachWorker(t, h, expired)
	if got := notices(); len(got) != 0 {
		t.Fatalf("still unrunnable after hold expiry, got %q", got)
	}

	// Fix the executable without changing its size or modification time.
	stubRestartTarget(t, nil, nil)
	oldProbe := probeBinaryVersion
	probeBinaryVersion = func(string) (string, error) { return "1.16.2", nil }
	t.Cleanup(func() { probeBinaryVersion = oldProbe })
	runAttachWorker(t, h, expired.Add(time.Minute))
	if got := notices(); len(got) != 1 || !strings.Contains(got[0], "v1.16.2") {
		t.Fatalf("want the revalidated version once, got %q", got)
	}
}
