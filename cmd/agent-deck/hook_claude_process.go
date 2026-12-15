package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3617: a headless `claude -p` started inside a pane (a Bash tool call,
// a plugin, a hook) inherits AGENTDECK_INSTANCE_ID, so its hooks reach this
// handler under the pane's instance. Its prompt and Stop hooks drained the
// pane's inbox and ledger, wrote the pane's status, spooled its text into the
// pane's comms ledger and moved the pane's turn origin.
//
// The handler makes ONE ownership decision per hook, early, from evidence a
// hook payload cannot forge: the process tree and Claude's own session
// records (~/.claude/sessions/<pid>.json, written by every Claude process).
//
// The walk goes from the hook up to the pane's tmux server:
//
//	hook-handler -> [sh] -> firing Claude -> ... -> tmux server
//
//   - the firing Claude is the first process with a record, within
//     maxBgWorkerAncestorHops of the hook;
//   - it is NESTED when another Claude record sits between it and the tmux
//     server: a Claude started from inside the pane's Claude;
//   - it is the PANE'S OWN when the walk reaches the tmux server with no
//     other Claude record on the way.

// maxProcWalkHops bounds the whole walk (hook to tmux server or init).
const maxProcWalkHops = 32

// maxClaudeSessionRecordBytes bounds the read of one Claude session record; a
// real one is a few hundred bytes.
const maxClaudeSessionRecordBytes = 64 << 10

// claudeSessionRecord is the part of ~/.claude/sessions/<pid>.json read here.
type claudeSessionRecord struct {
	Kind       string
	Entrypoint string
	SessionID  string
}

// claudeHookProcess is what the process walk proved about the hook's firer.
type claudeHookProcess struct {
	// Found: a Claude record within maxBgWorkerAncestorHops of the hook.
	Found bool
	PID   int
	Rec   claudeSessionRecord
	// Nested: another Claude record above the firing Claude, below the tmux
	// server (or init).
	Nested bool
	// InPane: the walk from the firing Claude reached a tmux server with no
	// other Claude record on the way.
	InPane bool
	// claudeDir is where the records were read.
	claudeDir string
}

// headless reports a Claude run by the SDK or `claude -p` (entrypoint
// "sdk-cli", "sdk-ts", ...). agent-deck never launches a pane's own Claude
// that way.
func (p claudeHookProcess) headless() bool {
	return p.Found && strings.HasPrefix(p.Rec.Entrypoint, "sdk")
}

// foreignReason names the proof that the hook comes from another Claude than
// the pane's own, or "" when there is none. A hook with a proof is dropped
// whole, like a background worker's (#2683).
func (p claudeHookProcess) foreignReason() string {
	switch {
	case p.headless():
		return "headless_claude"
	case p.Nested:
		return "nested_claude"
	}
	return ""
}

// paneClaude reports positive proof that the hook was fired by the pane's
// own interactive Claude.
func (p claudeHookProcess) paneClaude() bool {
	return p.Found && p.InPane && !p.Nested && p.Rec.Entrypoint == "cli"
}

// inspectClaudeHookProcess walks up from this hook's parent process.
var inspectClaudeHookProcess = func() claudeHookProcess {
	return inspectClaudeProcessFrom(os.Getppid())
}

func claudeRecordsDir() string {
	claudeDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if claudeDir == "" {
		dir, err := sandboxguard.HomeJoin("Claude config dir (~/.claude)", ".claude")
		if err != nil {
			return ""
		}
		claudeDir = dir
	}
	return filepath.Join(claudeDir, "sessions")
}

func inspectClaudeProcessFrom(pid int) claudeHookProcess {
	p := claudeHookProcess{claudeDir: claudeRecordsDir()}
	if p.claudeDir == "" {
		return p
	}
	for hop := 0; hop < maxProcWalkHops && pid > 1; hop++ {
		ppid, comm, ok := procParent(pid)
		if ok && isTmuxServerComm(comm) {
			p.InPane = p.Found
			return p
		}
		if rec, found := readClaudeSessionRecord(p.claudeDir, pid); found {
			if p.Found {
				p.Nested = true
				return p
			}
			if hop >= maxBgWorkerAncestorHops {
				// A Claude far above the hook, none near it: the hook's
				// firer is no Claude with a record. No evidence either way.
				return p
			}
			p.Found, p.PID, p.Rec = true, pid, rec
		}
		if !ok {
			return p
		}
		pid = ppid
	}
	return p
}

// isTmuxServerComm matches the tmux server's process name ("tmux: server"
// on Linux, "tmux" on macOS).
func isTmuxServerComm(comm string) bool {
	return comm == "tmux" || strings.HasPrefix(comm, "tmux:")
}

// readClaudeSessionRecord reads ~/.claude/sessions/<pid>.json without
// following a symlink, never blocking on a FIFO, with a size bound. Each
// field is decoded on its own, so a field of an unexpected type never hides
// the others (a bad entrypoint must not hide kind "bg").
func readClaudeSessionRecord(dir string, pid int) (claudeSessionRecord, bool) {
	data, err := session.ReadHookMarker(filepath.Join(dir, strconv.Itoa(pid)+".json"), maxClaudeSessionRecordBytes)
	if err != nil {
		return claudeSessionRecord{}, false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return claudeSessionRecord{}, false
	}
	return claudeSessionRecord{
		Kind:       strings.TrimSpace(rawString(raw["kind"])),
		Entrypoint: strings.TrimSpace(rawString(raw["entrypoint"])),
		SessionID:  strings.TrimSpace(rawString(raw["sessionId"])),
	}, true
}

// maxAliveScan bounds the records boundSessionAliveElsewhere reads.
const maxAliveScan = 512

// boundSessionAliveElsewhere reports whether a live Claude process other than
// exclude records sessionID as its conversation: the instance's bound
// conversation still runs, in another process than the hook's.
func boundSessionAliveElsewhere(dir, sessionID string, exclude int) bool {
	if dir == "" || sessionID == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for i, e := range entries {
		if i >= maxAliveScan {
			break
		}
		pid, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil || pid <= 1 || pid == exclude || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if rec, ok := readClaudeSessionRecord(dir, pid); ok && rec.SessionID == sessionID && processAlive(pid) {
			return true
		}
	}
	return false
}

// validHookSessionID accepts a session id from hook stdin as an identity: a
// short, printable, single-line token.
func validHookSessionID(id string) bool {
	if id == "" || len(id) > 256 {
		return false
	}
	for _, r := range id {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// claudeHookOwnership is the one ownership decision for a Claude-shaped turn
// edge (prompt, Stop, SessionStart) that no proof marked foreign.
type claudeHookOwnership struct {
	// Owner: proven the instance's own Claude. It may consume the inbox and
	// the ledger. Every other hook leaves the records queued.
	Owner bool
	// Reason is a stable snake_case tag for logs and tests.
	Reason string
	// Bound is the instance's stored claude_session_id ("" when unbound).
	Bound string
}

// boundClaudeSessionIDFn is a test seam over session.BoundClaudeSessionID.
var boundClaudeSessionIDFn = session.BoundClaudeSessionID

// decideClaudeHookOwnership proves the hook the instance's own Claude, or
// leaves it unproven. Proofs, in order:
//
//   - its session_id is the instance's stored claude_session_id;
//   - the process walk shows the pane's own interactive Claude, unless the
//     stored conversation is still alive in another Claude process.
//
// Anything else (no session_id, a malformed one, no process evidence and a
// different id) is unproven: it may not consume the inbox or the ledger, and
// the records wait for a proven hook. Everything else the hook does runs as
// for the instance's own Claude, so no status, spool line or turn-origin
// marker of a legitimate id change (/clear, /resume, a client update, a
// restart before the new id is saved) is lost.
func decideClaudeHookOwnership(instanceID, hookSessionID string, proc claudeHookProcess) claudeHookOwnership {
	sid := strings.TrimSpace(hookSessionID)
	if sid == "" {
		return claudeHookOwnership{Reason: "no_session_id"}
	}
	if !validHookSessionID(sid) {
		return claudeHookOwnership{Reason: "invalid_session_id"}
	}
	bound := strings.TrimSpace(boundClaudeSessionIDFn(instanceID))
	if bound != "" && bound == sid {
		return claudeHookOwnership{Owner: true, Reason: "bound", Bound: bound}
	}
	if proc.paneClaude() {
		if bound != "" && boundSessionAliveElsewhere(proc.claudeDir, bound, proc.PID) {
			return claudeHookOwnership{Reason: "bound_session_alive_elsewhere", Bound: bound}
		}
		return claudeHookOwnership{Owner: true, Reason: "pane_claude", Bound: bound}
	}
	return claudeHookOwnership{Reason: "unproven_session_id", Bound: bound}
}
