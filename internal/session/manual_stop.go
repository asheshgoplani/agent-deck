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

// ManualStopRecord is the durable sidecar recording that a user deliberately
// stopped a session (via Kill/KillAndWait or MarkStopped). It lets boot
// autostart distinguish an intentional stop from a reboot or crash whose dead
// pane was later classified as StatusStopped (for example, an OpenCode session
// inspected by the notify daemon after a reboot before autostart runs).
type ManualStopRecord struct {
	InstanceID string `json:"instance_id"`
	Timestamp  int64  `json:"ts"`
}

func manualStopDir() string {
	path, err := runtimeDataPath("manual-stop")
	if err != nil {
		return tempAgentDeckPath("runtime", "manual-stop")
	}
	return path
}

func validManualStopID(instanceID string) bool {
	if strings.TrimSpace(instanceID) == "" || instanceID == "." || instanceID == ".." {
		return false
	}
	return !strings.ContainsAny(instanceID, `/\`)
}

func manualStopRecordPath(instanceID string) string {
	return filepath.Join(manualStopDir(), instanceID+".json")
}

func writeManualStopRecord(rec ManualStopRecord) error {
	if !validManualStopID(rec.InstanceID) {
		return fmt.Errorf("invalid manual-stop instance id %q", rec.InstanceID)
	}
	if rec.Timestamp == 0 {
		rec.Timestamp = time.Now().Unix()
	}
	path := manualStopRecordPath(rec.InstanceID)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create manual-stop dir: %w", err)
	}
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() && fi.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(dir, 0o700)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manual-stop record: %w", err)
	}
	return safeio.SafeOverwrite(path, data, safeio.Options{Perm: 0o600, SkipBackup: true})
}

func clearManualStopRecord(instanceID string) {
	if !validManualStopID(instanceID) {
		return
	}
	_ = safeio.SafeRemove(manualStopRecordPath(instanceID), safeio.RemoveOptions{})
}

// MarkManuallyStopped durably marks this session as deliberately stopped.
// Best-effort: a write failure logs a warning and never blocks teardown.
func (i *Instance) MarkManuallyStopped() {
	if i == nil || !validManualStopID(i.ID) {
		return
	}
	if err := writeManualStopRecord(ManualStopRecord{
		InstanceID: i.ID,
		Timestamp:  time.Now().Unix(),
	}); err != nil {
		sessionLog.Warn("manual_stop_write_failed",
			slog.String("instance_id", i.ID),
			slog.String("error", err.Error()))
	}
}

// ClearManualStop removes any durable manual-stop marker for this session.
// Called whenever the session is started, respawned, or observed live again.
func (i *Instance) ClearManualStop() {
	if i == nil {
		return
	}
	clearManualStopRecord(i.ID)
}

// IsManuallyStopped reports whether a durable manual-stop marker exists for
// this session.
func (i *Instance) IsManuallyStopped() bool {
	if i == nil || !validManualStopID(i.ID) {
		return false
	}
	_, err := os.Stat(manualStopRecordPath(i.ID))
	return err == nil
}
