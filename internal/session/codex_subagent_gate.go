package session

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// Codex subagent-thread rebind poisoning (incident 2026-07-15, ares fleet).
//
// Codex spawns subagent threads (collab tool) whose rollouts live beside user
// threads under codexHome/sessions and whose notify hooks fire the same
// agent-turn-complete events. bindCodexSessionFromHook had no quality gate
// (unlike the Claude clear-rebind heuristics), so a completing subagent's
// hook payload rebound tool_data.codex_session_id to the child thread id.
// While the main process lives the lsof probe flips the binding back within
// its poll interval, but a `session restart` reads whichever id won the last
// race and respawns `codex resume <child>`. A subagent thread that already
// delivered its final_answer refuses new turns: codex exits status 1 with
// "Error: turn/start failed in TUI" on the first input, the tmux session
// dies, and the instance error-loops until the binding is repaired by hand.
//
// Empirical refinement (same incident, later the same day): finalization is
// irrelevant. Codex refuses USER-initiated turns on any thread whose
// session_meta says thread_source=subagent — `codex resume` loads such a
// thread and even auto-continues goal-mode work, but the first typed message
// dies identically. A session bound to a subagent thread therefore can never
// accept operator input, no matter how the binding got there. `codex fork
// <sid>` is the escape: it mints a fresh thread_source=user thread carrying
// the full context, which accepts turns indefinitely.
//
// Two defenses, both keyed off the rollout's session_meta head line:
//  1. Rebind gate — never rebind to a thread whose rollout says
//     thread_source=subagent (shouldRejectCodexSubagentRebind). This guards
//     every id-rotation path that can pick a subagent rollout: the notify
//     hook (a completing subagent fires agent-turn-complete), the
//     live-process FD probe (a codex TUI holds its spawned subagents'
//     rollouts open alongside the main thread), and the cold-start disk scan.
//  2. Restart safety net — when the bound thread is subagent-sourced,
//     buildCodexCommand emits `codex fork <sid>` instead of `codex resume
//     <sid>`. The forked thread keeps the bound thread's entire context (a
//     session legitimately living on an adopted subagent thread loses
//     nothing), and the session-id probe rebinds to the fork's fresh
//     thread_source=user id as soon as the process is up.
//
// The rebind gate stops the poisoning at the source; the safety net is the
// backstop for any binding poisoned before the gate existed or by a path the
// gate does not cover.
// Guardian approval review threads have thread_source=guardian_review and a
// parent_thread_id. Reject them as child threads; if one is already bound,
// resume its verified user parent instead of forking the reviewer's context.

// codexThreadMeta is the subset of a rollout's session_meta payload the
// gate/safety-net decisions need.
type codexThreadMeta struct {
	ThreadSource   string
	ParentThreadID string
	Source         string
	valid          bool
}

type codexThreadMetaCacheKey struct {
	codexHome string
	sessionID string
}

// codexThreadMetaCache memoizes session_meta head reads. A thread's origin
// metadata is immutable for the life of the rollout file, and hook events are
// redelivered every few seconds per session, so positive lookups are cached
// forever. Keyed by (codexHome, sessionID) so rollouts in one CODEX_HOME do
// not mask absence or differing metadata in another CODEX_HOME. Absence is NOT
// cached — a rollout may flush after the first hook event referencing it.
var codexThreadMetaCache sync.Map // codexThreadMetaCacheKey -> codexThreadMeta

// codexRolloutPathInHome returns the flushed rollout JSONL path for a session
// ID under codexHome/sessions, or "" when none exists.
//
// Codex layout: codexHome/sessions/YYYY/MM/DD/rollout-<ts>-<uuid>.jsonl
func codexRolloutPathInHome(sessionID, codexHome string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	pattern := filepath.Join(codexHome, "sessions", "*", "*", "*",
		"rollout-*-"+sessionID+".jsonl")
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return ""
	}
	return matches[0]
}

// CodexHomeDirForInstance returns the CODEX_HOME directory that applies to a
// specific instance, honouring a per-session command override before the
// process-wide default.
//
// It is exported for callers outside this package that must read a session's
// own Codex state: agent-deck's per-session scratch homes make the process
// default frequently wrong, and resolving it a second time elsewhere would
// drift from the launch path.
func CodexHomeDirForInstance(inst *Instance) string {
	if inst == nil {
		return getCodexHomeDir()
	}
	return inst.getCodexHomeDir()
}

// CodexRolloutPathForInstance returns the on-disk rollout JSONL path for a
// codex-compatible instance, or "" when the session has no flushed rollout
// (never started, or not yet written).
func CodexRolloutPathForInstance(inst *Instance) string {
	if inst == nil || !IsCodexCompatible(inst.Tool) {
		return ""
	}
	return codexRolloutPathInHome(inst.CodexSessionID, CodexHomeDirForInstance(inst))
}

// readCodexRolloutThreadMeta parses the session_meta head line of a rollout.
// Returns the zero value on any read/parse failure (fail-open: an unreadable
// head is treated as a user thread).
func readCodexRolloutThreadMeta(path string) codexThreadMeta {
	// Non-blocking open plus a regular-file check: a FIFO in place of a
	// rollout must not hang the caller.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return codexThreadMeta{}
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return codexThreadMeta{}
	}

	// session_meta lines embed full base_instructions and can exceed
	// bufio.Scanner's 64KB default token size by a wide margin.
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	if !scanner.Scan() {
		return codexThreadMeta{}
	}

	var head struct {
		Type    string `json:"type"`
		Payload struct {
			ThreadSource   string          `json:"thread_source"`
			ParentThreadID string          `json:"parent_thread_id"`
			Source         json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(scanner.Bytes(), &head); err != nil || head.Type != "session_meta" {
		return codexThreadMeta{}
	}

	meta := codexThreadMeta{
		ThreadSource:   head.Payload.ThreadSource,
		ParentThreadID: head.Payload.ParentThreadID,
		valid:          true,
	}
	_ = json.Unmarshal(head.Payload.Source, &meta.Source)
	// Older payloads carry parenthood only inside source.subagent.thread_spawn.
	if meta.ParentThreadID == "" && len(head.Payload.Source) > 0 {
		var src struct {
			Subagent struct {
				ThreadSpawn struct {
					ParentThreadID string `json:"parent_thread_id"`
				} `json:"thread_spawn"`
			} `json:"subagent"`
		}
		// source is the string "cli" for user threads; ignore unmarshal errors.
		if err := json.Unmarshal(head.Payload.Source, &src); err == nil {
			meta.ParentThreadID = src.Subagent.ThreadSpawn.ParentThreadID
		}
	}
	return meta
}

// codexThreadMetaForSession resolves (with caching) the thread metadata for a
// session id. ok is false when no rollout is flushed for the id yet.
func codexThreadMetaForSession(sessionID, codexHome string) (codexThreadMeta, bool) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return codexThreadMeta{}, false
	}
	key := codexThreadMetaCacheKey{
		codexHome: filepath.Clean(strings.TrimSpace(codexHome)),
		sessionID: sessionID,
	}
	if v, ok := codexThreadMetaCache.Load(key); ok {
		return v.(codexThreadMeta), true
	}
	path := codexRolloutPathInHome(sessionID, codexHome)
	if path == "" {
		return codexThreadMeta{}, false
	}
	meta := readCodexRolloutThreadMeta(path)
	// A rollout can be visible before its session_meta line is complete.
	// Retry an empty head on the next observation instead of caching it.
	if meta.valid {
		codexThreadMetaCache.Store(key, meta)
	}
	return meta, true
}

// shouldRejectCodexSubagentRebind reports whether a candidate session id from
// any rotation source (notify hook, live-process FD probe, disk scan) must be
// rejected because it names a subagent-spawned thread. Candidates without a
// flushed rollout are allowed through (fail-open, matching the pre-gate
// behavior for freshly created sessions).
func (i *Instance) shouldRejectCodexSubagentRebind(candidateID string) bool {
	return CodexSubagentThread(candidateID, i.getCodexHomeDir())
}

// CodexSubagentThread reports whether threadID names a non-user child thread.
// Codex uses thread_source=subagent for collaboration and guardian_review for
// approval review. A child thread's notify
// (agent-turn-complete when the child finishes its task) says nothing about
// the parent turn the pane shows: the parent keeps working, and usually
// spawned the child from inside that very turn. The notify writer drops such
// events and the readers refuse records carrying them (codexHookFromForeignThread);
// otherwise every finished subagent reads as the pane's turn-finished edge
// and flips a working session running -> waiting (rc feedback 2026-09-23).
// Threads without a flushed rollout are not subagents here (fail-open).
func CodexSubagentThread(threadID, codexHome string) bool {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return false
	}
	meta, ok := codexThreadMetaForSession(threadID, codexHome)
	return ok && codexNonUserThread(meta)
}

func codexNonUserThread(meta codexThreadMeta) bool {
	return meta.valid && (meta.ParentThreadID != "" ||
		meta.ThreadSource == "subagent" || meta.ThreadSource == "guardian_review")
}

// codexGuardianParentThreadID returns a guardian review's verified user ancestor.
// Review threads can belong to subagents, so follow only known child sources.
// A missing parent, unknown source, or cycle must not become a resume target.
func codexGuardianParentThreadID(sessionID, codexHome string) string {
	meta, ok := codexThreadMetaForSession(sessionID, codexHome)
	if !ok || !meta.valid || meta.ThreadSource != "guardian_review" || meta.ParentThreadID == "" {
		return ""
	}
	visited := map[string]bool{sessionID: true}
	for depth := 0; depth < 32 && meta.ParentThreadID != ""; depth++ {
		parentID := meta.ParentThreadID
		if visited[parentID] {
			return ""
		}
		visited[parentID] = true
		meta, ok = codexThreadMetaForSession(parentID, codexHome)
		if !ok || !meta.valid {
			return ""
		}
		if (meta.ThreadSource == "user" || meta.ThreadSource == "cli") && meta.ParentThreadID == "" && meta.Source != "exec" {
			return parentID
		}
		if meta.ThreadSource != "subagent" && meta.ThreadSource != "guardian_review" {
			return ""
		}
	}
	return ""
}

// codexHookFromForeignThread reports whether a hook status record belongs to a
// Codex thread other than the one this pane talks to: a subagent thread, or an
// ephemeral helper whose turn ended without a rollout. Such a record must not
// drive this instance's status, transition candidates or done signals. Hook
// files written before the notify writer gained these gates still carry them.
func (i *Instance) codexHookFromForeignThread(hs *HookStatus) bool {
	if i == nil || hs == nil || !IsCodexCompatible(i.Tool) {
		return false
	}
	sid := strings.TrimSpace(hs.SessionID)
	if sid == "" || sid == i.CodexSessionID {
		return false
	}
	home := i.getCodexHomeDir()
	return CodexSubagentThread(sid, home) || CodexUnbackedTurnEnd(sid, hs.Event, home)
}

// shouldRejectCodexUnbackedTurnEnd reports whether a turn-end notify names a
// thread with no rollout in this instance's Codex home. Codex runs ephemeral
// helper threads (thread-title generation) that fire the same
// agent-turn-complete notify with their own id but never write a rollout. When
// that notify lands after the main thread's, binding it points the instance
// at a thread no rollout will ever exist for, and every exact-acceptance send
// is refused until another main-thread turn completes. A real thread's rollout
// is on disk from its turn start, so a turn-end without one is never the
// thread the pane talks to. Earlier events (thread start, prompt submit) can
// legitimately precede the rollout and keep the fail-open binding.
func (i *Instance) shouldRejectCodexUnbackedTurnEnd(candidateID, event string) bool {
	return CodexUnbackedTurnEnd(candidateID, event, i.getCodexHomeDir())
}

// CodexUnbackedTurnEnd reports whether a turn-end notify for threadID comes
// from a thread with no rollout under codexHome: an ephemeral helper thread
// (thread-title generation), never the thread the pane talks to. The notify
// writer uses it to drop such events before they touch the hook status or
// anchor; UpdateHookStatus uses it to reject them from older status files.
func CodexUnbackedTurnEnd(threadID, event, codexHome string) bool {
	if strings.TrimSpace(threadID) == "" || !codexHookEventEndsTurn(event) {
		return false
	}
	_, flushed := codexThreadMetaForSession(threadID, codexHome)
	return !flushed
}

func codexHookEventEndsTurn(event string) bool {
	canon := strings.NewReplacer(".", "/", "-", "/", "_", "/").Replace(strings.ToLower(strings.TrimSpace(event)))
	if !strings.Contains(canon, "turn") {
		return false
	}
	for _, end := range []string{"complete", "fail", "abort", "cancel", "ended"} {
		if strings.Contains(canon, end) {
			return true
		}
	}
	return false
}

func (i *Instance) filterCodexProcessProbeCandidate(candidateID string) string {
	if candidateID == "" || !i.shouldRejectCodexSubagentRebind(candidateID) {
		return candidateID
	}
	_ = WriteSessionIDLifecycleEvent(SessionIDLifecycleEvent{
		InstanceID: i.ID, Tool: i.Tool, Action: "reject",
		Source: "process_probe", OldID: i.CodexSessionID, Candidate: candidateID,
		Reason: "candidate_is_subagent_thread",
	})
	sessionLog.Debug("codex_session_probe_rejected_subagent",
		slog.String("old_id", i.CodexSessionID),
		slog.String("candidate", candidateID))
	return ""
}

// codexSessionNeedsFork reports whether the bound session id names a
// non-user child thread, which `codex resume` would load but never accept
// operator input on. buildCodexCommand resumes a verified Guardian user ancestor
// or forks the child into a user thread when that parent is unavailable.
// Bindings without a flushed rollout return false (the #756 existence gate
// already handled them).
func codexSessionNeedsFork(sessionID, codexHome string) bool {
	path := codexRolloutPathInHome(sessionID, codexHome)
	if path == "" {
		return false
	}
	return codexNonUserThread(readCodexRolloutThreadMeta(path))
}

// CodexRolloutIsChildThread reports whether the rollout at path is a
// subagent or guardian-review thread (its session_meta head names a parent
// or a non-user thread source). An unreadable head is a user thread
// (fail-open, as CodexSubagentThread).
func CodexRolloutIsChildThread(path string) bool {
	return codexNonUserThread(readCodexRolloutThreadMeta(path))
}
