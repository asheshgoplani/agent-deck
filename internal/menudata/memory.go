package menudata

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// MenuSessionState is a lightweight status/tool update for one session.
type MenuSessionState struct {
	Status         session.Status
	Tool           string
	Acknowledged   bool
	AcknowledgedAt time.Time
	VisitExact     bool
	GatewayDown    bool
	// LatestPrompt is the session's latest prompt preview. The status pass
	// refreshes it from the transcript between full snapshot publishes.
	LatestPrompt string
}

// MemoryMenuData stores one menu snapshot for web mode.
// SetSnapshot gives snapshot ownership to the in-process publisher.
// A fallback-owned snapshot uses a storage revision to find external changes.
type MemoryMenuData struct {
	// mu guards the snapshot and all fields that describe its storage revision.
	// A fallback load holds this mutex to give all callers one complete snapshot.
	mu                   sync.Mutex
	snapshot             *MenuSnapshot
	fallback             MenuDataLoader
	snapshotFromFallback bool
	fallbackRevision     int64
	lastRevisionCheck    time.Time
	lastFallbackError    error

	// published holds the last complete snapshot without needing mu. It lets
	// callers that only need a session lookup (the terminal websocket) skip
	// waiting behind an inline fallback reload. InvalidateCache clears it:
	// a mutation (restart, start) can recreate the tmux session under a new
	// name, so a lookup that misses it must read storage (ResolveMenuSession)
	// until the next complete snapshot is published.
	published atomic.Pointer[MenuSnapshot]
}

const (
	memoryMenuRevisionCheckInterval  = time.Second
	memoryMenuConsistentLoadAttempts = 3
)

// MenuDataRevisionLoader gives the revision of persisted menu data.
// Each persisted menu change must update this revision. MemoryMenuData
// detects it on its fallback with a type assertion, so implementers should
// assert it at compile time (var _ MenuDataRevisionLoader = ...).
type MenuDataRevisionLoader interface {
	MenuDataRevision() (int64, error)
}

// LiveStateMenuDataLoader marks fallbacks whose snapshots include process state
// that can change without a persisted menu-data revision. MemoryMenuData
// detects it on its fallback with a type assertion; if an implementer's method
// stops matching, live refresh silently turns off, so implementers should
// assert it at compile time (var _ LiveStateMenuDataLoader = ...).
type LiveStateMenuDataLoader interface {
	RefreshesLiveState() bool
}

// NewMemoryMenuData creates an in-memory menu data store.
func NewMemoryMenuData(fallback MenuDataLoader) *MemoryMenuData {
	return &MemoryMenuData{
		fallback: fallback,
	}
}

// LoadMenuSnapshot returns the latest complete snapshot. It rate-limits
// storage checks and live-state reloads for fallback-owned snapshots.
func (m *MemoryMenuData) LoadMenuSnapshot() (snapshot *MenuSnapshot, err error) {
	if m == nil {
		return nil, fmt.Errorf("menu snapshot is unavailable")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Coalesce failed reads as well as successful revision checks. Keep the
	// error visible during the retry interval instead of serving stale data
	// as a successful refresh. Explicit invalidation or publishing resets it.
	if m.lastFallbackError != nil && time.Since(m.lastRevisionCheck) < memoryMenuRevisionCheckInterval {
		return nil, m.lastFallbackError
	}
	defer func() {
		m.lastFallbackError = err
		if err != nil {
			m.lastRevisionCheck = time.Now()
		}
	}()

	if m.snapshot == nil {
		return m.loadFallbackSnapshotLocked()
	}
	if !m.snapshotFromFallback {
		return cloneMenuSnapshot(m.snapshot), nil
	}

	revisionLoader, ok := m.fallback.(MenuDataRevisionLoader)
	if !ok || time.Since(m.lastRevisionCheck) < memoryMenuRevisionCheckInterval {
		return cloneMenuSnapshot(m.snapshot), nil
	}
	if liveState, ok := m.fallback.(LiveStateMenuDataLoader); ok && liveState.RefreshesLiveState() {
		return m.loadFallbackSnapshotLocked()
	}

	revision, err := revisionLoader.MenuDataRevision()
	if err != nil {
		return nil, fmt.Errorf("load menu data revision: %w", err)
	}
	m.lastRevisionCheck = time.Now()
	if revision == m.fallbackRevision {
		return cloneMenuSnapshot(m.snapshot), nil
	}

	return m.loadFallbackSnapshotLocked()
}

// loadFallbackSnapshotLocked loads one snapshot with a stable storage revision.
// The caller must hold m.mu.
func (m *MemoryMenuData) loadFallbackSnapshotLocked() (*MenuSnapshot, error) {
	if m.fallback == nil {
		return nil, fmt.Errorf("menu snapshot is unavailable")
	}

	revisionLoader, versioned := m.fallback.(MenuDataRevisionLoader)
	if !versioned {
		snapshot, err := m.fallback.LoadMenuSnapshot()
		if err != nil {
			return nil, err
		}
		m.setFallbackSnapshotLocked(snapshot, 0)
		return cloneMenuSnapshot(m.snapshot), nil
	}

	revision, err := revisionLoader.MenuDataRevision()
	if err != nil {
		return nil, fmt.Errorf("load menu data revision: %w", err)
	}
	for attempt := 0; attempt < memoryMenuConsistentLoadAttempts; attempt++ {
		snapshot, err := m.fallback.LoadMenuSnapshot()
		if err != nil {
			return nil, err
		}
		after, err := revisionLoader.MenuDataRevision()
		if err != nil {
			return nil, fmt.Errorf("load menu data revision: %w", err)
		}
		if revision == after {
			m.setFallbackSnapshotLocked(snapshot, after)
			return cloneMenuSnapshot(m.snapshot), nil
		}
		revision = after
	}

	return nil, fmt.Errorf("menu data changed during %d consecutive snapshot loads", memoryMenuConsistentLoadAttempts)
}

func (m *MemoryMenuData) setFallbackSnapshotLocked(snapshot *MenuSnapshot, revision int64) {
	m.snapshot = cloneMenuSnapshot(snapshot)
	m.snapshotFromFallback = true
	m.fallbackRevision = revision
	m.lastRevisionCheck = time.Now()
	m.published.Store(cloneMenuSnapshot(m.snapshot))
}

// CachedMenuSnapshot returns the last published snapshot without taking the
// mutex, so it never waits on a fallback reload. It may be stale and returns
// nil before the first load. Callers must treat it as read-only.
func (m *MemoryMenuData) CachedMenuSnapshot() *MenuSnapshot {
	if m == nil {
		return nil
	}
	return m.published.Load()
}

// ResolveMenuSession delegates to the storage fallback without waiting on a
// snapshot refresh. Fallback is set once by NewMemoryMenuData.
func (m *MemoryMenuData) ResolveMenuSession(id string) (*MenuSession, string, error) {
	if m != nil {
		if resolver, ok := m.fallback.(MenuSessionResolver); ok {
			return resolver.ResolveMenuSession(id)
		}
	}
	return resolveMenuSessionFromSnapshot(m, id)
}

// LoadArchivedMenuSnapshot returns archived sessions from the storage fallback.
func (m *MemoryMenuData) LoadArchivedMenuSnapshot() (*MenuSnapshot, error) {
	if m == nil || m.fallback == nil {
		return nil, fmt.Errorf("menu snapshot is unavailable")
	}
	if loader, ok := m.fallback.(interface {
		LoadArchivedMenuSnapshot() (*MenuSnapshot, error)
	}); ok {
		return loader.LoadArchivedMenuSnapshot()
	}
	return nil, fmt.Errorf("archived session list is not available")
}

// InvalidateCache clears the cached snapshot so the next call to
// LoadMenuSnapshot reloads from the fallback storage-backed loader.
// Used after mutations in headless (--no-tui) mode to ensure the menu
// reflects the current persisted state on the next fetch.
func (m *MemoryMenuData) InvalidateCache() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.snapshot = nil
	m.snapshotFromFallback = false
	m.fallbackRevision = 0
	m.lastRevisionCheck = time.Time{}
	m.lastFallbackError = nil
	m.published.Store(nil)
	m.mu.Unlock()
}

// SetSnapshot replaces the stored menu snapshot.
func (m *MemoryMenuData) SetSnapshot(snapshot *MenuSnapshot) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.snapshot = cloneMenuSnapshot(snapshot)
	m.snapshotFromFallback = false
	m.fallbackRevision = 0
	m.lastRevisionCheck = time.Time{}
	m.lastFallbackError = nil
	m.published.Store(cloneMenuSnapshot(m.snapshot))
	m.mu.Unlock()
}

// UpdateSessionStates updates status, tool and latest-prompt fields in place
// for existing sessions.
func (m *MemoryMenuData) UpdateSessionStates(states map[string]MenuSessionState, generatedAt time.Time) {
	if m == nil || len(states) == 0 {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.snapshot == nil {
		return
	}

	for i := range m.snapshot.Items {
		item := &m.snapshot.Items[i]
		if item.Type != MenuItemTypeSession || item.Session == nil {
			continue
		}
		state, ok := states[item.Session.ID]
		if !ok {
			continue
		}

		item.Session.Status = state.Status
		item.Session.Acknowledged = state.Acknowledged
		item.Session.AcknowledgedAt = state.AcknowledgedAt
		item.Session.VisitExact = state.VisitExact
		item.Session.GatewayDown = state.GatewayDown
		item.Session.LatestPrompt = state.LatestPrompt
		if state.Tool != "" {
			item.Session.Tool = state.Tool
		}
	}

	if generatedAt.IsZero() {
		generatedAt = time.Now()
	}
	m.snapshot.GeneratedAt = generatedAt.UTC()
}

func cloneMenuSnapshot(snapshot *MenuSnapshot) *MenuSnapshot {
	if snapshot == nil {
		return nil
	}

	cloned := *snapshot
	cloned.Items = make([]MenuItem, len(snapshot.Items))

	for i, item := range snapshot.Items {
		cloned.Items[i] = item
		if item.Group != nil {
			groupCopy := *item.Group
			cloned.Items[i].Group = &groupCopy
		}
		if item.Session != nil {
			sessionCopy := *item.Session
			cloned.Items[i].Session = &sessionCopy
		}
	}

	return &cloned
}
