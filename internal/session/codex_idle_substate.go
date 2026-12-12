package session

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3483: a Codex session that has finished its turn never read
// idle-at-empty-prompt, because Codex always draws its composer placeholder
// and the pane cannot tell a finished turn from an idle composer. The
// session's rollout can: Codex writes task_started when a turn begins and
// task_complete when it ends. The substate is reported only when both halves
// agree:
//
//   - the pane shows the bare composer, with no working status, background
//     terminal, picker, approval prompt, dialog or error banner
//     (tmux.CodexPaneAtComposer), and no typed draft (codexComposerEmpty);
//   - the last turn event in the session's own rollout is task_complete,
//     written since the session last started.
//
// A pending approval is inside a turn (task_started, no task_complete yet)
// and draws a picker, so it fails both halves. Everything else leaves the
// substate as it was: no rollout, a rollout of another thread (a sub-agent,
// or a head naming a different id), a turn still open or aborted, a turn end
// from before the last start, or a final turn event beyond the bounded tail.

const (
	// codexTurnEndInitialScanBytes and codexTurnEndMaxScanBytes bound the
	// backward read for the final turn event. The status sweep runs often,
	// so only the tail is read; a final turn event further back than the
	// ceiling (a huge tool output after it) reads as unknown.
	codexTurnEndInitialScanBytes = int64(16 << 10)
	codexTurnEndMaxScanBytes     = int64(1 << 20)
)

// codexTurnEndMemo is the last rollout read. The path is kept for the thread
// it was resolved for (a rollout never changes thread, and its head is read
// once), and the verdict for the file's size and mtime, so the status sweep
// neither globs the day directories nor reads an unchanged rollout again.
type codexTurnEndMemo struct {
	thread     string
	path       string
	size       int64
	mtime      time.Time
	missAt     time.Time // the last lookup that found no rollout for thread
	read       bool      // size/mtime/completeAt describe a read of path
	completeAt time.Time // when the final turn event is task_complete; zero otherwise
}

// codexComposerEmpty reports whether a codex capture (ANSI intact) shows its
// composer with no operator draft: a send would append to a draft, and
// closing the session would drop it, so a draft is not an empty prompt.
func codexComposerEmpty(raw string) bool {
	draft, visible := send.CodexComposerDraft(raw, tmux.StripANSI)
	return visible && draft == ""
}

// codexIdleSubstate refines a Codex pane verdict with the rollout (see the
// comment above). sub and paneAtComposer come from one capture of the pane.
func (i *Instance) codexIdleSubstate(sub Substate, paneAtComposer bool) Substate {
	if sub != SubstateNone || !paneAtComposer || !IsCodexCompatible(i.Tool) {
		return sub
	}
	if i.codexLastTurnCompleted() {
		return SubstateIdleAtEmptyPrompt
	}
	return sub
}

// codexLastTurnCompleted reports whether the last turn event in this
// session's own rollout is task_complete, written at or after the session's
// last start.
func (i *Instance) codexLastTurnCompleted() bool {
	if !IsCodexCompatible(i.Tool) || !i.CodexRolloutIsResolvableLocally() {
		return false
	}
	i.mu.RLock()
	id := strings.TrimSpace(i.CodexSessionID)
	since := i.LastStartedAt
	if since.IsZero() {
		since = i.CreatedAt
	}
	i.mu.RUnlock()
	if id == "" || since.IsZero() {
		return false // no thread bound, or no start to measure staleness from
	}
	path := i.codexOwnRolloutPath(id)
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	completeAt, ok := i.codexTurnCompleteAt(path, info)
	return ok && !completeAt.Before(since)
}

// codexRolloutMissRetry is how long a thread whose rollout did not resolve
// is left before the next lookup, so a long-lived status loop does not
// search again on every sweep for a session that has no rollout yet.
const codexRolloutMissRetry = 15 * time.Second

// codexOwnRolloutPath is the exact rollout of the stored thread, or "": never
// a directory scan, which could pick up another session's or the user's own
// Codex thread. The rollout must be a regular file (not a symlink) whose
// session_meta names that thread and is not a sub-agent's. The resolved path
// is memoised for the thread while it is still a regular file, and a miss
// for codexRolloutMissRetry.
func (i *Instance) codexOwnRolloutPath(thread string) string {
	i.mu.RLock()
	memo := i.codexTurnEnd
	i.mu.RUnlock()
	if memo.thread == thread {
		if memo.path != "" {
			if info, err := os.Lstat(memo.path); err == nil && info.Mode().IsRegular() {
				return memo.path
			}
		} else if !memo.missAt.IsZero() && time.Since(memo.missAt) < codexRolloutMissRetry {
			return ""
		}
	}
	path := i.lookupCodexOwnRollout(thread)
	i.mu.Lock()
	if path == "" {
		i.codexTurnEnd = codexTurnEndMemo{thread: thread, missAt: time.Now()}
	} else {
		i.codexTurnEnd = codexTurnEndMemo{thread: thread, path: path}
	}
	i.mu.Unlock()
	return path
}

func (i *Instance) lookupCodexOwnRollout(thread string) string {
	if validateExactSessionID(thread) != nil || !i.CodexRolloutIsResolvableLocally() {
		return ""
	}
	home := ExpandPath(i.getCodexHomeDir())
	// A UUIDv7 thread id carries its creation time, and Codex files the
	// rollout under that local day: look there first (and the days on
	// either side, for time zones and midnight), so a fresh CLI process does
	// not glob every day directory (#3483 review). Anything else, or no
	// match there, falls back to the full search.
	var matches []string
	for _, dir := range codexThreadDayDirs(home, thread) {
		m, err := filepath.Glob(filepath.Join(dir, "rollout-*-"+thread+".jsonl"))
		if err != nil {
			return ""
		}
		matches = append(matches, m...)
	}
	if len(matches) == 0 {
		m, err := exactCodexRolloutMatches(thread, home)
		if err != nil {
			return ""
		}
		matches = m
	}
	path, err := uniqueRegularArtifact(matches, "rollout for "+thread)
	if err != nil {
		return ""
	}
	head, ok := readCodexRolloutHead(path)
	if !ok || head.Subagent || head.ID != thread {
		return ""
	}
	return path
}

// codexThreadDayDirs returns the day directories a UUIDv7 thread's rollout
// can be filed under, or nil when the id carries no usable time (then every
// day directory is searched).
func codexThreadDayDirs(home, thread string) []string {
	return codexThreadDayDirsIn(home, thread, time.Local)
}

// codexThreadDayDirsIn is codexThreadDayDirs for the local time zone loc.
func codexThreadDayDirsIn(home, thread string, loc *time.Location) []string {
	id, err := uuid.Parse(thread)
	if err != nil || id.Version() != 7 {
		return nil
	}
	ms := int64(id[0])<<40 | int64(id[1])<<32 | int64(id[2])<<24 | int64(id[3])<<16 | int64(id[4])<<8 | int64(id[5])
	at := time.UnixMilli(ms).In(loc)
	if at.Year() < 2020 || at.After(time.Now().Add(48*time.Hour)) {
		return nil
	}
	// Calendar days, not 24-hour steps: on a 25-hour DST day a 24-hour step
	// lands on the same date, and a repeated directory would match the
	// rollout twice and refuse it as ambiguous.
	var dirs []string
	for _, d := range []time.Time{at.AddDate(0, 0, -1), at, at.AddDate(0, 0, 1)} {
		dir := filepath.Join(home, "sessions", d.Format("2006"), d.Format("01"), d.Format("02"))
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// codexTurnCompleteAt returns the timestamp of the rollout's final turn event
// when that event is task_complete, memoised on the file's path, size and
// mtime.
func (i *Instance) codexTurnCompleteAt(path string, info os.FileInfo) (time.Time, bool) {
	i.mu.RLock()
	memo := i.codexTurnEnd
	i.mu.RUnlock()
	if memo.read && memo.path == path && memo.size == info.Size() && memo.mtime.Equal(info.ModTime()) {
		return memo.completeAt, !memo.completeAt.IsZero()
	}
	completeAt, err := codexFinalTurnComplete(path)
	if err != nil {
		return time.Time{}, false // not memoised: a read error is retried
	}
	i.mu.Lock()
	if i.codexTurnEnd.path == path {
		i.codexTurnEnd.size, i.codexTurnEnd.mtime = info.Size(), info.ModTime()
		i.codexTurnEnd.read, i.codexTurnEnd.completeAt = true, completeAt
	}
	i.mu.Unlock()
	return completeAt, !completeAt.IsZero()
}

// codexFinalTurnComplete reads the rollout's tail backwards to its final turn
// event. It returns that event's timestamp when it is task_complete (or
// turn_complete, its older name), and the zero time when it is a turn start,
// an abort, unreadable, or not within codexTurnEndMaxScanBytes of the end.
func codexFinalTurnComplete(path string) (time.Time, error) {
	var at time.Time
	_, err := scanCodexRolloutBackwardBounded(path, codexTurnEndInitialScanBytes, codexTurnEndMaxScanBytes, func() func(codexRolloutRecord) bool {
		at = time.Time{}
		return func(record codexRolloutRecord) bool {
			if record.Type != "event_msg" {
				return false
			}
			switch record.Payload.Type {
			case "task_complete", "turn_complete":
				if t, err := time.Parse(time.RFC3339Nano, record.Timestamp); err == nil {
					at = t
				}
				return true
			case "task_started", "turn_started", "turn_aborted":
				return true
			}
			return false
		}
	})
	if err != nil {
		return time.Time{}, err
	}
	return at, nil
}
