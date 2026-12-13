package session

import (
	"time"
)

// CodexTurnStartedAfter reports whether turn of thread started after
// heldTurn of heldThread, reading the local rollouts under codexHome. known
// is false when the rollouts give no proof either way; callers that guard a
// verified reply must then keep it.
//
// Within one thread the rollout's record order decides: scanning back from
// the newest record, the first of the two turn starts found is the newer
// one. Across threads, the turn start timestamps decide, and an unreadable
// or equal timestamp proves nothing.
func CodexTurnStartedAfter(codexHome, thread, turn, heldThread, heldTurn string) (after, known bool) {
	if codexHome == "" || turn == "" || heldTurn == "" {
		return false, false
	}
	if thread == heldThread {
		if turn == heldTurn {
			return false, true
		}
		path := codexRolloutForThread(codexHome, thread)
		if path == "" {
			return false, false
		}
		found := ""
		_, err := scanCodexRolloutBackwardBounded(path, codexTurnGenerationInitialScanBytes, codexTurnGenerationScanMaxBytes, func() func(codexRolloutRecord) bool {
			found = ""
			return func(record codexRolloutRecord) bool {
				if isCodexTurnStart(record) && (record.Payload.TurnID == turn || record.Payload.TurnID == heldTurn) {
					found = record.Payload.TurnID
					return true
				}
				return false
			}
		})
		if err != nil || found == "" {
			return false, false
		}
		return found == turn, true
	}
	at, ok := codexTurnStartTime(codexHome, thread, turn)
	if !ok {
		return false, false
	}
	heldAt, ok := codexTurnStartTime(codexHome, heldThread, heldTurn)
	if !ok || at.Equal(heldAt) {
		return false, false
	}
	return at.After(heldAt), true
}

func codexRolloutForThread(codexHome, thread string) string {
	if validateExactSessionID(thread) != nil {
		return ""
	}
	paths, err := exactCodexRolloutMatches(thread, codexHome)
	if err != nil {
		return ""
	}
	path, err := uniqueRegularArtifact(paths, "rollout for "+thread)
	if err != nil {
		return ""
	}
	return path
}

func codexTurnStartTime(codexHome, thread, turn string) (time.Time, bool) {
	path := codexRolloutForThread(codexHome, thread)
	if path == "" {
		return time.Time{}, false
	}
	var at time.Time
	ok := false
	_, err := scanCodexRolloutBackwardBounded(path, codexTurnGenerationInitialScanBytes, codexTurnGenerationScanMaxBytes, func() func(codexRolloutRecord) bool {
		ok = false
		return func(record codexRolloutRecord) bool {
			if !isCodexTurnStart(record) || record.Payload.TurnID != turn {
				return false
			}
			parsed, err := time.Parse(time.RFC3339Nano, record.Timestamp)
			at, ok = parsed, err == nil
			return true
		}
	})
	return at, err == nil && ok
}
