package session

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
)

// Issue #3617 (round 5): the agent the hook handler last PROVED to be the
// instance's own Claude, in the instance's current launch receipt
// generation. The hook handler writes it on an owner verdict (only when it
// changes) and reads it for one thing: an UNKNOWN hook whose path runs
// through that agent while it is still alive (same pid, same start
// identity), or that has left the pane's process tree, is a child of a
// healthy session. It consumes nothing, as before, but it marks no
// deferral (ProvenOwnerAlive). Any other unknown hook (a Claude started by
// hand in the pane's shell, also while the proven one is suspended or in
// the background) defers visibly.
//
// Round 6: the marker never makes a process an owner. The receipt's member
// refresh it once gated was removed: a child of the proven Claude could
// open that gate (a spawn-window member under a pane root that marks
// nothing, or an orphan re-parented to a subreaper pane root).
//
// It names a receipt generation and its leader, so a marker from another
// spawn (a restart through agent-deck writes a new generation) proves
// nothing. Written with WriteHookMarker (atomic, 0600, no symlink
// followed), read with ReadHookMarker (bounded, regular file only).

// OwnerProvenSuffix names the marker file in the hooks dir.
const OwnerProvenSuffix = ".owner-proven"

const maxOwnerProvenBytes = 512

// ownerProven is the marker's content.
type ownerProven struct {
	// Generation and Leader ("pid/start") name the receipt it was proven in.
	Generation uint64 `json:"generation"`
	Leader     string `json:"leader"`
	// PID and StartID name the proven agent.
	PID     int    `json:"pid"`
	StartID string `json:"start_id"`
}

func ownerProvenPath(instanceID string) string {
	return filepath.Join(GetHooksDir(), instanceID+OwnerProvenSuffix)
}

func loadOwnerProven(instanceID string) (ownerProven, bool) {
	if !validTurnOriginID(instanceID) {
		return ownerProven{}, false
	}
	data, err := ReadHookMarker(ownerProvenPath(instanceID), maxOwnerProvenBytes)
	if err != nil {
		return ownerProven{}, false
	}
	var m ownerProven
	if json.Unmarshal(data, &m) != nil || m.PID <= 1 || m.StartID == "" || m.Leader == "" {
		return ownerProven{}, false
	}
	return m, true
}

// provenIn reports whether the marker was written for receipt r.
func (m ownerProven) provenIn(r *procowner.Receipt) bool {
	return r != nil && m.Generation == r.Generation && m.Leader == r.Leader.Key()
}

// alive reports whether the proven agent is still the same process.
func (m ownerProven) alive(prober procowner.Prober) bool {
	info, err := prober.Inspect(m.PID)
	return err == nil && info.PID == m.PID && info.StartID == m.StartID && !info.IsZombie()
}

// RecordOwnerProven records pid, the agent an owner verdict was credited to,
// as the instance's proven own Claude in receipt r. It writes only when the
// marker changes.
func RecordOwnerProven(instanceID string, r *procowner.Receipt, pid int) error {
	if !validTurnOriginID(instanceID) || r == nil || pid <= 1 {
		return nil
	}
	info, err := ownershipProber.Inspect(pid)
	if err != nil || info.PID != pid || info.StartID == "" {
		return nil //nolint:nilerr // nothing provable to record
	}
	m := ownerProven{Generation: r.Generation, Leader: r.Leader.Key(), PID: pid, StartID: info.StartID}
	if cur, ok := loadOwnerProven(instanceID); ok && cur == m {
		return nil
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(GetHooksDir(), 0o700); err != nil {
		return err
	}
	return WriteHookMarker(ownerProvenPath(instanceID), data)
}

// ProvenOwnerAlive reports whether the agent last proven to be the
// instance's own Claude, in the instance's current live receipt, is still
// running (same pid and start identity), with the receipt's leader still
// the process the spawn recorded, and names its pid.
func ProvenOwnerAlive(instanceID string) (int, bool) {
	m, ok := loadOwnerProven(instanceID)
	if !ok {
		return 0, false
	}
	r, err := LaunchReceiptForHook(instanceID)
	if err != nil || r == nil || !m.provenIn(r) || r.Provider != ownershipProber.Name() {
		return 0, false
	}
	if boot, err := ownershipProber.BootID(); err != nil || boot != r.BootID {
		return 0, false
	}
	if procowner.VerifyMember(ownershipProber, r.Leader).State != procowner.StateOwned {
		return 0, false
	}
	if !m.alive(ownershipProber) {
		return 0, false
	}
	return m.PID, true
}
