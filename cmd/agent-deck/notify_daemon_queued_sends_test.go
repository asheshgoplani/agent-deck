package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// startedSendWorkers records the workers the daemon starts in one profile,
// in place of real ones.
type startedSendWorkers struct {
	mu      sync.Mutex
	profile string
	targets []string
	at      []time.Time // when each was started
	here    []string    // AGENTDECK_SEND_WORKER_HERE in the daemon at that moment
}

func (s *startedSendWorkers) start(profile, target string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if profile == s.profile {
		s.targets = append(s.targets, target)
		s.at = append(s.at, time.Now())
		s.here = append(s.here, os.Getenv("AGENTDECK_SEND_WORKER_HERE"))
	}
	return nil
}

func (s *startedSendWorkers) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.targets)
}

// startsOf returns when the daemon started a worker for target, in order.
func (s *startedSendWorkers) startsOf(target string) []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []time.Time
	for i, started := range s.targets {
		if started == target {
			out = append(out, s.at[i])
		}
	}
	return out
}

// waitForStarts waits until the daemon has started target's worker n times.
func (s *startedSendWorkers) waitForStarts(t *testing.T, target string, n int, limit time.Duration) []time.Time {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		starts := s.startsOf(target)
		if len(starts) >= n {
			return starts
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon started the worker of %q %d times in %s; want %d", target, len(starts), limit, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// startDaemonForQueuedSends runs the daemon's real start sequence against one
// new profile, with the workers it starts recorded in place of real ones and
// its other start work replaced, so the test touches nothing real. It returns
// the profile's queue directory, the record of the starts and the function
// that ends the daemon: it ends the daemon's context and waits for the
// recovery to return. seed queues the sends the daemon finds at its start.
func startDaemonForQueuedSends(t *testing.T, profile string, seed func(dir string)) (string, *startedSendWorkers, func()) {
	t.Helper()
	// Ten looks a second in place of one every five seconds.
	t.Setenv("AGENTDECK_SEND_RECOVERY_INTERVAL", "100ms")
	// The daemon sets this for itself: give it back when the test ends.
	t.Setenv("AGENTDECK_SEND_WORKER_HERE", "")
	if err := session.CreateProfile(profile); err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	t.Cleanup(func() { _ = session.DeleteProfile(profile) })
	profileDir, err := session.GetProfileDir(profile)
	if err != nil {
		t.Fatal(err)
	}
	dir := sendqueue.Dir(profileDir)
	seed(dir)

	started := &startedSendWorkers{profile: profile}
	prev := startSendWorker
	startSendWorker = started.start
	t.Cleanup(func() { startSendWorker = prev })

	start := realNotifyDaemonStart()
	start.watchVersion = func(context.Context, context.CancelFunc) {}
	start.headlessAutoInstall = func(context.Context) {}
	start.healUpdateTimer = func() {}
	start.settlePending = nil
	ctx, cancel := context.WithCancel(context.Background())
	start.begin(ctx, cancel)
	// The caller of begin joins the recovery, as the daemon does: it ends the
	// context and waits, for a bounded time, until the recovery has returned.
	// The wait is asked for through an interface so that this file also
	// builds on a base whose start sequence has no recovery to wait for.
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			j, ok := any(start).(interface{ waitForRecovery(time.Duration) bool })
			if !ok {
				t.Error("the daemon's start sequence has no waitForRecovery to join its queued-send recovery by")
			} else if !j.waitForRecovery(10 * time.Second) {
				t.Error("the queued-send recovery still ran 10 s after the daemon's context ended")
			}
		})
	}
	// Registered last, so it runs first: the recovery is over before the
	// worker hook, the profile and the environment are put back.
	t.Cleanup(stop)
	return dir, started, stop
}

func saveSendForOrphanTest(t *testing.T, dir, target, state string) {
	t.Helper()
	id, err := sendqueue.NextID(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := sendqueue.Save(dir, &sendqueue.Record{SendID: id, SessionID: target, State: state}); err != nil {
		t.Fatal(err)
	}
}

// A send queued by a sender that could not start a worker (a sandbox), or
// whose worker a reboot took away, gets a worker from the running daemon, in
// the profile that holds the queue: at its start, and later for a send queued
// while it runs. A target whose worker runs, and one whose sends are all past
// the typing boundary, are left alone. The work ends with the daemon.
func TestNotifyDaemonStart_StartsTheWorkerOfAQueuedSendThatHasNone(t *testing.T) {
	var lock *sendqueue.Lock
	dir, started, stop := startDaemonForQueuedSends(t, "_test_orphaned_sends", func(dir string) {
		for _, r := range []struct{ target, state string }{
			{"queued-no-worker", sendqueue.StateQueued},
			{"queued-no-worker", sendqueue.StateQueued},
			{"typing-no-worker", sendqueue.StateTyping},
			{"queued-with-worker", sendqueue.StateQueued},
			{"typed", sendqueue.StateTyped},
			{"landed", sendqueue.StateLanded},
			{"failed", sendqueue.StateFailed},
		} {
			saveSendForOrphanTest(t, dir, r.target, r.state)
		}
		var ok bool
		var err error
		lock, ok, err = sendqueue.TryLock(dir, "queued-with-worker")
		if err != nil || !ok {
			t.Fatalf("TryLock = %v, %v; want the lock", ok, err)
		}
	})
	defer func() { _ = lock.Release() }()

	waitFor := func(what string, limit time.Duration, targets ...string) {
		t.Helper()
		deadline := time.Now().Add(limit)
		for {
			seen := started.seen()
			missing := slices.DeleteFunc(slices.Clone(targets), func(target string) bool { return slices.Contains(seen, target) })
			if len(missing) == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the daemon started no worker for %v in %s (started: %v)", what, missing, limit, seen)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitFor("at the daemon's start", 5*time.Second, "queued-no-worker", "typing-no-worker")

	// A send queued while the daemon runs is found at its next look.
	saveSendForOrphanTest(t, dir, "queued-later", sendqueue.StateQueued)
	waitFor("queued while the daemon runs", 15*time.Second, "queued-later")

	for _, target := range []string{"queued-with-worker", "typed", "landed", "failed"} {
		if slices.Contains(started.seen(), target) {
			t.Errorf("the daemon started a worker for %q, which has a worker or nothing left to type", target)
		}
	}

	// The look must not keep a target's lock: the worker started next needs
	// it. A look may hold it for an instant, so ask more than once.
	free := false
	for i := 0; i < 50 && !free; i++ {
		probe, ok, err := sendqueue.TryLock(dir, "queued-no-worker")
		if err != nil {
			t.Fatalf("TryLock: %v", err)
		}
		if ok {
			_ = probe.Release()
			free = true
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !free {
		t.Fatal("the daemon's look kept the lock of a target it found without a worker")
	}

	// With the daemon's context ended and the recovery waited for, nothing
	// is started any more.
	stop()
	before := len(started.seen())
	time.Sleep(time.Second) // ten times the time between two looks
	if after := len(started.seen()); after != before {
		t.Fatalf("the daemon started %d more workers after its context ended", after-before)
	}
}

// A worker that ends without changing its target's waiting sends (it cannot
// start, or it fails at once) is not started again at every look: the daemon
// waits longer each time. As soon as one of those sends changes, the wait is
// over and the next look starts a worker.
func TestNotifyDaemonStart_BacksOffAWorkerThatLeavesItsSendAsItWas(t *testing.T) {
	const target = "stuck"
	var id string
	dir, started, _ := startDaemonForQueuedSends(t, "_test_orphaned_sends_backoff", func(dir string) {
		var err error
		if id, err = sendqueue.NextID(dir, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := sendqueue.Save(dir, &sendqueue.Record{SendID: id, SessionID: target, State: sendqueue.StateQueued}); err != nil {
			t.Fatal(err)
		}
	})

	// The recorded worker does nothing, so the send stays as it was. With a
	// look every 100 ms, a start at every look makes six starts in half a
	// second. Backing off, they come after 2, 4, 8, 16 and 32 looks: 6.2 s.
	started.waitForStarts(t, target, 1, 10*time.Second)
	starts := started.waitForStarts(t, target, 6, 60*time.Second)
	if spread := starts[5].Sub(starts[0]); spread < 3*time.Second {
		t.Fatalf("the daemon started the worker of a send that does not move six times in %s (%v); want it to wait longer each time", spread, starts)
	}
	if first, last := starts[1].Sub(starts[0]), starts[5].Sub(starts[4]); last < 4*first {
		t.Fatalf("the waits between two starts did not grow: first %s, last %s", first, last)
	}

	// The next start is now 64 looks (6.4 s) away. The send moves on.
	changed := time.Now()
	if _, err := sendqueue.Update(dir, id, changed, func(r *sendqueue.Record) { r.Attempts++ }); err != nil {
		t.Fatal(err)
	}
	starts = started.waitForStarts(t, target, 7, 60*time.Second)
	if waited := starts[6].Sub(changed); waited > 3*time.Second {
		t.Fatalf("the daemon started the next worker %s after the send changed; want it at the next look", waited)
	}
}

// A send is left to its sender for its first second: the sender is starting
// the worker at that moment, and the daemon's lock probe in the same instant
// would make that worker give up.
func TestNotifyDaemonStart_LeavesASendToItsSenderForASecond(t *testing.T) {
	for try := 1; ; try++ {
		var created time.Time
		_, started, stop := startDaemonForQueuedSends(t, fmt.Sprintf("_test_orphaned_sends_fresh_%d", try), func(dir string) {
			saveSendForOrphanTest(t, dir, "older", sendqueue.StateQueued)
			id, err := sendqueue.NextID(dir, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			created = time.Now()
			if err := sendqueue.Save(dir, &sendqueue.Record{
				SendID: id, SessionID: "fresh", State: sendqueue.StateQueued, CreatedAt: created.UTC().Format(time.RFC3339Nano),
			}); err != nil {
				t.Fatal(err)
			}
		})
		started.waitForStarts(t, "older", 1, 10*time.Second)
		fresh := started.waitForStarts(t, "fresh", 1, 30*time.Second)
		stop()
		// The daemon reads the send's age off the wall clock, as created_at is
		// a time of day (Round drops the monotonic reading).
		age := fresh[0].Round(0).Sub(created.Round(0))
		if age >= 950*time.Millisecond {
			return
		}
		if age < 0 && try < 3 {
			// The wall clock was set back meanwhile. The send then reads as
			// from the future and is not held back: ask again.
			continue
		}
		t.Fatalf("the daemon started a worker for a send %s after it was queued; want it left alone for its first second", age)
	}
}

// The daemon is no sender in a sandbox. A $TMUX that names a tmux server it
// cannot see (one that is gone, or one outside its container) must not keep
// it from starting workers: nobody else would.
func TestNotifyDaemonStart_TurnsTheSightCheckOffForItsWorkers(t *testing.T) {
	// No process has this pid: it is above any the kernel hands out.
	t.Setenv("TMUX", "/nonexistent/agent-deck-test.sock,2147483646,0")
	_, started, _ := startDaemonForQueuedSends(t, "_test_orphaned_sends_stale_tmux", func(dir string) {
		saveSendForOrphanTest(t, dir, "queued-no-worker", sendqueue.StateQueued)
	})
	started.waitForStarts(t, "queued-no-worker", 1, 10*time.Second)
	started.mu.Lock()
	here := started.here[0]
	started.mu.Unlock()
	if here != "1" {
		t.Fatalf("the daemon started a worker with AGENTDECK_SEND_WORKER_HERE=%q; want 1, so that a worker start is not refused for a tmux server out of sight", here)
	}
}
