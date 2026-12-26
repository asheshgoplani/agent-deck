package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// IsAntigravityHandoff recognizes only the explicit file-only target names.
// Keep these out of canonicalSwitchHarness, which enables lifecycle operations.
func IsAntigravityHandoff(target string) bool {
	switch strings.ToLower(strings.TrimSpace(target)) {
	case "agy", "antigravity":
		return true
	}
	return false
}

func (p *SwitchPreview) planAntigravityHandoff(inst *Instance, maxBytes int) {
	export, err := ExportPortableContext(inst, ContextExportOptions{SessionID: p.SourceSessionID, MaxBytes: maxBytes})
	if err != nil {
		p.Refusal = &SwitchRefusal{Code: "handoff-unavailable", Message: err.Error()}
		return
	}
	if !utf8.Valid(export.Payload) || strings.TrimSpace(string(export.Payload)) == "" {
		p.Refusal = &SwitchRefusal{Code: "handoff-unavailable", Message: "the projected text is empty or incomplete UTF-8, try a larger byte budget"}
		return
	}
	source := export.Manifest.Source
	p.SourceSessionID = source.SessionID
	p.HandoffPlan = &export.Manifest.Artifact
	p.handoffPrompt = transferredPrompt(export, source.Tool, p.TargetHarness, source.WorkingDir, source.Title, source.GroupPath)
	p.Warnings = append(p.Warnings, "file only, review the exported text for sensitive information before sharing it")
	if p.HandoffPlan.Truncated {
		p.Warnings = append(p.Warnings, "earlier conversation text was truncated")
	}
}

// WriteAntigravityHandoff rebuilds the preview under the source lock and
// rechecks ownership after export. It never accepts a caller's cached prompt.
func WriteAntigravityHandoff(cfg *UserConfig, source *Instance, target SwitchPreviewTarget, maxBytes int, path string, owner CrossHarnessSourceOwnershipValidator) (*ContextArtifact, error) {
	if source == nil || !validSwitchIdentity(source.ID) || !IsAntigravityHandoff(target.Harness) || owner == nil {
		return nil, fmt.Errorf("Antigravity handoff requires a valid source, target and ownership validator")
	}
	lock, err := acquireHarnessSwitchSourceLock(source.ID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSwitchBusy, err)
	}
	defer lock.Release()

	snapshot, err := owner.ValidateCrossHarnessSource(source)
	if err != nil {
		return nil, fmt.Errorf("verify handoff source: %w", err)
	}
	p := PreviewSwitchWithMaxBytesAndSnapshot(cfg, source, target, maxBytes, &snapshot)
	if p.Refusal != nil {
		return nil, fmt.Errorf("handoff refused [%s]: %s", p.Refusal.Code, p.Refusal.Message)
	}
	if p.Execution != ExecutionHandoffOnly || p.HandoffPlan == nil || len(p.handoffPrompt) == 0 {
		return nil, fmt.Errorf("missing Antigravity handoff plan")
	}
	snapshot, err = owner.ValidateCrossHarnessSource(source)
	if err != nil {
		return nil, fmt.Errorf("recheck handoff source: %w", err)
	}
	if refusal := refusalForCrossHarnessSource(source, &snapshot); refusal != nil {
		return nil, fmt.Errorf("handoff refused [%s]: %s", refusal.Code, refusal.Message)
	}
	if err := publishHandoff(path, p.handoffPrompt); err != nil {
		return nil, fmt.Errorf("write handoff: %w", err)
	}
	return p.HandoffPlan, nil
}

// Publish a complete, private file without following or replacing an existing
// destination entry. A concurrent writer loses the link race cleanly.
func publishHandoff(path string, prompt []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".agent-deck-handoff-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(f.Name())) }()
	_, err = f.Write(prompt)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}
