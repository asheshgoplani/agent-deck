package session

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// The destination records what it verified, in the same commit as the row.
// A lost reply or a retry must not authorize deletion from a stale receipt
// after the chat was removed or changed on the destination.
type transferFileProof struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Digest string `json:"digest"`
}

func transferDigest(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (p transferFileProof) verify(inst *Instance, home string) error {
	if p.Kind == openCodeExportArtifact {
		if inst.Tool != "opencode" || p.Path != inst.OpenCodeSessionID+".json" {
			return fmt.Errorf("destination OpenCode binding changed")
		}
		return verifyOpenCodeTransfer(inst, inst.ProjectPath, p.Digest)
	}
	root, err := transferArtifactRoot(inst, p.Kind, home)
	if err != nil {
		return err
	}
	rel, err := cleanTransferRelPath(p.Path)
	if err != nil {
		return err
	}
	path := filepath.Join(root, rel)
	if err := transferPathInsideRoot(root, path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxTransferArtifactBytes {
		return fmt.Errorf("invalid destination transcript %q", p.Path)
	}
	file, err := os.Open(path) // #nosec G304 -- checked local artifact root and relative path
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(file, maxTransferArtifactBytes+1)); err != nil {
		return err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != p.Digest {
		return fmt.Errorf("destination transcript %q differs from the imported history", p.Path)
	}
	if p.Kind == "pi" {
		id, err := readValidatedPiSessionHeader(path, inst.EffectiveWorkingDir(), false)
		if err != nil || id != inst.PiSessionID {
			return fmt.Errorf("Pi transcript identity mismatch")
		}
	}
	return nil
}

func verifyTransferManifest(storage *Storage, id string, data json.RawMessage) (int, error) {
	var recorded struct {
		Manifest []transferFileProof `json:"transfer_manifest"`
	}
	if err := json.Unmarshal(data, &recorded); err != nil {
		return 0, err
	}
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return 0, err
	}
	inst := findTransferInstance(instances, id)
	if inst == nil {
		return 0, fmt.Errorf("destination session %q disappeared", id)
	}
	if err := requireTransferHistory(inst.Tool, len(recorded.Manifest)); err != nil {
		return 0, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return 0, err
	}
	for _, p := range recorded.Manifest {
		if err := p.verify(inst, home); err != nil {
			return 0, fmt.Errorf("verify destination history: %w", err)
		}
	}
	return len(recorded.Manifest), nil
}

func verifyTransferReceipt(bundle *SessionTransferBundle, fingerprint string, result *SessionTransferResult) error {
	if result == nil || !result.Success || result.ID != bundle.Session.ID || result.TransferID != bundle.TransferID {
		return fmt.Errorf("destination did not acknowledge the requested session and transfer")
	}
	if err := checkTransferFingerprint(bundle.TransferID, fingerprint, result.Fingerprint); err != nil {
		return err
	}
	if result.Artifacts != len(bundle.Artifacts) {
		return fmt.Errorf("destination acknowledged %d conversation files, expected %d", result.Artifacts, len(bundle.Artifacts))
	}
	return nil
}
