package session

import (
	"bytes"
	"os"
	"time"
)

// A Stop from a managed child identifies a conversation, never a pane row.
// Don't use the ordinary last-response fallback here. Even a partial line
// could be a newer request for which there is no answer yet.
func (i *Instance) antigravityStopDone(profile string, h *HookStatus) (DoneSignal, bool) {
	var none DoneSignal
	if i == nil || !IsAntigravityCompatible(i.Tool) || i.ParentSessionID == "" || h.Event != "Stop" || h.SessionID == "" || h.LaunchToken == "" || time.Since(h.UpdatedAt) > hookFreshWindow || CompletionRecordExists(profile, i.ID) {
		return none, false
	}
	launch, err := os.Stat(launchTokenPath(i.ID))
	if err != nil {
		return none, false
	}
	if token, ok := currentLaunchToken(i.ID); !ok || token != h.LaunchToken {
		return none, false
	}
	// Inherited launch identity alone does not establish ownership.
	if i.hookCwdIsForeign(h.Cwd) || i.effectiveAntigravitySessionID() != h.SessionID {
		return none, false
	}
	f, err := i.openAntigravityTranscript(h.SessionID)
	if err != nil {
		return none, false
	}
	defer f.Close()
	var input, last antigravityStep
	input.Index, last.Index = -1, -1
	_, err = scanTranscriptTailWindows(f.File, 64<<10, antigravityTailMaxBytes, func(data []byte) (bool, error) {
		input.Index, last.Index = -1, -1
		short, err := scanAntigravitySteps(bytes.NewReader(data), int64(len(data)), func(s antigravityStep) error {
			if s.Index > last.Index {
				last = s
			}
			if s.Type == "USER_INPUT" && s.Index > input.Index {
				input = s
			}
			return nil
		})
		if short {
			return false, errAntigravityTurnOpen
		}
		return input.Index >= 0, err
	})
	if err != nil || input.Index < 0 || input.Source != "USER_EXPLICIT" || !last.isAnswer() {
		return none, false
	}
	start, e1 := time.Parse(time.RFC3339Nano, input.CreatedAt)
	end, e2 := time.Parse(time.RFC3339Nano, last.CreatedAt)
	// Hook timestamps are stored to whole seconds.
	if e1 != nil || e2 != nil || start.Before(launch.ModTime()) || end.Before(start) || end.Unix() > h.UpdatedAt.Unix() {
		return none, false
	}
	sig, ok := ScanDoneSentinel(last.Content)
	if !ok || i.antigravitySessionIDBoundElsewhere(h.SessionID) {
		return none, false
	}
	current, valid := currentLaunchToken(i.ID)
	return sig, valid && current == h.LaunchToken && i.effectiveAntigravitySessionID() == h.SessionID
}
