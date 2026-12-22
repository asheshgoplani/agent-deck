package tmux

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pollSnapshotFixture is what the fake batched client prints per section.
type pollSnapshotFixture struct {
	windows, panes, clients string
}

func defaultPollSnapshotFixture() pollSnapshotFixture {
	return pollSnapshotFixture{
		windows: "agentdeck_a|1700000100|0|@1|main\n" +
			"agentdeck_a|1700000050|1|@2|logs|with|bars\n" +
			"agentdeck_b|1700000200|0|@3|main\n",
		panes: "agentdeck_a|1700000100|claude|0|0|0|✳ Claude Code\n" +
			"agentdeck_a|1700000050|bash|0|1|0|bash\n" +
			"agentdeck_b|1700000200|codex|0|0|0|title|with|bars\n",
		clients: "agentdeck_b|0\n" +
			"agentdeck_a|1\n",
	}
}

// installFakePollSnapshot swaps pollSnapshotRun for a fake that answers the
// batched sequence from fx and counts calls, with no pipe manager and a
// clean snapshot and cache state. It restores everything on cleanup.
func installFakePollSnapshot(t *testing.T, fx pollSnapshotFixture, delay time.Duration, err error) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	prevRun := pollSnapshotRun
	prevPM := GetPipeManager()
	SetPipeManager(nil)
	pollSnapshotRun = func(ctx context.Context, socket string, args []string) ([]byte, error) {
		calls.Add(1)
		if delay > 0 {
			time.Sleep(delay)
		}
		if err != nil {
			return nil, err
		}
		var b strings.Builder
		section := 0
		for i := 0; i < len(args); i++ {
			if args[i] == "display-message" && i+2 < len(args) && args[i+1] == "-p" {
				switch section {
				case 0:
					b.WriteString(fx.windows)
				case 1:
					b.WriteString(fx.panes)
				case 2:
					b.WriteString(fx.clients)
				}
				b.WriteString(args[i+2] + "\n")
				section++
			}
		}
		return []byte(b.String()), nil
	}
	reset := func() {
		forgetPollSnapshot()
		invalidateSessionAndPaneCaches()
		invalidateWindowCache()
	}
	reset()
	t.Cleanup(func() {
		pollSnapshotRun = prevRun
		SetPipeManager(prevPM)
		reset()
	})
	return &calls
}

// TestPollSnapshot_OneClientFeedsEveryCache: one batched client fills the
// session, window, pane and window-tool caches and the attached list, so the
// status sweep and the live-pipe reconciler start nothing else (#3419).
func TestPollSnapshot_OneClientFeedsEveryCache(t *testing.T) {
	calls := installFakePollSnapshot(t, defaultPollSnapshotFixture(), 0, nil)

	RefreshPollCaches(PollCacheReuseAge)
	if got := calls.Load(); got != 1 {
		t.Fatalf("batched clients = %d, want 1", got)
	}

	for _, name := range []string{"agentdeck_a", "agentdeck_b"} {
		if exists, valid := sessionExistsFromCache(name); !valid || !exists {
			t.Fatalf("sessionExistsFromCache(%s) = %v,%v, want true,true", name, exists, valid)
		}
	}
	if act, ok := sessionActivityFromCache("agentdeck_a"); !ok || act != 1700000100 {
		t.Fatalf("activity(agentdeck_a) = %d,%v, want 1700000100,true", act, ok)
	}
	wins := GetCachedWindows("agentdeck_a")
	if len(wins) != 2 || wins[1].Name != "logs|with|bars" || wins[1].ID != "@2" {
		t.Fatalf("windows(agentdeck_a) = %+v, want 2 windows, second @2 named logs|with|bars", wins)
	}
	if wins[0].Tool != "claude" {
		t.Fatalf("window 0 tool = %q, want claude", wins[0].Tool)
	}
	info, ok := GetCachedPaneInfo("agentdeck_b")
	if !ok || info.Title != "title|with|bars" || info.CurrentCommand != "codex" {
		t.Fatalf("pane(agentdeck_b) = %+v,%v", info, ok)
	}

	// The reconciler reads the same snapshot: no second client, and the
	// control-mode client on agentdeck_a is not an attached session.
	if got := GetAttachedSessionsOnSocketsWithin(AttachedReuseAge); !reflect.DeepEqual(got, []string{"agentdeck_b"}) {
		t.Fatalf("attached = %v, want [agentdeck_b]", got)
	}
	RefreshPollCaches(PollCacheReuseAge)
	if got := calls.Load(); got != 1 {
		t.Fatalf("after reuse: batched clients = %d, want 1", got)
	}

	// The listing proved the server alive: IsServerAlive starts nothing.
	before := SubprocessStarts()
	if !IsServerAlive() {
		t.Fatal("IsServerAlive = false after a successful snapshot")
	}
	if d := SubprocessStarts() - before; d != 0 {
		t.Fatalf("IsServerAlive started %d tmux clients after a snapshot, want 0", d)
	}
}

// TestPollSnapshot_ExtrasPublishUnderGenerationLock: the window, server-alive
// and attached-client state must be published while socketPaneCacheMu is still
// held. If the lock is free between the session/pane publication and the
// window publication, an invalidation can bump pollStateEpoch there and the
// snapshot returns success with its extras stamped under an obsolete
// generation.
//
// The test holds windowCacheMu to stop the snapshot at the window publication
// step, then probes the generation lock. It uses no test-only symbol, so the
// regression gate can build it against the base (where it fails by assertion).
func TestPollSnapshot_ExtrasPublishUnderGenerationLock(t *testing.T) {
	installFakePollSnapshot(t, defaultPollSnapshotFixture(), 0, nil)

	windowCacheMu.Lock()
	released := false
	releaseWindow := func() {
		if !released {
			released = true
			windowCacheMu.Unlock()
		}
	}
	t.Cleanup(releaseWindow)

	errCh := make(chan error, 1)
	go func() {
		errCh <- takePollSnapshot(time.Now().Add(-time.Second), false)
	}()

	// Wait until the session/pane caches are published: the snapshot is then
	// at the window publication step and blocked on windowCacheMu.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, valid := sessionExistsFromCache("agentdeck_a"); valid {
			break
		}
		if time.Now().After(deadline) {
			releaseWindow()
			t.Fatal("session/pane caches were not published within 5s")
		}
		time.Sleep(time.Millisecond)
	}

	// The session cache is published inside the merge's critical section, so
	// give the merge a moment to return before probing: on a correct batch the
	// lock stays held by the blocked window publication, on the old code it is
	// released as soon as the merge returns.
	time.Sleep(100 * time.Millisecond)

	generationLockHeld := !socketPaneCacheMu.TryLock()
	if !generationLockHeld {
		// The probe acquired the lock; release it before the snapshot resumes.
		socketPaneCacheMu.Unlock()
	}
	releaseWindow()
	if err := <-errCh; err != nil {
		t.Fatalf("takePollSnapshot: %v", err)
	}
	if !generationLockHeld {
		t.Fatal("window/client state published outside socketPaneCacheMu; a generation bump can land between the parts of one batch")
	}
}

// TestPollSnapshot_ForcedRefreshNeverReuses: the web menu pass must see the
// server as it is now, so it always lists; a poller right after it reuses
// that listing.
func TestPollSnapshot_ForcedRefreshNeverReuses(t *testing.T) {
	calls := installFakePollSnapshot(t, defaultPollSnapshotFixture(), 0, nil)

	RefreshSessionAndPaneCaches()
	RefreshSessionAndPaneCaches()
	if got := calls.Load(); got != 2 {
		t.Fatalf("forced refreshes = %d clients, want 2", got)
	}
	RefreshPollCaches(PollCacheReuseAge)
	_ = GetAttachedSessionsOnSocketsWithin(AttachedReuseAge)
	if got := calls.Load(); got != 2 {
		t.Fatalf("pollers after a forced refresh started %d more clients, want 0", got-2)
	}
	if wins := GetCachedWindows("agentdeck_b"); len(wins) != 1 {
		t.Fatalf("the menu pass's listing should fill the window cache too, got %+v", wins)
	}
}

// TestPollSnapshot_ReuseExpires: a snapshot older than the poller's max age
// is listed again.
func TestPollSnapshot_ReuseExpires(t *testing.T) {
	calls := installFakePollSnapshot(t, defaultPollSnapshotFixture(), 0, nil)

	RefreshPollCaches(PollCacheReuseAge)
	pollSnapshotMu.Lock()
	pollSnapshotStart = pollSnapshotStart.Add(-PollCacheReuseAge - time.Millisecond)
	pollSnapshotMu.Unlock()
	RefreshPollCaches(PollCacheReuseAge)
	if got := calls.Load(); got != 2 {
		t.Fatalf("clients = %d, want 2 (expired snapshot re-listed)", got)
	}
	// Still young enough for the reconciler's longer window.
	_ = GetAttachedSessionsOnSocketsWithin(AttachedReuseAge)
	if got := calls.Load(); got != 2 {
		t.Fatalf("reconciler started a client for a fresh snapshot: %d", got)
	}
}

// TestPollSnapshot_SocketChangeIsNotReused: a snapshot of another socket says
// nothing about the current default socket.
func TestPollSnapshot_SocketChangeIsNotReused(t *testing.T) {
	calls := installFakePollSnapshot(t, defaultPollSnapshotFixture(), 0, nil)
	RefreshPollCaches(PollCacheReuseAge)
	prev := DefaultSocketName()
	SetDefaultSocketName(prev + "-other")
	t.Cleanup(func() { SetDefaultSocketName(prev) })
	RefreshPollCaches(PollCacheReuseAge)
	if got := calls.Load(); got != 2 {
		t.Fatalf("clients = %d, want 2 (new socket listed)", got)
	}
}

// TestPollSnapshot_ConcurrentPollersShareOneClient: a poller that arrives
// while a snapshot runs waits for it instead of starting its own.
func TestPollSnapshot_ConcurrentPollersShareOneClient(t *testing.T) {
	calls := installFakePollSnapshot(t, defaultPollSnapshotFixture(), 50*time.Millisecond, nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				RefreshPollCaches(PollCacheReuseAge)
			} else {
				_ = GetAttachedSessionsOnSocketsWithin(AttachedReuseAge)
			}
		}(i)
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("8 concurrent pollers started %d clients, want 1", got)
	}
}

// TestPollSnapshot_FailureInvalidatesAndIsNotReused: a failed listing leaves
// no cache looking fresh and is not reused by the next poller.
func TestPollSnapshot_FailureInvalidatesAndIsNotReused(t *testing.T) {
	calls := installFakePollSnapshot(t, defaultPollSnapshotFixture(), 0, nil)
	RefreshPollCaches(PollCacheReuseAge)

	pollSnapshotRun = func(ctx context.Context, socket string, args []string) ([]byte, error) {
		calls.Add(1)
		return nil, errors.New("tmux wedged")
	}
	if err := takePollSnapshot(time.Now(), false); err == nil {
		t.Fatal("takePollSnapshot error = nil, want the tmux error")
	}
	if _, valid := sessionExistsFromCache("agentdeck_a"); valid {
		t.Fatal("session cache still valid after a failed listing")
	}
	if _, ok := GetCachedPaneInfo("agentdeck_a"); ok {
		t.Fatal("pane cache still answers after a failed listing")
	}
	if wins := GetCachedWindows("agentdeck_a"); wins != nil {
		t.Fatalf("window cache still answers after a failed listing: %+v", wins)
	}
	// Pollers that queued behind the failed listing get its error instead
	// of each starting (and timing out) a client of their own; the
	// reconciler does not fall back to a list-clients of its own either.
	before := calls.Load()
	startsBefore := SubprocessStarts()
	RefreshPollCaches(time.Hour)
	if got := GetAttachedSessionsOnSocketsWithin(time.Hour); len(got) != 0 {
		t.Fatalf("attached after a failed listing = %v, want none", got)
	}
	if got := calls.Load() - before; got != 0 {
		t.Fatalf("pollers behind a failed listing started %d batched clients, want 0", got)
	}
	if d := SubprocessStarts() - startsBefore; d != 0 {
		t.Fatalf("pollers behind a failed listing started %d other tmux clients, want 0", d)
	}

	// A poller whose window starts after the failure lists again: nothing
	// is reused from a failed listing.
	RefreshPollCaches(0)
	if got := calls.Load() - before; got != 1 {
		t.Fatalf("poller after a failure started %d clients, want 1 (no reuse)", got)
	}
}

// TestPollSnapshot_EmptyServerIsAuthoritative: "no server running" is an
// empty listing, cached as valid, as the single listings treat it.
func TestPollSnapshot_EmptyServerIsAuthoritative(t *testing.T) {
	installFakePollSnapshot(t, defaultPollSnapshotFixture(), 0, nil)
	pollSnapshotRun = func(ctx context.Context, socket string, args []string) ([]byte, error) {
		return exec.Command("sh", "-c", "echo 'no server running on /nonexistent/sock' >&2; exit 1").Output()
	}
	if err := takePollSnapshot(time.Now(), false); err != nil {
		t.Fatalf("takePollSnapshot on an empty server: %v", err)
	}
	if exists, valid := sessionExistsFromCache("agentdeck_a"); !valid || exists {
		t.Fatalf("sessionExistsFromCache = %v,%v, want false,true", exists, valid)
	}
	if got := GetAttachedSessionsOnSocketsWithin(AttachedReuseAge); len(got) != 0 {
		t.Fatalf("attached on an empty server = %v", got)
	}
}

// TestPollSnapshot_UnexpectedOutputIsNotPublished: output without the three
// marked sections publishes nothing and asks the caller to fall back.
func TestPollSnapshot_UnexpectedOutputIsNotPublished(t *testing.T) {
	installFakePollSnapshot(t, defaultPollSnapshotFixture(), 0, nil)
	pollSnapshotRun = func(ctx context.Context, socket string, args []string) ([]byte, error) {
		return []byte("agentdeck_a|1|0|@1|main\n"), nil
	}
	if err := takePollSnapshot(time.Now(), false); !errors.Is(err, errPollSnapshotShape) {
		t.Fatalf("err = %v, want errPollSnapshotShape", err)
	}
	if _, valid := sessionExistsFromCache("agentdeck_a"); valid {
		t.Fatal("a malformed listing was published")
	}
}

// TestAttachedSessionsViaPipe_NoSubprocess: with a live control pipe on the
// socket, the reconciler's attached probe goes through the pipe and starts
// no tmux client; the pipe's own control client is not "attached".
func TestAttachedSessionsViaPipe_NoSubprocess(t *testing.T) {
	skipIfNoTmuxBinary(t)
	name := createTestSessionStrict(t, "attachedpipe")
	pm := NewPipeManager(context.Background(), nil)
	defer pm.Close()
	if err := pm.Connect(name, ""); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if !waitFor(2*time.Second, func() bool { return pm.IsConnected(name) }) {
		t.Fatal("pipe did not connect")
	}
	prevPM := GetPipeManager()
	SetPipeManager(pm)
	t.Cleanup(func() { SetPipeManager(prevPM) })
	prevSock := DefaultSocketName()
	SetDefaultSocketName("")
	t.Cleanup(func() { SetDefaultSocketName(prevSock) })

	before := SubprocessStarts()
	got, err := pm.AttachedSessionsViaPipe("")
	if err != nil {
		t.Fatalf("AttachedSessionsViaPipe: %v", err)
	}
	for _, n := range got {
		if n == name {
			t.Fatalf("the pipe's own control client counted as attached: %v", got)
		}
	}
	_ = GetAttachedSessionsOnSocketsWithin(AttachedReuseAge)
	if d := SubprocessStarts() - before; d != 0 {
		t.Fatalf("attached probe with a live pipe started %d tmux clients, want 0", d)
	}
	if _, err := pm.AttachedSessionsViaPipe("some-other-socket"); err == nil {
		t.Fatal("AttachedSessionsViaPipe on a socket with no pipe should error")
	}
}
