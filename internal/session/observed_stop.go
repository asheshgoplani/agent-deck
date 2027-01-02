package session

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/safeio"
)

// ObservedStopRecord is the durable sidecar recording that a session's
// persisted StatusStopped was merely observed by a status sweep (daemon or
// TUI) rather than caused by a deliberate stop, or was explicitly cleared for
// next-boot start by `autostart enable`.
//
// Binding the record to the instance's current spawn generation ensures it
// applies to at most one start: any later start advances the generation and
// removes the record, so any subsequent stop — even from an older agent-deck
// binary — fails closed and stays off across reboots.
type ObservedStopRecord struct {
	InstanceID     string `json:"instance_id"`
	SpawnGen       uint64 `json:"spawn_gen"`
	AllowCleanExit bool   `json:"allow_clean_exit,omitempty"`
	Timestamp      int64  `json:"ts"`
}

func observedStopDir() string {
	path, err := runtimeDataPath("observed-stop")
	if err != nil {
		return tempAgentDeckPath("runtime", "observed-stop")
	}
	return path
}

func validObservedStopID(instanceID string) bool {
	if strings.TrimSpace(instanceID) == "" || instanceID == "." || instanceID == ".." {
		return false
	}
	return !strings.ContainsAny(instanceID, `/\`)
}

func observedStopRecordPath(instanceID string) string {
	return filepath.Join(observedStopDir(), instanceID+".json")
}

func writeObservedStopRecord(rec ObservedStopRecord) error {
	if !validObservedStopID(rec.InstanceID) {
		return fmt.Errorf("invalid observed-stop instance id %q", rec.InstanceID)
	}
	if rec.Timestamp == 0 {
		rec.Timestamp = time.Now().Unix()
	}
	path := observedStopRecordPath(rec.InstanceID)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create observed-stop dir: %w", err)
	}
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() && fi.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(dir, 0o700)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal observed-stop record: %w", err)
	}
	return safeio.SafeOverwrite(path, data, safeio.Options{Perm: 0o600, SkipBackup: true})
}

func readObservedStopRecord(instanceID string) (*ObservedStopRecord, error) {
	if !validObservedStopID(instanceID) {
		return nil, nil
	}
	data, err := os.ReadFile(observedStopRecordPath(instanceID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var rec ObservedStopRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func clearObservedStopRecord(instanceID string) {
	if !validObservedStopID(instanceID) {
		return
	}
	_ = safeio.SafeRemove(observedStopRecordPath(instanceID), safeio.RemoveOptions{})
}

// RecordObservedStop durably marks that this session's persisted StatusStopped
// was observed after a vanished pane for spawnGen (not a deliberate stop).
// Ignored if a newer start has already advanced the spawn generation.
func (i *Instance) RecordObservedStop(spawnGen uint64) {
	if i == nil || !validObservedStopID(i.ID) {
		return
	}
	if spawnGenerationSnapshot(i.ID) != spawnGen {
		return
	}
	if err := writeObservedStopRecord(ObservedStopRecord{
		InstanceID: i.ID,
		SpawnGen:   spawnGen,
		Timestamp:  time.Now().Unix(),
	}); err != nil {
		sessionLog.Warn("observed_stop_write_failed",
			slog.String("instance_id", i.ID),
			slog.String("error", err.Error()))
	}
}

// AllowAutostartOnStopped records the user's explicit `autostart enable` on a
// currently stopped session so it starts at the next boot (overriding both a
// prior StatusStopped and a prior clean /exit hook for the current spawn
// generation). Any subsequent start or deliberate stop clears it.
func AllowAutostartOnStopped(instanceID string) error {
	if !validObservedStopID(instanceID) {
		return fmt.Errorf("invalid instance id %q", instanceID)
	}
	return writeObservedStopRecord(ObservedStopRecord{
		InstanceID:     instanceID,
		SpawnGen:       spawnGenerationSnapshot(instanceID),
		AllowCleanExit: true,
		Timestamp:      time.Now().Unix(),
	})
}

// ClearObservedStop removes any durable observed-stop marker for this session.
func (i *Instance) ClearObservedStop() {
	if i == nil {
		return
	}
	clearObservedStopRecord(i.ID)
}

// ObservedStopState reports whether this session has a valid observed-stop
// marker matching its current spawn generation (fail-closed: missing, corrupt,
// or stale-generation records return false, false), and whether an explicit
// `autostart enable` also authorized overriding a clean /exit hook.
func (i *Instance) ObservedStopState() (observed bool, allowCleanExit bool) {
	if i == nil || !validObservedStopID(i.ID) {
		return false, false
	}
	rec, err := readObservedStopRecord(i.ID)
	if err != nil || rec == nil {
		return false, false
	}
	if rec.SpawnGen != spawnGenerationSnapshot(i.ID) {
		return false, false
	}
	return true, rec.AllowCleanExit
}

// ConsumeObservedStop reports whether UpdateStatus observed this instance
// transition from a non-stopped status to StatusStopped (without a clean /exit
// hook), returning the pre-transition status and spawn generation captured
// before the probe, and clears the pending flag.
func (i *Instance) ConsumeObservedStop() (prev Status, spawnGen uint64, ok bool) {
	if i == nil {
		return "", 0, false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.observedStopPending {
		return "", 0, false
	}
	prev, spawnGen = i.observedStopPrevStatus, i.observedStopSpawnGen
	i.observedStopPending = false
	return prev, spawnGen, true
}
