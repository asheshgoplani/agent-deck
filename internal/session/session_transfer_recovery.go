package session

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// CheckTransferSnapshot refuses a downgrade or a loss of files between
// discovery and export. The harness may flush additional files on stop.
func CheckTransferSnapshot(info SessionTransferInfo, bundle *SessionTransferBundle) error {
	if CanonicalToolName(info.Tool) != bundle.Session.Tool || info.ProjectPath != bundle.Session.ProjectPath ||
		len(bundle.Artifacts) < info.ArtifactCount {
		return fmt.Errorf("source project, tool or conversation history changed during export")
	}
	if info.OpenCodeExport && (len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Kind != openCodeExportArtifact) {
		return fmt.Errorf("missing expected OpenCode chat export")
	}
	return nil
}

// ExportSessionTransferLocked runs under the CLI's source spawn lock. Recover
// here, before the caller can exit the process on an export or output error.
func ExportSessionTransferLocked(storage *Storage, inst *Instance, instances []*Instance, groups []*GroupData, info SessionTransferInfo, transferID string, stop bool, out io.Writer) (err error) {
	if info.Running {
		if !stop {
			return fmt.Errorf("cannot export a running source without stopping it")
		}
		generation := spawnGenerationSnapshot(inst.ID)
		defer func() {
			if err != nil {
				err = restoreFailedTransferLocked(storage, inst, generation, err)
			}
		}()
		if err := StopSessionForTransfer(storage, inst, info); err != nil {
			return err
		}
	}
	bundle, err := BuildSessionTransferBundle(storage, inst, instances, groups, info.Running, transferID)
	if err != nil {
		return err
	}
	if err := CheckTransferSnapshot(info, bundle); err != nil {
		return err
	}
	if stop {
		if err := RecordSessionTransferExport(storage, bundle, inst.Status); err != nil {
			return err
		}
	}
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(bundle); err != nil {
		return fmt.Errorf("encode session transfer bundle: %w", err)
	}
	return nil
}

func restoreFailedTransferLocked(storage *Storage, inst *Instance, generation uint64, cause error) error {
	if err := restartTransferSourceLocked(storage, inst, generation); err != nil {
		return fmt.Errorf("%w; could not restore source %q: %v", cause, inst.Title, err)
	}
	return fmt.Errorf("%w; source session %q is running again", cause, inst.Title)
}

func restartTransferSourceLocked(storage *Storage, inst *Instance, generation uint64) error {
	if spawnGenerationSnapshot(inst.ID) != generation {
		return fmt.Errorf("source generation changed")
	}
	if running, err := transferSourceRunning(inst); err != nil || running {
		return err
	}
	row, err := storage.GetDB().LoadInstanceByID(inst.ID)
	if err != nil {
		return err
	}
	if row == nil || row.ProjectPath != inst.ProjectPath || row.Tool != inst.Tool {
		return fmt.Errorf("source row changed or disappeared")
	}
	if err := inst.ValidateAccount(); err != nil {
		return err
	}
	if err := inst.startLocked(false); err != nil {
		return err
	}
	_, err = inst.writeRestartOutcome()
	return err
}

// RestoreTransferredSource only restarts the stopped generation this export
// actually interrupted. Never start a session supplied by the destination.
func RestoreTransferredSource(storage *Storage, id, transferID string) error {
	if !validTransferSessionID(id) || validateTransferID(transferID) != nil {
		return fmt.Errorf("invalid source or transfer id")
	}
	release, err := acquireInstanceSpawnLock(id)
	if err != nil {
		return err
	}
	defer release()
	row, err := storage.GetDB().LoadInstanceByID(id)
	if err != nil {
		return err
	}
	var extra struct {
		Export transferExportRecord `json:"transfer_export"`
	}
	if row == nil || json.Unmarshal(row.ToolData, &extra) != nil || extra.Export.ID != transferID ||
		!extra.Export.WasRunning || Status(row.Status) != StatusStopped {
		return fmt.Errorf("no matching stopped transfer to restore")
	}
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return err
	}
	inst := findTransferInstance(instances, id)
	if inst == nil {
		return fmt.Errorf("source session %q disappeared", id)
	}
	return restartTransferSourceLocked(storage, inst, extra.Export.Generation)
}

func (r *SSHRunner) restoreFailedTransfer(ctx context.Context, id, transferID string, cause error) error {
	// The import's context may already have expired.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	out, err := r.runBoundedNoStdin(ctx, 30*time.Second, transferControlOutputLimit,
		"session", "transfer-cleanup", id, transferID, "--restore", "--json")
	var result struct {
		Restored bool `json:"restored"`
	}
	if err != nil || decodeTransferJSON(out, &result) != nil || !result.Restored {
		return fmt.Errorf("%w; could not confirm restart of source %q on %s; check it manually", cause, id, r.name)
	}
	return fmt.Errorf("%w; source session %q restarted on %s", cause, id, r.name)
}
