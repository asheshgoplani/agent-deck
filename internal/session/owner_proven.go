package session

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
)

// Issue #3617 (round 5): the agent the hook handler last PROVED to be the
// instance's own Claude, in the instance's current launch receipt
// generation. The hook handler writes it on an owner verdict and reads it
// in two places:
//
//   - an UNKNOWN hook while that agent is still alive (same pid, same start
//     identity) is a child of a healthy session: it consumes nothing, as
//     before, but it marks no deferral (OwnerProvenAlive);
//   - the receipt's member refresh after a hand restart runs only when that
//     agent is GONE (its pid dead or its start identity another process's):
//     the pane's shell started a new process after the proven Claude
//     exited (RefreshLaunchReceiptPaneChild).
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

// OwnerProvenAlive reports whether the agent last proven to be the
// instance's own Claude, in the instance's current live receipt, is still
// running (same pid and start identity), with the receipt's leader still
// the process the spawn recorded.
func OwnerProvenAlive(instanceID string) bool {
	m, ok := loadOwnerProven(instanceID)
	if !ok {
		return false
	}
	r, err := LaunchReceiptForHook(instanceID)
	if err != nil || r == nil || !m.provenIn(r) || r.Provider != ownershipProber.Name() {
		return false
	}
	if boot, err := ownershipProber.BootID(); err != nil || boot != r.BootID {
		return false
	}
	if procowner.VerifyMember(ownershipProber, r.Leader).State != procowner.StateOwned {
		return false
	}
	return m.alive(ownershipProber)
}

// provenOwnerGone reports, for the receipt current (read under the store's
// lock), that an agent was proven the instance's own Claude in it and that
// agent is gone. The leader itself never counts: while it verifies it is
// alive, and when it is the agent the pane has no shell to restart in.
func provenOwnerGone(instanceID string, current *procowner.Receipt, prober procowner.Prober) bool {
	m, ok := loadOwnerProven(instanceID)
	if !ok || !m.provenIn(current) || m.PID == current.Leader.PID {
		return false
	}
	return !m.alive(prober)
}
