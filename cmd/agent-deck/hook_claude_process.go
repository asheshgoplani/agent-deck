package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3617: a headless `claude -p` started inside a pane (a Bash tool call,
// a plugin, a hook) inherits AGENTDECK_INSTANCE_ID, so its hooks reach this
// handler under the pane's instance. Its prompt and Stop hooks drained the
// pane's inbox and ledger, wrote the pane's status, spooled its text into the
// pane's comms ledger and moved the pane's turn origin.
//
// The handler makes ONE ownership decision per hook, early, from evidence a
// hook payload cannot forge: the process tree, each process's name, and
// Claude's own session records (<config dir>/sessions/<pid>.json).
//
// The walk goes from the hook up to the pane's tmux server:
//
//	hook-handler -> [sh] -> firer -> ... -> pane's own Claude -> ... -> tmux server
//
//   - the FIRER is the hook's nearest ancestor that is not a shell or a
//     plain exec wrapper: the process that ran the hook command;
//   - the firer is a Claude when its name is "claude" or it holds a live
//     Claude record;
//   - it is NESTED (a descendant of another Claude) when a live Claude record
//     sits above it, below the tmux server;
//   - it is the PANE'S OWN Claude when the walk reaches the pane's tmux
//     server with no live Claude record above the firer.
//
// Records are read from every Claude config dir the user has (the hook's
// CLAUDE_CONFIG_DIR, ~/.claude, ~/.claude-*): a child run under another
// account's config dir still finds its parent's record. A record counts only
// for the process that wrote it: its pid and procStart must be the live
// process's, so a stale record left by a crash, whose pid was reused, is
// ignored. A missing or stale record therefore never makes the pane's own
// Claude look foreign; it can only leave a hook unproven (records wait).

// maxProcWalkHops bounds the whole walk (hook to tmux server or init).
const maxProcWalkHops = 32

// maxClaudeSessionRecordBytes bounds the read of one Claude session record; a
// real one is a few hundred bytes.
const maxClaudeSessionRecordBytes = 64 << 10

// maxClaudeConfigDirs bounds the config dirs whose records are consulted.
const maxClaudeConfigDirs = 16

// claudeSessionRecord is the part of <config dir>/sessions/<pid>.json read here.
type claudeSessionRecord struct {
	Kind       string
	Entrypoint string
	SessionID  string
	// PID and ProcStart tie the record to the process that wrote it.
	PID       int
	ProcStart string
}

// recordState says how far a record is tied to the live process at its pid.
type recordState int

const (
	recordNone recordState = iota
	// recordUnverified: no procStart to check (an older Claude). Honoured
	// only where main honoured it (the kind "bg" drop, #2683).
	recordUnverified
	// recordLive: pid and procStart are the live process's.
	recordLive
)

// procHop is one process of the walk.
type procHop struct {
	pid   int
	comm  string
	rec   claudeSessionRecord
	state recordState
}

func (h procHop) commIsClaude() bool { return h.comm == "claude" }

// claudeIsh: the process is a Claude by its name or by a live record.
func (h procHop) claudeIsh() bool { return h.commIsClaude() || h.state == recordLive }

// claudeHookProcess is what the process walk proved about the hook's firer.
type claudeHookProcess struct {
	// Found: a Claude record (not a stale one) within
	// maxBgWorkerAncestorHops of the hook; Rec is it. Used for the kind
	// "bg" drop (#2683), as on main.
	Found bool
	PID   int
	Rec   claudeSessionRecord
	// Firer is the process that ran the hook command (0: not identified).
	Firer       int
	FirerClaude bool
	// FirerRec is the firer's own live record (FirerLive), if any.
	FirerRec  claudeSessionRecord
	FirerLive bool
	// Nested: a live Claude record above the firer, below the tmux server.
	Nested bool
	// ClaudeAbove: a Claude (live record, or by name in the pane of $TMUX)
	// above the hook: the hook's firer runs inside a Claude.
	ClaudeAbove bool
	// InPane: the walk reached the pane's tmux server.
	InPane bool
	// dirs are the Claude config dirs' sessions dirs that were read.
	dirs []string
}

// headless reports a Claude run by the SDK or `claude -p` (entrypoint
// "sdk-cli", "sdk-ts", ...), by the firer's own live record. agent-deck
// never launches a pane's own Claude that way.
func (p claudeHookProcess) headless() bool {
	return p.FirerLive && strings.HasPrefix(p.FirerRec.Entrypoint, "sdk")
}

// foreignReason names the proof that the hook comes from another process
// than the pane's own Claude, or "" when there is none. A hook with a proof
// is dropped whole, like a background worker's (#2683). agentShaped is true
// for another agent's payload shape (Codex: turn_id, Cursor:
// conversation_id): such a payload fired inside a Claude is that Claude's
// child, never the pane's own Claude.
func (p claudeHookProcess) foreignReason(agentShaped bool) string {
	switch {
	case p.FirerClaude && p.headless():
		return "headless_claude"
	case p.FirerClaude && p.Nested:
		return "nested_claude"
	case agentShaped && p.ClaudeAbove:
		return "agent_inside_claude"
	}
	return ""
}

// paneClaude reports positive proof that the hook was fired by the pane's
// own interactive Claude: the firer is a Claude, the walk reached the pane's
// tmux server with no live Claude record above it, and its own live record
// (when it has one) is an interactive "cli" one.
func (p claudeHookProcess) paneClaude() bool {
	if !p.FirerClaude || !p.InPane || p.Nested {
		return false
	}
	if p.FirerLive {
		return p.FirerRec.Entrypoint == "cli"
	}
	return true
}

// inspectClaudeHookProcess walks up from this hook's parent process.
var inspectClaudeHookProcess = func() claudeHookProcess {
	return inspectClaudeProcessFrom(os.Getppid())
}

// claudeRecordsDirs lists the sessions dirs of every Claude config dir: the
// hook's CLAUDE_CONFIG_DIR, the profile's configured one, ~/.claude and its
// ~/.claude-* siblings (one per account).
func claudeRecordsDirs() []string {
	home, err := sandboxguard.HomeJoin("Claude config dir (~/.claude)", ".claude")
	if err != nil {
		home = ""
	}
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" || len(dirs) >= maxClaudeConfigDirs {
			return
		}
		d = filepath.Join(filepath.Clean(d), "sessions")
		if !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	add(os.Getenv("CLAUDE_CONFIG_DIR"))
	if home != "" {
		add(home)
		if matches, err := filepath.Glob(home + "*"); err == nil {
			for _, m := range matches {
				if fi, err := os.Stat(m); err == nil && fi.IsDir() {
					add(m)
				}
			}
		}
	}
	add(claudeProfileConfigDirFn())
	return dirs
}

// claudeProfileConfigDirFn is the profile's configured Claude config dir.
var claudeProfileConfigDirFn = func() string { return session.GetClaudeConfigDir() }

// tmuxServerPIDFromEnv returns the server pid named by $TMUX
// ("socket,pid,session"), or 0.
func tmuxServerPIDFromEnv() int {
	parts := strings.Split(os.Getenv("TMUX"), ",")
	if len(parts) < 2 {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil || pid <= 1 {
		return 0
	}
	return pid
}

// hookWrapperComms are processes that sit between a Claude and the hook
// command without being the hook's firer: shells and plain exec wrappers.
var hookWrapperComms = map[string]bool{
	"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true, "mksh": true,
	"fish": true, "busybox": true, "env": true, "timeout": true, "nice": true,
	"nohup": true, "stdbuf": true, "setsid": true, "flock": true, "ionice": true,
	"time": true,
}

func inspectClaudeProcessFrom(pid int) claudeHookProcess {
	p := claudeHookProcess{dirs: claudeRecordsDirs()}
	anchor := tmuxServerPIDFromEnv()
	var chain []procHop
	anchored := false
	for hop := 0; hop < maxProcWalkHops && pid > 1; hop++ {
		ppid, comm, ok := procParent(pid)
		if ok && isTmuxServerComm(comm) {
			// The pane's own tmux server: the one $TMUX names, or any when
			// $TMUX is unset.
			p.InPane = anchor == 0 || anchor == pid
			anchored = anchor != 0 && anchor == pid
			break
		}
		h := procHop{pid: pid, comm: comm}
		h.rec, h.state = readLiveClaudeRecord(p.dirs, pid)
		chain = append(chain, h)
		if !ok {
			break
		}
		pid = ppid
	}
	// The nearest record within maxBgWorkerAncestorHops (#2683 semantics).
	for i, h := range chain {
		if i >= maxBgWorkerAncestorHops {
			break
		}
		if h.state != recordNone {
			p.Found, p.PID, p.Rec = true, h.pid, h.rec
			break
		}
	}
	// The firer: the nearest process that is not a shell or exec wrapper
	// (an unverifiable record on a shell does not make it one).
	firer := -1
	for i, h := range chain {
		if i >= maxBgWorkerAncestorHops {
			break
		}
		if h.claudeIsh() || !hookWrapperComms[h.comm] {
			firer = i
			break
		}
	}
	for i, h := range chain {
		if firer < 0 || i <= firer {
			continue
		}
		if h.state == recordLive {
			p.Nested, p.ClaudeAbove = true, true
		}
		// By name only inside the pane $TMUX names: a process called
		// "claude" outside it proves nothing about this pane.
		if anchored && h.commIsClaude() {
			p.ClaudeAbove = true
		}
	}
	if firer >= 0 {
		f := chain[firer]
		p.Firer = f.pid
		p.FirerClaude = f.claudeIsh()
		if f.state == recordLive {
			p.FirerRec, p.FirerLive = f.rec, true
		}
	}
	return p
}

// isTmuxServerComm matches the tmux server's process name ("tmux: server"
// on Linux, "tmux" on macOS).
func isTmuxServerComm(comm string) bool {
	return comm == "tmux" || strings.HasPrefix(comm, "tmux:")
}

// procStartFn is a seam over send.ProcStart.
var procStartFn = send.ProcStart

// readLiveClaudeRecord finds pid's Claude record in dirs and says how far it
// is tied to the live process at pid. A record naming another pid, or whose
// procStart is not the live process's (a stale record of a crashed Claude
// whose pid was reused), is ignored.
func readLiveClaudeRecord(dirs []string, pid int) (claudeSessionRecord, recordState) {
	for _, dir := range dirs {
		rec, ok := readClaudeSessionRecord(dir, pid)
		if !ok || (rec.PID != 0 && rec.PID != pid) {
			continue
		}
		if rec.ProcStart == "" {
			return rec, recordUnverified
		}
		if live, err := procStartFn(pid); err == nil && live == rec.ProcStart {
			return rec, recordLive
		}
	}
	return claudeSessionRecord{}, recordNone
}

// readClaudeSessionRecord reads <dir>/<pid>.json without following a
// symlink, never blocking on a FIFO, with a size bound. Each field is
// decoded on its own, so a field of an unexpected type never hides the
// others (a bad entrypoint must not hide kind "bg").
func readClaudeSessionRecord(dir string, pid int) (claudeSessionRecord, bool) {
	data, err := session.ReadHookMarker(filepath.Join(dir, strconv.Itoa(pid)+".json"), maxClaudeSessionRecordBytes)
	if err != nil {
		return claudeSessionRecord{}, false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return claudeSessionRecord{}, false
	}
	var recPID int
	if v, ok := raw["pid"]; ok && json.Unmarshal(v, &recPID) != nil {
		recPID = -1 // present but not a number: never this process's
	}
	return claudeSessionRecord{
		Kind:       strings.TrimSpace(rawString(raw["kind"])),
		Entrypoint: strings.TrimSpace(rawString(raw["entrypoint"])),
		SessionID:  strings.TrimSpace(rawString(raw["sessionId"])),
		PID:        recPID,
		ProcStart:  strings.TrimSpace(rawString(raw["procStart"])),
	}, true
}

// maxAliveScan bounds the records boundSessionAliveElsewhere reads per dir.
const maxAliveScan = 512

// boundSessionAliveElsewhere reports whether a live Claude process other than
// exclude records sessionID as its conversation, in any config dir: the
// instance's bound conversation still runs, in another process than the
// hook's. Only a record tied to its live process counts.
func boundSessionAliveElsewhere(dirs []string, sessionID string, exclude int) bool {
	if sessionID == "" {
		return false
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		n := 0
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			pid, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".json"))
			if err != nil || pid <= 1 || pid == exclude {
				continue
			}
			if n++; n > maxAliveScan {
				break
			}
			rec, ok := readClaudeSessionRecord(dir, pid)
			if !ok || rec.SessionID != sessionID || rec.ProcStart == "" || (rec.PID != 0 && rec.PID != pid) {
				continue
			}
			if live, err := procStartFn(pid); err == nil && live == rec.ProcStart {
				return true
			}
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

// claudeInstanceFn is a test seam over session.IsClaudeInstance.
var claudeInstanceFn = session.IsClaudeInstance

// decideClaudeHookOwnership proves the hook the instance's own Claude, or
// leaves it unproven. A firer under a live Claude is never proven. Proofs,
// in order:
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
	if proc.Nested {
		// The firer runs under a live Claude, so it is that Claude's
		// descendant and never the pane's own Claude, whatever id it
		// claims (a non-Claude firer: a hook run through an unknown
		// process inside the pane's Claude). Its hook still runs; it
		// consumes nothing.
		return claudeHookOwnership{Reason: "descendant_process", Bound: bound}
	}
	if bound != "" && bound == sid {
		return claudeHookOwnership{Owner: true, Reason: "bound", Bound: bound}
	}
	if proc.paneClaude() {
		if bound != "" && boundSessionAliveElsewhere(proc.dirs, bound, proc.Firer) {
			return claudeHookOwnership{Reason: "bound_session_alive_elsewhere", Bound: bound}
		}
		return claudeHookOwnership{Owner: true, Reason: "pane_claude", Bound: bound}
	}
	return claudeHookOwnership{Reason: "unproven_session_id", Bound: bound}
}
