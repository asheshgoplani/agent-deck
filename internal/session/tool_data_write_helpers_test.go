package session

// One-shot tool_data writers that only tests call. Production edits a row's
// tool_data once per save through editToolData and the apply* edits (#3395);
// these wrappers run a single apply* edit on a blob so the tests can check
// each key's encoding on its own.

import (
	"encoding/json"
	"strings"
	"time"
)

// Moved from antigravity.go: reachable only from tests.

func WriteAntigravitySessionIDToToolData(td json.RawMessage, sessionID string, detectedAt time.Time, intentionalClear bool) json.RawMessage {
	if strings.TrimSpace(sessionID) == "" && !intentionalClear {
		return td
	}
	return editToolData(td, func(m toolDataFields) bool {
		return applyAntigravitySessionID(m, sessionID, detectedAt, intentionalClear)
	})
}

func WriteAntigravityForkParentToToolData(td json.RawMessage, parentID string) json.RawMessage {
	if strings.TrimSpace(parentID) == "" {
		return td
	}
	return editToolData(td, func(m toolDataFields) bool { return applyAntigravityForkParent(m, parentID) })
}

// Moved from command_exit_persist.go: reachable only from tests.

func writeTrackCommandExitToToolData(td json.RawMessage, track bool) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyTrackCommandExit(m, track) })
}

// Moved from context_level_persist.go: reachable only from tests.

// WriteContextLevelToToolData merges the per-session context-level override
// into the given tool_data blob, removing the key when level is empty.
// Sibling keys are preserved.
func WriteContextLevelToToolData(td json.RawMessage, level string) json.RawMessage {
	return writeToolDataString(td, toolDataContextLevelKey, level)
}

// Moved from cross_harness_lineage.go: reachable only from tests.

func WriteCrossHarnessLineageToToolData(td json.RawMessage, supersededBy, supersedes string) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyCrossHarnessLineage(m, supersededBy, supersedes) })
}

// Moved from deepseek_task_persist.go: reachable only from tests.

func WriteDeepSeekTaskToToolData(td json.RawMessage, task string) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyDeepSeekTask(m, task) })
}

// Moved from favorite_persist.go: reachable only from tests.

func WriteFavoriteToToolData(td json.RawMessage, favorite, cleared bool) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyFavorite(m, favorite, cleared) })
}

// Moved from hermes_session_persist.go: reachable only from tests.

func WriteHermesSessionIDToToolData(td json.RawMessage, sessionID string) json.RawMessage {
	if strings.TrimSpace(sessionID) == "" {
		return td
	}
	return editToolData(td, func(m toolDataFields) bool { return applyHermesSessionID(m, sessionID) })
}

// Moved from identity_injection_persist.go: reachable only from tests.

func WriteIdentityInjectionDisabledToToolData(td json.RawMessage, disabled bool) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyIdentityInjectionDisabled(m, disabled) })
}

// Moved from idle_timeout_persist.go: reachable only from tests.

func WriteIdleTimeoutSecsToToolData(td json.RawMessage, secs int64) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyIdleTimeoutSecs(m, secs) })
}

// Moved from instructions_files_persist.go: reachable only from tests.

func WriteInstructionsFilesToToolData(td json.RawMessage, files []string) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyInstructionsFiles(m, files) })
}

// Moved from intended_switch.go: reachable only from tests.

func WriteIntendedSwitchToToolData(td json.RawMessage, rec *IntendedSwitch) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyIntendedSwitch(m, rec) })
}

// Moved from kimi_session_persist.go: reachable only from tests.

func WriteKimiSessionIDToToolData(td json.RawMessage, sessionID string) json.RawMessage {
	if _, ok := normalizeKimiSessionID(sessionID); !ok {
		return td
	}
	return editToolData(td, func(m toolDataFields) bool { return applyKimiSessionID(m, sessionID) })
}

// Moved from last_activity_persist.go: reachable only from tests.

func WriteLastActivityAtToToolData(td json.RawMessage, t time.Time) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyLastActivityAt(m, t) })
}

// Moved from limit_verdict_reset.go: reachable only from tests.

func WriteLimitVerdictResetToToolData(td json.RawMessage, at time.Time) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyLimitVerdictReset(m, at) })
}

// Moved from opencode_session_dir.go: reachable only from tests.

func WriteOpenCodeSessionDirToToolData(td json.RawMessage, sessionID, dir string) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyOpenCodeSessionDir(m, sessionID, dir) })
}

// Moved from pi_socket_persist.go: reachable only from tests.

// writeLaunchDecisionToToolData records a launch decision in td for a launch
// that spawned in tmuxSession. Sibling keys are preserved. The flag is written
// explicitly at false, so no stale value can ride under the new binding.
func writeLaunchDecisionToToolData(td json.RawMessage, tmuxSession, tool string, exported bool) json.RawMessage {
	if tool == "" || tmuxSession == "" {
		return td
	}
	return editToolData(td, func(m toolDataFields) bool { return applyLaunchDecision(m, tmuxSession, tool, exported) })
}

// Moved from prompt_suggestions.go: reachable only from tests.

// WritePromptSuggestionsToToolData merges the per-session override into the
// tool_data blob, removing the key when mode is empty. Sibling keys survive.
func WritePromptSuggestionsToToolData(td json.RawMessage, mode string) json.RawMessage {
	return writeToolDataString(td, toolDataPromptSuggestionsKey, mode)
}

// Moved from reports_to.go: reachable only from tests.

func WriteReportsToToToolData(td json.RawMessage, value string, cleared bool) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyReportsTo(m, value, cleared) })
}

// WriteForkedFromToToolData is applyForkedFrom on one blob (#3639).
func WriteForkedFromToToolData(td json.RawMessage, value string) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyForkedFrom(m, value) })
}

// Moved from resume_identity_persist.go: reachable only from tests.

func WriteClaudeSessionUnverifiedToToolData(td json.RawMessage, unverified bool) json.RawMessage {
	m := map[string]json.RawMessage{}
	if len(td) > 0 {
		if err := json.Unmarshal(td, &m); err != nil {
			// Malformed or non-object blob: leave it untouched rather than
			// silently replacing every other persisted tool_data key
			// (claude_session_id, sandbox, extra_args, plugins, ...) with a
			// blob containing only the taint marker (CodeRabbit finding on
			// #1830).
			return td
		}
	}
	applyClaudeSessionUnverified(m, unverified)
	out, err := json.Marshal(m)
	if err != nil {
		return td
	}
	return out
}

// Moved from subcommand_passthrough_persist.go: reachable only from tests.

func WriteSubcommandPassthroughToToolData(td json.RawMessage, passthrough bool) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applySubcommandPassthrough(m, passthrough) })
}

// Moved from wait_timer.go: reachable only from tests.

// WriteWaitTimeoutToToolData merges the per-session wait timeout into the
// tool_data blob, removing the key when value is empty. Sibling keys survive.
func WriteWaitTimeoutToToolData(td json.RawMessage, value string) json.RawMessage {
	return writeToolDataString(td, toolDataWaitTimeoutKey, value)
}
