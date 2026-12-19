package session

import (
	"fmt"
	"path/filepath"
	"sync/atomic"
)

// claudeSwitchResume binds a same-account restart to the running conversation.
// Store resolved roots because the old scratch symlink disappears at stop.
type claudeSwitchResume struct {
	id, sourceRoot, targetRoot string
	sha256                     string // final transcript after the old process has stopped
	built                      atomic.Bool
}

func (p *claudeSwitchResume) verifiedDigest(inst *Instance) (string, error) {
	if inst.recordedClaudeSessionID() != p.id || inst.IsForkAwaitingStart {
		return "", fmt.Errorf("the session no longer owns the requested conversation")
	}
	if explicit, ok := inst.explicitClaudeSessionID(); ok && explicit != p.id {
		return "", fmt.Errorf("the launch command selects another Claude session ID")
	}
	if !inst.resumeRunsCustomCommand() && GetClaudeCommandForInstance(inst) != "claude" {
		return "", fmt.Errorf("the configured command controls its own Claude config directory")
	}
	if p.sourceRoot == "" || p.targetRoot == "" || claudeProjectsRoot(GetClaudeConfigDirForInstance(inst)) != p.targetRoot {
		return "", fmt.Errorf("cannot verify both transcript stores for %s", p.id)
	}
	if scratch := inst.WorkerScratchConfigDir; scratch != "" {
		if real, err := filepath.EvalSymlinks(scratch); err == nil && isPathWithin(real, p.sourceRoot) {
			return "", fmt.Errorf("the transcript store is inside the temporary scratch directory")
		}
	}
	// The ordinary resume check can import missing data from another
	// profile. Preflight must be read-only and use only these two stores.
	keys := claudeProjectKeyCandidates(inst.EffectiveWorkingDir())
	dest, err := claudeTranscriptCopiesFromProjects(p.targetRoot, keys, p.id, "destination")
	if err != nil {
		return "", err
	}
	if len(dest) == 0 || !sessionHasConversationData(inst, p.id) {
		return "", fmt.Errorf("destination has no resumable transcript for %s", p.id)
	}
	if err := validateClaudeHandoffTranscript(dest[0].Path, p.id); err != nil {
		return "", err
	}
	if continuedInSuccessor(p.targetRoot, dest[0].Path) != "" {
		return "", fmt.Errorf("the conversation continued under a different ID")
	}
	copies := dest
	if p.sourceRoot != p.targetRoot {
		src, err := claudeTranscriptCopiesFromProjects(p.sourceRoot, keys, p.id, "source")
		if err != nil {
			return "", err
		}
		if len(src) == 0 {
			return "", fmt.Errorf("cannot verify the running transcript for %s", p.id)
		}
		copies = append(copies, src...)
	}
	// Even a second project-key spelling can be the one Claude opens.
	for _, copy := range copies {
		if copy.SHA256 != dest[0].SHA256 {
			return "", fmt.Errorf("transcript copies differ for %s", p.id)
		}
	}
	return dest[0].SHA256, nil
}

// verifyLaunch also checks the scratch generation the command will use.
// Comparing the stores to each other alone misses a rollback of a shared store.
func (p *claudeSwitchResume) verifyLaunch(inst *Instance) error {
	dir := inst.applyWorkerScratchOverride(GetClaudeConfigDirForInstance(inst))
	if inst.ClaudeSessionID != p.id || inst.configDirLeftToCommand || claudeProjectsRoot(dir) != p.targetRoot {
		return fmt.Errorf("the launch no longer selects the verified conversation and store")
	}
	digest, err := p.verifiedDigest(inst)
	if err != nil {
		return err
	}
	if digest != p.sha256 {
		return fmt.Errorf("the transcript changed during account refresh")
	}
	return nil
}
