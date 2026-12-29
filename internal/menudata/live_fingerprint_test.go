package menudata

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

type fingerprintMenuLoader struct {
	mu            sync.Mutex
	revision      int64
	fingerprint   string
	fpErr         error
	snapshot      *MenuSnapshot
	revisionCalls int
	loadCalls     int
	fpCalls       int
}

func (l *fingerprintMenuLoader) MenuDataRevision() (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.revisionCalls++
	return l.revision, nil
}

func (l *fingerprintMenuLoader) RefreshesLiveState() bool { return true }

func (l *fingerprintMenuLoader) LiveStateFingerprint() (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fpCalls++
	if l.fpErr != nil {
		return "", l.fpErr
	}
	return l.fingerprint, nil
}

func (l *fingerprintMenuLoader) LoadMenuSnapshot() (*MenuSnapshot, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loadCalls++
	if l.snapshot == nil {
		return nil, fmt.Errorf("no snapshot configured")
	}
	return cloneMenuSnapshot(l.snapshot), nil
}

func (l *fingerprintMenuLoader) calls() (revision, load, fp int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.revisionCalls, l.loadCalls, l.fpCalls
}

func menuStatusSnapshot(id string, status session.Status) *MenuSnapshot {
	return &MenuSnapshot{
		Profile:       "default",
		TotalSessions: 1,
		Items: []MenuItem{{
			Type: MenuItemTypeSession,
			Session: &MenuSession{
				ID:     id,
				Title:  "fleet session",
				Status: status,
			},
		}},
	}
}

// TestMemoryMenuData_LiveFingerprintCacheHitAndInvalidation pins the bounded
// live-state cache (#3657): with an unchanged fingerprint inside the 2 s
// window, repeated loads reuse the snapshot; a changed fingerprint (a real
// session-state change) reloads immediately; and the TTL still reloads a
// pane-only change that carries no fingerprint edge.
func TestMemoryMenuData_LiveFingerprintCacheHitAndInvalidation(t *testing.T) {
	loader := &fingerprintMenuLoader{
		revision:    1,
		fingerprint: "hooks:waiting",
		snapshot:    menuStatusSnapshot("sess-1", session.StatusWaiting),
	}
	store := NewMemoryMenuData(loader)

	first, err := store.LoadMenuSnapshot()
	if err != nil {
		t.Fatalf("initial LoadMenuSnapshot: %v", err)
	}
	if got := first.Items[0].Session.Status; got != session.StatusWaiting {
		t.Fatalf("initial status = %q, want waiting", got)
	}
	if _, loads, _ := loader.calls(); loads != 1 {
		t.Fatalf("initial loads = %d, want 1", loads)
	}

	// Inside the 2 s live window, same fingerprint: even after the 1 s
	// revision-check interval passes, the snapshot is reused.
	_, _, fpsBeforeHit := loader.calls()
	store.mu.Lock()
	store.lastRevisionCheck = time.Now().Add(-2 * memoryMenuRevisionCheckInterval)
	store.mu.Unlock()
	second, err := store.LoadMenuSnapshot()
	if err != nil {
		t.Fatalf("cached LoadMenuSnapshot: %v", err)
	}
	if got := second.Items[0].Session.Status; got != session.StatusWaiting {
		t.Fatalf("cached status = %q, want waiting", got)
	}
	if _, loads, fps := loader.calls(); loads != 1 || fps != fpsBeforeHit+1 {
		t.Fatalf("cache hit calls = (loads %d, fingerprints %d), want (1, %d)", loads, fps, fpsBeforeHit+1)
	}

	// A real session state change moves the fingerprint: reload at once even
	// though the cache TTL has not expired.
	loader.mu.Lock()
	loader.fingerprint = "hooks:running"
	loader.revision = 2
	loader.snapshot = menuStatusSnapshot("sess-1", session.StatusRunning)
	loader.mu.Unlock()
	store.mu.Lock()
	store.lastRevisionCheck = time.Now().Add(-2 * memoryMenuRevisionCheckInterval)
	store.mu.Unlock()
	third, err := store.LoadMenuSnapshot()
	if err != nil {
		t.Fatalf("LoadMenuSnapshot after state change: %v", err)
	}
	if got := third.Items[0].Session.Status; got != session.StatusRunning {
		t.Fatalf("status after state change = %q, want running", got)
	}
	if _, loads, _ := loader.calls(); loads != 2 {
		t.Fatalf("loads after state change = %d, want 2", loads)
	}

	// A pane-only change has no hook/storage fingerprint edge; the bounded
	// TTL picks it up on the next poll after the window ends.
	loader.mu.Lock()
	loader.snapshot = menuStatusSnapshot("sess-1", session.StatusIdle)
	loader.mu.Unlock()
	store.mu.Lock()
	store.lastRevisionCheck = time.Now().Add(-2 * memoryMenuRevisionCheckInterval)
	store.lastLiveRefresh = time.Now().Add(-memoryMenuLiveRefreshInterval - time.Second)
	store.mu.Unlock()
	fourth, err := store.LoadMenuSnapshot()
	if err != nil {
		t.Fatalf("LoadMenuSnapshot after TTL: %v", err)
	}
	if got := fourth.Items[0].Session.Status; got != session.StatusIdle {
		t.Fatalf("status after TTL = %q, want idle", got)
	}
	if _, loads, _ := loader.calls(); loads != 3 {
		t.Fatalf("loads after TTL = %d, want 3", loads)
	}

	// Explicit invalidation still forces a reload.
	store.InvalidateCache()
	if _, err := store.LoadMenuSnapshot(); err != nil {
		t.Fatalf("LoadMenuSnapshot after InvalidateCache: %v", err)
	}
	if _, loads, _ := loader.calls(); loads != 4 {
		t.Fatalf("loads after InvalidateCache = %d, want 4", loads)
	}
}

func TestMemoryMenuData_RevisionThrottleDoesNotExtendLiveDeadline(t *testing.T) {
	loader := &fingerprintMenuLoader{
		revision:    1,
		fingerprint: "hooks:waiting",
		snapshot:    menuStatusSnapshot("sess-1", session.StatusWaiting),
	}
	store := NewMemoryMenuData(loader)
	if _, err := store.LoadMenuSnapshot(); err != nil {
		t.Fatalf("initial LoadMenuSnapshot: %v", err)
	}

	// A pane-only change has no fingerprint edge. Simulate a fingerprint hit
	// 100ms before the live deadline: it advances lastRevisionCheck, so a
	// request after the 2s live deadline would hit the old outer fast path.
	loader.mu.Lock()
	loader.snapshot = menuStatusSnapshot("sess-1", session.StatusIdle)
	loader.mu.Unlock()
	store.mu.Lock()
	store.lastRevisionCheck = time.Now()
	store.lastLiveRefresh = time.Now().Add(-memoryMenuLiveRefreshInterval - 100*time.Millisecond)
	store.mu.Unlock()

	snapshot, err := store.LoadMenuSnapshot()
	if err != nil {
		t.Fatalf("LoadMenuSnapshot after live deadline: %v", err)
	}
	if got := snapshot.Items[0].Session.Status; got != session.StatusIdle {
		t.Fatalf("status after live deadline = %q, want idle (snapshot reload)", got)
	}
	if _, loads, _ := loader.calls(); loads != 2 {
		t.Fatalf("loads after live deadline = %d, want 2", loads)
	}
}

func TestMemoryMenuData_LiveFingerprintErrorIsCoalesced(t *testing.T) {
	loader := &fingerprintMenuLoader{
		revision:    1,
		fingerprint: "hooks:waiting",
		snapshot:    menuStatusSnapshot("sess-1", session.StatusWaiting),
	}
	store := NewMemoryMenuData(loader)
	if _, err := store.LoadMenuSnapshot(); err != nil {
		t.Fatal(err)
	}
	loader.mu.Lock()
	loader.fpErr = errors.New("fingerprint unavailable")
	loader.mu.Unlock()
	store.mu.Lock()
	store.lastRevisionCheck = time.Now().Add(-2 * memoryMenuRevisionCheckInterval)
	store.mu.Unlock()
	if snap, err := store.LoadMenuSnapshot(); err == nil || snap != nil {
		t.Fatalf("fingerprint failure = (%v, %v), want nil, error", snap, err)
	}
	_, loadsBefore, _ := loader.calls()
	if snap, err := store.LoadMenuSnapshot(); err == nil || snap != nil {
		t.Fatalf("cached fingerprint failure = (%v, %v), want nil, error", snap, err)
	}
	if _, loadsAfter, _ := loader.calls(); loadsAfter != loadsBefore {
		t.Fatalf("failure burst reloaded snapshot: %d -> %d", loadsBefore, loadsAfter)
	}
}
