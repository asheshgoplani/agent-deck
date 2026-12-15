package ui

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

var watcherLog = logging.ForComponent(logging.CompStorage)

const pollInterval = 2 * time.Second

// StorageWatcher observes committed material registry changes on a dedicated
// live SQLite connection. Own writes are conservatively reloaded too.
//
// Runtime observation writes (status, last_accessed, tool_data.last_activity_at,
// tool_data.hook_lag) are separated from structural registry changes (identity,
// lifecycle, membership, config, groups, and any unknown tool_data keys) so the
// TUI can apply observation-only updates in place without reconstructing the
// entire session registry (issue #3420).
type StorageWatcher struct {
	observer          *statedb.RegistryObserver
	reloadCh          chan struct{}
	closeCh           chan struct{}
	closeOnce         sync.Once
	mu                sync.Mutex
	acknowledged      *statedb.RegistrySnapshotResult
	scannedVersion    int64
	scannedEpoch      uint64
	pending           bool
	pendingObs        *statedb.RegistrySnapshotResult
	pendingObsVersion int64
	pendingObsEpoch   uint64
	// pendingObsAcks is the acknowledged column ("seen" mark) per instance ID,
	// read together with pendingObs. The mark lives outside the registry
	// snapshot, but the in-place apply needs it to treat a waiting row as the
	// full load does (issue #3420).
	pendingObsAcks map[string]bool
	// pendingObsAckAt is the acknowledged_at column (the visit time) per
	// instance ID, read with pendingObsAcks: the in-place apply orders an
	// observed row against a turn held as unseen by it.
	pendingObsAckAt map[string]time.Time
	sequence        uint64
	closed          bool
}

type storageLoadTicket struct {
	sequence                uint64
	before, after           int64
	beforeEpoch, afterEpoch uint64
}

func NewStorageWatcher(db *statedb.StateDB) (*StorageWatcher, error) {
	if db == nil {
		return nil, nil
	}
	observer, err := db.NewRegistryObserver()
	if err != nil {
		return nil, err
	}
	snapshot, _, after, err := observer.Snapshot()
	if err != nil {
		_ = observer.Close()
		return nil, err
	}
	_, epoch, err := observer.Probe()
	if err != nil {
		_ = observer.Close()
		return nil, err
	}
	return &StorageWatcher{
		observer:       observer,
		reloadCh:       make(chan struct{}, 1),
		closeCh:        make(chan struct{}),
		acknowledged:   snapshot,
		scannedVersion: after,
		scannedEpoch:   epoch,
		pending:        true,
	}, nil
}
func (sw *StorageWatcher) Start() { go sw.pollLoop() }
func (sw *StorageWatcher) pollLoop() {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-sw.closeCh:
			return
		case <-ticker.C:
			sw.checkAndNotify()
		}
	}
}
func (sw *StorageWatcher) signalLocked() {
	if sw.closed {
		return
	}
	select {
	case sw.reloadCh <- struct{}{}:
	default:
	}
}
func (sw *StorageWatcher) checkAndNotify() {
	version, epoch, err := sw.observer.Probe()
	if err != nil {
		watcherLog.Debug("watcher_poll_failed", slog.String("error", err.Error()))
		sw.mu.Lock()
		sw.pending = true
		sw.pendingObs = nil
		sw.signalLocked()
		sw.mu.Unlock()
		return
	}
	sw.mu.Lock()
	closed := sw.closed
	sameVersion := version == sw.scannedVersion && epoch == sw.scannedEpoch
	if closed {
		sw.mu.Unlock()
		return
	}
	if sameVersion && !sw.pending && sw.pendingObs == nil {
		sw.mu.Unlock()
		return
	}
	if sameVersion && !sw.pending && sw.pendingObs != nil {
		sw.signalLocked()
		sw.mu.Unlock()
		return
	}
	sw.mu.Unlock()

	// Rows and the acknowledged column come from one read transaction, so the
	// in-place apply never pairs a row with a seen mark from a later commit
	// (#3425 review N1).
	snapshot, statuses, before, after, err := sw.observer.SnapshotWithStatuses()
	// A heartbeat can advance data_version during the first poll without
	// changing a single row. Confirm once on a stable read. Keep the full
	// reload fallback on any change, read error or further overlap.
	if err == nil && before != after {
		next, nextStatuses, start, end, readErr := sw.observer.SnapshotWithStatuses()
		if readErr == nil && start == end && reflect.DeepEqual(snapshot, next) && reflect.DeepEqual(statuses, nextStatuses) {
			before, after = start, end
		}
	}
	acks := acknowledgedByID(statuses)
	ackAt := acknowledgedAtByID(statuses)
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if sw.closed {
		return
	}
	if err != nil {
		sw.pending = true
		sw.pendingObs = nil
		sw.signalLocked()
		return
	}
	sw.scannedVersion = after
	sw.scannedEpoch = epoch
	if before != after || sw.acknowledged == nil || !snapshotsStructurallyEqual(snapshot, sw.acknowledged) {
		sw.pending = true
		sw.pendingObs = nil
	} else if !reflect.DeepEqual(snapshot, sw.acknowledged) {
		if !sw.pending {
			sw.pendingObs = snapshot
			sw.pendingObsAcks = acks
			sw.pendingObsAckAt = ackAt
			sw.pendingObsVersion = after
			sw.pendingObsEpoch = epoch
		}
		sw.signalLocked()
		return
	}
	if sw.pending {
		sw.signalLocked()
	}
}

// peekPending reports the pending work classified by checkAndNotify without
// touching the observer connection lock.
func (sw *StorageWatcher) peekPending() (fullReload bool, obs *statedb.RegistrySnapshotResult, acks map[string]bool, version int64, epoch uint64) {
	fullReload, obs, acks, _, version, epoch = sw.peekPendingWithVisits()
	return
}

// peekPendingWithVisits is peekPending plus the visit time per instance ID,
// read with the same lock.
func (sw *StorageWatcher) peekPendingWithVisits() (fullReload bool, obs *statedb.RegistrySnapshotResult, acks map[string]bool, ackAt map[string]time.Time, version int64, epoch uint64) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.pending, sw.pendingObs, sw.pendingObsAcks, sw.pendingObsAckAt, sw.pendingObsVersion, sw.pendingObsEpoch
}

// acknowledgedByID extracts the acknowledged column (the full load's source
// for the "seen" mark) per instance ID.
func acknowledgedByID(statuses map[string]statedb.StatusRow) map[string]bool {
	if statuses == nil {
		return nil
	}
	acks := make(map[string]bool, len(statuses))
	for id, row := range statuses {
		acks[id] = row.Acknowledged
	}
	return acks
}

// acknowledgedAtByID extracts the acknowledged_at column (the visit time)
// per instance ID.
func acknowledgedAtByID(statuses map[string]statedb.StatusRow) map[string]time.Time {
	if statuses == nil {
		return nil
	}
	ackAt := make(map[string]time.Time, len(statuses))
	for id, row := range statuses {
		ackAt[id] = row.AcknowledgedAt
	}
	return ackAt
}

// acknowledgeObservation advances acknowledged to snap after Home applies an
// observation-only update in place. If a structural invalidation or a newer
// observation snapshot arrived in the meantime, it leaves the newer pending
// state intact and re-signals so nothing is lost.
func (sw *StorageWatcher) acknowledgeObservation(snap *statedb.RegistrySnapshotResult, version int64, epoch uint64) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if sw.closed {
		return
	}
	if sw.pending || sw.pendingObs != snap {
		if sw.pending || sw.pendingObs != nil {
			sw.signalLocked()
		}
		return
	}
	sw.acknowledged = snap
	sw.pendingObs = nil
	sw.scannedVersion = version
	sw.scannedEpoch = epoch
}

func (sw *StorageWatcher) ReloadChannel() <-chan struct{} { return sw.reloadCh }

// NotifySave remains compatible with callers. Intent is not commit provenance;
// it never suppresses unrelated writes.
func (sw *StorageWatcher) NotifySave() {}
func (sw *StorageWatcher) TriggerReload() {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	sw.pending = true
	sw.pendingObs = nil
	sw.signalLocked()
}
func (sw *StorageWatcher) issueLoad() storageLoadTicket {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	sw.sequence++
	return storageLoadTicket{sequence: sw.sequence}
}

func (sw *StorageWatcher) probeLoad(ticket storageLoadTicket) (storageLoadTicket, error) {
	version, epoch, err := sw.observer.Probe()
	ticket.beforeEpoch = epoch
	ticket.before = version
	return ticket, err
}
func (sw *StorageWatcher) endLoad(ticket storageLoadTicket) (storageLoadTicket, error) {
	version, epoch, err := sw.observer.Probe()
	ticket.afterEpoch = epoch
	ticket.after = version
	return ticket, err
}
func (sw *StorageWatcher) current(ticket storageLoadTicket) bool {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return !sw.closed && ticket.sequence == sw.sequence
}

func (sw *StorageWatcher) acknowledgeWithSignal(ticket storageLoadTicket, snapshot *statedb.RegistrySnapshotResult, success, emitSignal bool) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if sw.closed || ticket.sequence != sw.sequence {
		return
	}
	if !success || snapshot == nil {
		sw.pending = true
		sw.pendingObs = nil
		return
	}
	sw.acknowledged = snapshot
	sw.pendingObs = nil
	// Never acknowledge a version observed after the load's own boundary.
	// Within the same connection epoch, SQLite data_version is monotonic: a
	// load whose stable boundary (before == after) is at or newer than
	// scannedVersion already includes everything previously scanned.
	sw.pending = ticket.before != ticket.after || ticket.beforeEpoch != ticket.afterEpoch || sw.scannedEpoch != ticket.beforeEpoch || sw.scannedVersion > ticket.before
	sw.scannedVersion = ticket.before
	sw.scannedEpoch = ticket.beforeEpoch
	if sw.pending && emitSignal {
		sw.signalLocked()
	}
}
func (sw *StorageWatcher) Warning() string { return "" }
func (sw *StorageWatcher) Close() error {
	var err error
	sw.closeOnce.Do(func() { sw.mu.Lock(); sw.closed = true; close(sw.closeCh); sw.mu.Unlock(); err = sw.observer.Close() })
	return err
}

// snapshotsStructurallyEqual reports whether a and b have identical groups and
// identical structural fields for every instance row (in order). Only the
// explicitly typed runtime observation fields (Status, LastAccessed,
// tool_data.last_activity_at, tool_data.hook_lag) are excluded; every identity,
// lifecycle, membership, config, native-binding, spawn, group, and unknown
// tool_data field is compared conservatively.
func snapshotsStructurallyEqual(a, b *statedb.RegistrySnapshotResult) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if len(a.Groups) != len(b.Groups) || len(a.Instances) != len(b.Instances) {
		return false
	}
	if !reflect.DeepEqual(a.Groups, b.Groups) {
		return false
	}
	for i := range a.Instances {
		if !instanceRowsStructurallyEqual(a.Instances[i], b.Instances[i]) {
			return false
		}
	}
	return true
}

func instanceRowsStructurallyEqual(a, b *statedb.InstanceRow) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.ID != b.ID ||
		a.Title != b.Title ||
		a.ProjectPath != b.ProjectPath ||
		a.GroupPath != b.GroupPath ||
		a.Order != b.Order ||
		a.Command != b.Command ||
		a.Wrapper != b.Wrapper ||
		a.Tool != b.Tool ||
		a.TmuxSession != b.TmuxSession ||
		a.TmuxSocketName != b.TmuxSocketName ||
		!a.CreatedAt.Equal(b.CreatedAt) ||
		a.ParentSessionID != b.ParentSessionID ||
		a.IsConductor != b.IsConductor ||
		a.NoTransitionNotify != b.NoTransitionNotify ||
		a.TitleLocked != b.TitleLocked ||
		a.AutoName != b.AutoName ||
		a.AutoNameDescription != b.AutoNameDescription ||
		a.WorktreePath != b.WorktreePath ||
		a.WorktreeRepo != b.WorktreeRepo ||
		a.WorktreeBranch != b.WorktreeBranch ||
		a.Account != b.Account ||
		a.Pin != b.Pin ||
		!a.ArchivedAt.Equal(b.ArchivedAt) {
		return false
	}
	return toolDataStructurallyEqual(a.ToolData, b.ToolData)
}

// toolDataStructurallyEqual compares two tool_data JSON blobs ignoring only
// the explicitly typed runtime observation keys ("last_activity_at",
// "hook_lag"). Unknown keys and malformed JSON are handled conservatively:
// any unknown key difference or malformed-JSON byte difference returns false.
func toolDataStructurallyEqual(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	ma, okA := decodeToolDataMap(a)
	mb, okB := decodeToolDataMap(b)
	if !okA || !okB {
		return false
	}
	delete(ma, "last_activity_at")
	delete(ma, "hook_lag")
	delete(mb, "last_activity_at")
	delete(mb, "hook_lag")
	return reflect.DeepEqual(ma, mb)
}

func decodeToolDataMap(raw json.RawMessage) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{}, true
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	// Reject trailing garbage after the root JSON object.
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return nil, false
	}
	return m, true
}

// extractRawToolDataField returns the raw JSON value for key inside td, or nil
// when absent or malformed.
func extractRawToolDataField(td json.RawMessage, key string) json.RawMessage {
	if len(td) == 0 {
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(td, &m); err != nil {
		return nil
	}
	return m[key]
}
