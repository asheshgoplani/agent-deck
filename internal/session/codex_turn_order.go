package session

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"time"
)

// CodexTurnStartedBefore reports whether the local rollouts under codexHome
// prove that turn of thread started before heldTurn of heldThread. Anything
// short of proof is false: callers use it only to keep a held verified reply
// from an older completion, so a completion whose order cannot be read must
// still publish.
//
// Codex's notify carries no turn order, and a completion whose record write
// failed leaves none behind, so only the rollout can tell a late retry of an
// older turn from a new turn. Within one thread the record order decides:
// reading back from the newest record, the held turn's start must come
// first and this turn's start must follow. Across threads both turn starts
// must carry readable timestamps and this turn's must be the earlier one.
//
// The rollouts are read without a byte ceiling: a turn may write far more
// output than any fixed tail before it completes, and a missed start must
// never read as an older turn.
func CodexTurnStartedBefore(codexHome, thread, turn, heldThread, heldTurn string) bool {
	if codexHome == "" || thread == "" || turn == "" || heldThread == "" || heldTurn == "" {
		return false
	}
	if thread == heldThread {
		if turn == heldTurn {
			return false
		}
		path := codexRolloutForThread(codexHome, thread)
		if path == "" {
			return false
		}
		heldSeen, older := false, false
		err := scanCodexTurnStartsBackward(path, func(record codexRolloutRecord) bool {
			switch record.Payload.TurnID {
			case turn:
				// This turn's latest start follows the held turn's start
				// unless the held start was already seen.
				older = heldSeen
				return true
			case heldTurn:
				heldSeen = true
			}
			return false
		})
		return err == nil && older
	}
	at, ok := codexTurnStartTime(codexHome, thread, turn)
	if !ok {
		return false
	}
	heldAt, ok := codexTurnStartTime(codexHome, heldThread, heldTurn)
	return ok && at.Before(heldAt)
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
	err := scanCodexTurnStartsBackward(path, func(record codexRolloutRecord) bool {
		if record.Payload.TurnID != turn {
			return false
		}
		parsed, err := time.Parse(time.RFC3339Nano, record.Timestamp)
		at, ok = parsed, err == nil
		return true
	})
	return at, err == nil && ok
}

const (
	codexTurnOrderChunkBytes = 256 << 10
	// A turn start record is a few hundred bytes. Longer lines (tool output)
	// are skipped without being held in memory.
	codexTurnStartMaxLineBytes = 64 << 10
)

// scanCodexTurnStartsBackward offers the rollout's turn start records to
// visit, newest first, until visit reports it is done or the file's first
// record has been read. It streams the whole file in fixed chunks, so memory
// stays bounded however long the rollout is.
func scanCodexTurnStartsBackward(path string, visit func(codexRolloutRecord) bool) error {
	f, err := openCodexRolloutNoBlock(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	offer := func(line []byte) bool {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || len(line) > codexTurnStartMaxLineBytes ||
			(!bytes.Contains(line, []byte(`"task_started"`)) && !bytes.Contains(line, []byte(`"turn_started"`))) {
			return false
		}
		var record codexRolloutRecord
		if json.Unmarshal(line, &record) != nil || !isCodexTurnStart(record) {
			return false
		}
		return visit(record)
	}
	// pending holds the newest unterminated-on-the-left part of a line: the
	// bytes after the current chunk that still need their beginning. oversized
	// marks a line already longer than any turn start, whose remaining bytes
	// are dropped until its beginning is reached.
	var pending []byte
	oversized := false
	chunk := make([]byte, codexTurnOrderChunkBytes)
	for pos := info.Size(); pos > 0; {
		n := min(pos, int64(len(chunk)))
		pos -= n
		buf := chunk[:n]
		if _, err := f.ReadAt(buf, pos); err != nil && err != io.EOF {
			return err
		}
		for end := len(buf); ; {
			newline := bytes.LastIndexByte(buf[:end], '\n')
			if newline < 0 {
				if !oversized {
					if len(pending)+end > codexTurnStartMaxLineBytes {
						pending, oversized = pending[:0], true
					} else {
						pending = append(append(make([]byte, 0, end+len(pending)), buf[:end]...), pending...)
					}
				}
				break
			}
			if oversized {
				oversized = false
			} else if offer(append(append(make([]byte, 0, end-newline-1+len(pending)), buf[newline+1:end]...), pending...)) {
				return nil
			}
			pending = pending[:0]
			end = newline
		}
	}
	if !oversized {
		offer(pending) // the file's first line
	}
	return nil
}

// openCodexRolloutNoBlock opens a rollout for reading without following a
// final-component symlink and without blocking, and only when the opened
// file is a regular file. The rollout directory can be writable by a
// workspace command, so a FIFO or device swapped in after the path was
// resolved must not stall a reader that holds a lock.
func openCodexRolloutNoBlock(path string) (*os.File, error) {
	f, _, err := OpenHookFileNoFollow(path)
	return f, err
}
