package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/shellwords"
)

// Keep the configured command intact for launch. PATH lookup needs only the
// executable, including its directory when the user configured an absolute path.
func antigravitySwitchExecutable(command string) (string, error) {
	tokens, ok := shellwords.Split(strings.TrimSpace(command))
	if !ok {
		return "", fmt.Errorf("invalid Antigravity launch command")
	}
	words := shellwords.CommandWords(tokens)
	if len(words) == 0 || words[0] == "" {
		return "", fmt.Errorf("Antigravity launch command has no executable")
	}
	if antigravityHasSessionSelector(command, "") {
		return "", fmt.Errorf("Antigravity switch requires a fresh command without a conversation selector")
	}
	for _, word := range words[1:] {
		flag, _, _ := strings.Cut(word, "=")
		switch flag {
		case "--resume", "--continue", "--fork", "--conversation", "--prompt-interactive", "-i":
			return "", fmt.Errorf("Antigravity switch cannot use configured option %q", flag)
		}
	}
	return words[0], nil
}

func validAntigravitySwitchPlan(plan *FreshTargetLaunchPlan) bool {
	if plan == nil || plan.Target.Tool != "antigravity" || plan.Target.Account != "" ||
		plan.Target.SessionID != "" || plan.Target.NativeSessionPath != "" ||
		plan.TargetHome != "" || plan.SessionDir != "" ||
		len(plan.NativeArgs) != 0 || len(plan.Environment) != 0 {
		return false
	}
	_, err := antigravitySwitchExecutable(plan.NativeCommand)
	return err == nil
}

// Only agy receives the handoff at its composer. Every other target keeps the
// file-backed argument, whatever the source was.
func usesAntigravityHandoff(plan *FreshTargetLaunchPlan) bool {
	return plan.Target.Tool == "antigravity"
}

// composerSafeText makes text from another program safe to paste: a terminal
// escape could end the bracketed paste or press keys.
func composerSafeText(text string) string {
	text = strings.ToValidUTF8(strings.ReplaceAll(text, "\r\n", "\n"), "\uFFFD")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return '\n'
		case r < 0x20 || (r >= 0x7f && r <= 0x9f):
			return -1
		}
		return r
	}, text)
}

// An empty, successfully captured set must survive journal serialization.
// A missing snapshot cannot prove that a conversation is new.
type antigravitySwitchSnapshot struct {
	DataDir string          `json:"data_dir"`
	IDs     map[string]bool `json:"ids"`
}

func snapshotAntigravitySwitch(target *Instance) *antigravitySwitchSnapshot {
	if target == nil || target.Tool != "antigravity" || target.IsSSH() || target.IsSandboxed() {
		return nil
	}
	dir := target.antigravityDataDir()
	if dir == "" {
		return nil
	}
	snapshot := &antigravitySwitchSnapshot{DataDir: dir, IDs: make(map[string]bool)}
	target.mu.RLock()
	bound := target.AntigravitySessionID
	target.mu.RUnlock()
	if bound != "" {
		return nil
	}

	// A closed conversation can have a database without a live presence lock.
	// Include both, also covering the default paths visible inside wrappers.
	dirs := make(map[string]string)
	for _, presence := range target.antigravityPresenceLockDirs() {
		dirs[presence] = ".lock"
		dirs[filepath.Join(filepath.Dir(presence), "conversations")] = ".db"
	}
	if len(dirs) == 0 {
		return nil
	}
	for path, suffix := range dirs {
		entries, err := os.ReadDir(path)
		if os.IsNotExist(err) {
			if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
				return nil
			}
			continue
		}
		if err != nil {
			return nil
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), suffix) {
				continue
			}
			id := antigravityValidConversationID(strings.TrimSuffix(entry.Name(), suffix))
			if id != "" {
				snapshot.IDs[id] = true
			}
		}
	}
	return snapshot
}

func (s *antigravitySwitchSnapshot) fresh(target *Instance, id string) bool {
	return s != nil && s.IDs != nil && s.DataDir != "" &&
		s.DataDir == target.antigravityDataDir() &&
		id != "" && antigravityValidConversationID(id) == id && !s.IDs[id]
}

func observeAntigravitySwitch(target *Instance, expected FreshTargetIdentity, snapshot *antigravitySwitchSnapshot, reader CrossHarnessTargetEvidenceReader) (CrossHarnessTargetEvidence, bool) {
	if target == nil || target.ID == "" || target.ID != expected.InstanceID ||
		target.Tool != "antigravity" || expected.Tool != "antigravity" ||
		expected.SessionID != "" || snapshot == nil || reader.LiveAntigravityID == nil ||
		reader.AntigravityBoundElsewhere == nil {
		return CrossHarnessTargetEvidence{}, false
	}
	alive, err := reader.ProcessAlive(target)
	if err != nil || !alive {
		return CrossHarnessTargetEvidence{}, false
	}
	// The live probe returns an empty ID for incomplete or ambiguous evidence.
	id := reader.LiveAntigravityID(target)
	if !snapshot.fresh(target, id) || reader.AntigravityBoundElsewhere(target, id) {
		return CrossHarnessTargetEvidence{}, false
	}
	target.mu.RLock()
	bound := target.AntigravitySessionID
	target.mu.RUnlock()
	if bound != "" && bound != id {
		return CrossHarnessTargetEvidence{}, false
	}
	return CrossHarnessTargetEvidence{
		InstanceID: target.ID, Tool: "antigravity", SessionID: id,
		Ready: true, Evidence: "antigravity-live-presence-lock",
	}, true
}

func bindAntigravitySwitch(target *Instance, id string, snapshot *antigravitySwitchSnapshot) error {
	target.antigravitySyncMu.Lock()
	defer target.antigravitySyncMu.Unlock()

	if !snapshot.fresh(target, id) || target.antigravitySessionIDBoundElsewhere(id) {
		return fmt.Errorf("Antigravity conversation is old, unavailable, or owned by another session")
	}
	target.mu.RLock()
	bound := target.AntigravitySessionID
	target.mu.RUnlock()
	if bound != "" && bound != id {
		return fmt.Errorf("Antigravity target binding changed during observation")
	}
	target.bindAntigravityConversation(id)
	target.mu.RLock()
	pending := target.antigravityBindingPending
	target.mu.RUnlock()
	if pending {
		return fmt.Errorf("Antigravity conversation binding has not been persisted")
	}
	return nil
}

// antigravityHandoffDelivery reports a handoff that may still sit in the input
// box. For an ordinary launch that is a warning; here the source would be
// archived although the new conversation never got its context.
func antigravityHandoffDelivery(target *Instance) error {
	target.mu.RLock()
	warning := target.firstMessageWarning
	target.mu.RUnlock()
	if warning != "" {
		return fmt.Errorf("handoff delivery is not confirmed: %s", warning)
	}
	return nil
}

func antigravityRetryHint(target *Instance) string {
	return fmt.Sprintf("the old session is unchanged; look at the new session %s, or remove it and switch again", target.ID)
}

// dropAbandonedAntigravityJournal makes a new attempt possible once the user
// has removed the unfinished target. While the target exists its handoff may
// have been taken, so it is never sent a second time.
func dropAbandonedAntigravityJournal(journal *crossHarnessJournal, plan *FreshTargetLaunchPlan, store CrossHarnessTargetStore) (*crossHarnessJournal, error) {
	if journal == nil || !usesAntigravityHandoff(plan) || journal.Superseded || journal.State == crossHarnessPrepared ||
		journal.OperationID != crossHarnessOperationID(plan) {
		return journal, nil
	}
	target, err := store.LoadTarget(plan.Target.InstanceID)
	if err != nil {
		return nil, fmt.Errorf("load target %q: %w", plan.Target.InstanceID, err)
	}
	if target != nil {
		return journal, nil
	}
	// The source may have new turns by now, so its handoff text is new too.
	path, err := crossHarnessPayloadPath(plan)
	if err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("drop the abandoned handoff: %w", err)
	}
	return nil, nil
}
