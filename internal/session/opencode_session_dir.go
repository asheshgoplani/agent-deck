package session

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// session_move takes a 2.x session out of ProjectPath, so the binding carries the session's directory.

type openCodeServiceSessionGet struct {
	Data openCodeHTTPSessionMetadata `json:"data"`
}

// queryBoundOpenCodeServiceSession reads the bound session by id from the 2.x
// shared service. It returns currentID and records the session's directory
// while the session exists, and "" (keep the binding as is) on any failure.
func (i *Instance) queryBoundOpenCodeServiceSession(projectPath, currentID string) string {
	binary, ok := i.openCodeLaunchBinary()
	if !ok {
		logBoundOpenCodeLookupFailed(currentID, "no opencode binary")
		return ""
	}
	i.mu.Lock()
	i.openCodeDirLookupsStarted++
	lookup := i.openCodeDirLookupsStarted
	i.mu.Unlock()
	output, err := runOpenCodeServiceCall(binary, projectPath, "session.get", currentID, "")
	if err != nil {
		logBoundOpenCodeLookupFailed(currentID, err.Error())
		return ""
	}
	var got openCodeServiceSessionGet
	if err := json.Unmarshal(output, &got); err != nil {
		logBoundOpenCodeLookupFailed(currentID, err.Error())
		return ""
	}
	if got.Data.ID != currentID {
		logBoundOpenCodeLookupFailed(currentID, fmt.Sprintf("reply carries session %q", got.Data.ID))
		return ""
	}
	directory := got.Data.flatten().Directory

	i.mu.Lock()
	if i.OpenCodeSessionID == currentID && lookup > i.openCodeSessionDirLookup {
		i.OpenCodeSessionDir = directory
		i.openCodeSessionDirID = currentID
		i.openCodeSessionDirLookup = lookup
	}
	i.mu.Unlock()
	sessionLog.Debug("opencode_bound_session_found",
		slog.String("session_id", currentID),
		slog.String("dir", logging.SanitizeValue(directory)))
	return currentID
}

// openCodeSessionLocation returns the bound session id and its recorded
// directory from one snapshot, with "" for a directory recorded for another id.
// The caller must not hold i.mu.
func (i *Instance) openCodeSessionLocation() (sessionID, dir string) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.openCodeSessionLocationLocked()
}

func (i *Instance) openCodeSessionLocationLocked() (sessionID, dir string) {
	if i.OpenCodeSessionID == "" || i.openCodeSessionDirID != i.OpenCodeSessionID {
		return i.OpenCodeSessionID, ""
	}
	return i.OpenCodeSessionID, i.OpenCodeSessionDir
}

// openCodeBindingSnapshot is openCodeSessionLocation plus the detection time.
func (i *Instance) openCodeBindingSnapshot() (sessionID string, detectedAt time.Time, dir string) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	sessionID, dir = i.openCodeSessionLocationLocked()
	return sessionID, i.OpenCodeDetectedAt, dir
}

// openCodeResumeDirArg returns the positional directory argument that starts
// a resumed TUI where its session lives, or "" when that is ProjectPath or
// the directory is gone (a removed worktree falls back to ProjectPath).
func (i *Instance) openCodeResumeDirArg(dir string) string {
	if dir == "" || normalizePath(dir) == normalizePath(i.ProjectPath) {
		return ""
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return " " + shellescape.Quote(dir)
}

const toolDataOpenCodeSessionDirKey = "opencode_session_location"

// The id travels with the directory: tool_data extras outlive a rebind, so a
// directory is only trusted for the id it was recorded with.
type openCodeSessionLocation struct {
	SessionID string `json:"session_id"`
	Directory string `json:"directory"`
}

// WriteOpenCodeSessionDirToToolData merges the bound session's directory into
// tool_data, or removes the key when either value is empty.
func WriteOpenCodeSessionDirToToolData(td json.RawMessage, sessionID, dir string) json.RawMessage {
	return editToolData(td, func(m toolDataFields) bool { return applyOpenCodeSessionDir(m, sessionID, dir) })
}

func applyOpenCodeSessionDir(m toolDataFields, sessionID, dir string) bool {
	if sessionID != "" && dir != "" {
		raw, _ := json.Marshal(openCodeSessionLocation{SessionID: sessionID, Directory: dir})
		m[toolDataOpenCodeSessionDirKey] = raw
	} else {
		delete(m, toolDataOpenCodeSessionDirKey)
	}
	return true
}

// ReadOpenCodeSessionDirFromToolData returns the recorded directory when it
// was recorded for sessionID, and "" for any other id or a legacy row.
func ReadOpenCodeSessionDirFromToolData(td json.RawMessage, sessionID string) string {
	if len(td) == 0 || sessionID == "" {
		return ""
	}
	var blob struct {
		Location openCodeSessionLocation `json:"opencode_session_location"`
	}
	if err := json.Unmarshal(td, &blob); err != nil || blob.Location.SessionID != sessionID {
		return ""
	}
	return blob.Location.Directory
}

func logBoundOpenCodeLookupFailed(sessionID, cause string) {
	sessionLog.Debug("opencode_bound_session_lookup_failed",
		slog.String("session_id", sessionID),
		slog.String("error", logging.SanitizeValue(cause)))
}
