package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// A refresh has one owner and two resolved stores. The old scratch directory
// may disappear during stop, so never re-resolve the source through it.
type claudeRefresh struct {
	account, accountDir        string
	id, sourceRoot, targetRoot string
}

// Measure length and content from the same read. A writer may have appended
// between a file stat and a read. Neither the old bytes nor the final flush
// need to be kept in memory while stopping or starting a worker.
type transcriptSnapshot struct {
	size   int
	digest [sha256.Size]byte
}

func snapshotTranscript(data []byte) transcriptSnapshot {
	return transcriptSnapshot{size: len(data), digest: sha256.Sum256(data)}
}

func (s transcriptSnapshot) preservedBy(data []byte) bool {
	return len(data) >= s.size && snapshotTranscript(data[:s.size]) == s
}

// Only the transition across stop can accept an append. A launch always
// requires exact equality with the final snapshot.
type claudeSwitchResume struct {
	claudeRefresh
	final transcriptSnapshot
	built atomic.Bool
}

func (r claudeRefresh) afterStop(inst *Instance, before transcriptSnapshot) (*claudeSwitchResume, error) {
	data, err := r.transcript(inst)
	if err != nil {
		return nil, err
	}
	if !before.preservedBy(data) {
		return nil, fmt.Errorf("shutdown truncated or replaced the original transcript for %s", r.id)
	}
	return &claudeSwitchResume{claudeRefresh: r, final: snapshotTranscript(data)}, nil
}

// transcript is read-only. The ordinary resume path can import missing
// data from another profile. Here every spelling of the project key in
// either store must identify the same, locally resumable conversation.
func (r claudeRefresh) transcript(inst *Instance) ([]byte, error) {
	if inst.Account != r.account || inst.ClaudeSessionID != r.id || !inst.resumeIdentityAllowed(r.id).Allow || inst.IsForkAwaitingStart {
		return nil, fmt.Errorf("the session no longer owns the requested conversation")
	}
	if explicit, ok := inst.explicitClaudeSessionID(); ok && explicit != r.id {
		return nil, fmt.Errorf("the launch command selects another Claude session ID")
	}
	if !inst.resumeRunsCustomCommand() && GetClaudeCommandForInstance(inst) != "claude" {
		return nil, fmt.Errorf("the configured command controls its own Claude config directory")
	}
	dir := GetClaudeConfigDirForInstance(inst)
	if r.sourceRoot == "" || r.targetRoot == "" || !sameConfigDir(dir, r.accountDir) || claudeProjectsRoot(dir) != r.targetRoot {
		return nil, fmt.Errorf("cannot verify both transcript stores for %s", r.id)
	}
	keys := claudeProjectKeyCandidates(inst.EffectiveWorkingDir())
	files, err := claudeTranscriptFilesFromProjects(r.targetRoot, keys, r.id, "destination")
	if err != nil {
		return nil, err
	}
	if len(files) == 0 || !sessionHasConversationData(inst, r.id) {
		return nil, fmt.Errorf("destination has no resumable transcript for %s", r.id)
	}
	if r.sourceRoot != r.targetRoot {
		src, err := claudeTranscriptFilesFromProjects(r.sourceRoot, keys, r.id, "source")
		if err != nil {
			return nil, err
		}
		if len(src) == 0 {
			return nil, fmt.Errorf("cannot verify the running transcript for %s", r.id)
		}
		files = append(files, src...)
	}
	data, err := os.ReadFile(files[0].Path)
	if err != nil {
		return nil, err
	}
	if err := validateJSONLIdentity(data, r.id); err != nil {
		return nil, fmt.Errorf("validate Claude transcript: %w", err)
	}
	if !hasClaudeResumeTurn(data, r.id) {
		return nil, fmt.Errorf("no complete conversation record for %s", r.id)
	}
	if continuedInSuccessor(r.targetRoot, files[0].Path) != "" {
		return nil, fmt.Errorf("the conversation continued under a different ID")
	}
	for _, file := range files[1:] {
		other, err := os.ReadFile(file.Path)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(data, other) {
			return nil, fmt.Errorf("transcript copies differ for %s", r.id)
		}
	}
	return data, nil
}

// Identity validation tolerates an interrupted final append. Require a
// complete main-conversation turn in the very bytes we are about to pin.
func hasClaudeResumeTurn(data []byte, id string) bool {
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		var record struct {
			SessionID   string          `json:"sessionId"`
			Type        string          `json:"type"`
			IsSidechain bool            `json:"isSidechain"`
			Message     json.RawMessage `json:"message"`
		}
		if json.Unmarshal(line, &record) != nil || record.SessionID != id || record.IsSidechain {
			continue
		}
		if record.Type != "user" && record.Type != "assistant" {
			continue
		}
		// Native switches also support a plain string in the message field.
		if strings.TrimSpace(portableString(record.Message)) != "" {
			return true
		}
		if msg, ok := parseClaudeTranscriptLine(line); ok && msg.Role == record.Type {
			return true
		}
	}
	return false
}

func (r claudeRefresh) beforeStop(inst *Instance) (transcriptSnapshot, error) {
	if scratch := inst.WorkerScratchConfigDir; scratch != "" {
		if real, err := filepath.EvalSymlinks(scratch); err == nil && isPathWithin(real, r.sourceRoot) {
			return transcriptSnapshot{}, fmt.Errorf("the transcript store is inside the temporary scratch directory")
		}
	}
	data, err := r.transcript(inst)
	if err != nil {
		return transcriptSnapshot{}, err
	}
	return snapshotTranscript(data), nil
}

func (p *claudeSwitchResume) verifyLaunch(inst *Instance) error {
	// Two accounts can share projects but have different settings. The
	// effective generation must also belong to the configured account.
	dir := inst.applyWorkerScratchOverride(GetClaudeConfigDirForInstance(inst))
	if inst.configDirLeftToCommand || !settleRunsOnAccount(dir, p.accountDir) || claudeProjectsRoot(dir) != p.targetRoot {
		return fmt.Errorf("the launch no longer selects the verified account and store")
	}
	data, err := p.transcript(inst)
	if err != nil {
		return err
	}
	if snapshotTranscript(data) != p.final {
		return fmt.Errorf("the transcript changed during account refresh")
	}
	return nil
}
