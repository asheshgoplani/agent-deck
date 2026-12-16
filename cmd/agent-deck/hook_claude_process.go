package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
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
// The handler makes ONE ownership decision per hook, early, by one structural
// rule that names no process: it counts the AGENT processes on the path from
// the hook up to the pane's root process.
//
//	hook-handler -> ... -> [agent] -> ... -> pane root (the launch receipt's leader)
//
// An agent process is identified by what the processes themselves carry, not
// by their names:
//
//   - CLAUDE_PID. Claude sets it, in the environment of every command it
//     spawns (hook commands and Bash tool calls alike), to its OWN pid; its
//     own environment does not carry it. So the hook's CLAUDE_PID names the
//     Claude that fired the hook (the firer), and a CLAUDE_PID in the
//     environment a process was started with names the agent it runs inside.
//   - A live Claude session record (<config dir>/sessions/<pid>.json whose pid
//     and procStart are the live process's): the marker an older Claude, one
//     that sets no CLAUDE_PID, still leaves.
//
// And the instance's own agent is identified by what agent-deck launched for
// it: the ownership receipt (#1873) written at spawn names the pane's initial
// process (the leader) and its attributed descendants by pid AND start
// identity, so a reused pid never matches. A process that is, right now, the
// leader's DIRECT child but no member yet (a Claude restarted by hand in the
// pane's shell after the spawn window) is recorded in the receipt by
// session.RefreshLaunchReceiptPaneChild, only when the agent last proven
// the instance's own Claude in this receipt generation is gone, and then
// verified the same way.
//
// The verdict:
//
//   - FOREIGN: two or more agent processes on the path. The hook was fired
//     inside another agent (a `claude -p`, an interactive Claude, a Codex
//     started from the session's Claude). It is dropped whole.
//   - OWNER: exactly one agent on the path, it is the hook's firer (named by
//     the hook's CLAUDE_PID; for a Claude that sets none, the one agent,
//     marked by its live record), it spawned the hook command as a hook, and
//     it is the launch receipt's leader or a member, verified live by pid and
//     start identity, with the leader on the path. Only an owner hook
//     consumes the inbox and the ledger.
//   - UNKNOWN: anything else (no marker, no receipt, a receipt that does not
//     verify, an environment that cannot be read, a record without
//     procStart, no /proc). The hook consumes nothing. Unless the agent
//     last proven the instance's own Claude in this receipt generation is
//     still alive (then the hook is a child of a healthy session), the
//     handler records the deferral (session.RecordInboxDeferred), so the
//     wait is visible and the records are never swept. It may set an
//     unattended turn origin only when none is set, and clears only one it
//     set itself.
//
// A CLAUDE_PID that leaked into the pane from outside it (a tmux server
// started from a Claude's shell passes its environment to every pane) is the
// value the pane's root process itself was started with; it is ignored. A
// CLAUDE_PROJECT_DIR the pane root was started with is inherited the same
// way: a process carrying that value proves nothing about its spawn.
//
// Residuals (docs/claude-status-hooks.md): an agent that marks nothing,
// started from the owner's hook command, inherits the hook pair and is
// taken for the owner. And a hook handler run under the session's own MCP
// server, by the server itself or by an agent below it that marks nothing
// (an older `claude -p`), is credited to the session's Claude at any Claude
// version: an MCP server gets the pair an older Claude gives its hooks.

// maxProcWalkHops bounds the whole walk (hook to the pane root or init).
const maxProcWalkHops = 32

// maxProcEnvironBytes bounds the read of one process's environment.
const maxProcEnvironBytes = 1 << 20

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
	// recordUnverified: no procStart to check (an older Claude, or a stale
	// record whose pid was reused). Not evidence either way: it leaves the
	// hook unknown, and is honoured only for the kind "bg" drop (#2683).
	recordUnverified
	// recordLive: pid and procStart are the live process's.
	recordLive
)

// hookVerdict is the one ownership decision.
type hookVerdict int

const (
	verdictUnknown hookVerdict = iota
	verdictOwner
	verdictForeign
)

// procHop is one process of the walk.
type procHop struct {
	pid int
	// envOK: the environment the process was started with was read.
	envOK bool
	// claudePID is the CLAUDE_PID in that environment (0: none): the agent
	// the process runs inside.
	claudePID int
	// projectDir/hasPD: the CLAUDE_PROJECT_DIR in that environment, which
	// Claude sets for the commands it runs as hooks (and for MCP servers),
	// never for a Bash tool call.
	projectDir string
	hasPD      bool
	// hookCtx: hasPD with a value that did not leak in from outside the
	// pane (see inspectHookAgents).
	hookCtx bool
	rec     claudeSessionRecord
	state   recordState
}

// claudeHookProcess is what the walk proved about the hook.
type claudeHookProcess struct {
	// Found: a Claude record (not a stale one) within
	// maxBgWorkerAncestorHops of the hook; Rec is it. Used for the kind
	// "bg" drop (#2683), as on main.
	Found bool
	PID   int
	Rec   claudeSessionRecord
	// Verdict and Reason: the ownership decision and a stable snake_case
	// tag for logs and tests.
	Verdict hookVerdict
	Reason  string
	// Firer is the agent named by the hook's CLAUDE_PID, when it is on the
	// path (0: none).
	Firer int
	// Agents counts the agent processes on the path.
	Agents int
	// receipt and agentPID: for an owner verdict, the live receipt it was
	// proven against and the agent it is credited to
	// (session.RecordOwnerProven).
	receipt  *procowner.Receipt
	agentPID int
}

// foreignReason names the proof that the hook was fired inside another agent
// than the instance's own, or "" when there is none. A hook with a proof is
// dropped whole, like a background worker's (#2683). agentShaped is true for
// another agent's payload shape (Codex: turn_id, Cursor: conversation_id):
// such a payload with an agent process on its path was fired by a child of
// that agent, never by the agent itself.
func (p claudeHookProcess) foreignReason(agentShaped bool) string {
	switch {
	case p.Verdict == verdictForeign:
		return p.Reason
	case agentShaped && p.Agents > 0:
		return "agent_inside_claude"
	}
	return ""
}

// hookSpawnEnv is what the hook process's own environment says about who
// spawned its command.
type hookSpawnEnv struct {
	// claudePID: the hook's CLAUDE_PID, the Claude that ran the hook
	// command (or the agent a non-hook process runs inside).
	claudePID string
	// projectDir/hasPD: the hook's CLAUDE_PROJECT_DIR.
	projectDir string
	hasPD      bool
}

// inspectClaudeHookProcess walks up from this hook's parent process.
var inspectClaudeHookProcess = func() claudeHookProcess {
	pd, hasPD := os.LookupEnv("CLAUDE_PROJECT_DIR")
	return inspectHookAgents(os.Getppid(), os.Getenv("AGENTDECK_INSTANCE_ID"),
		hookSpawnEnv{claudePID: os.Getenv("CLAUDE_PID"), projectDir: pd, hasPD: hasPD})
}

// inspectClaudeProcessFrom walks up from pid for the background-worker
// record only (no ownership decision).
func inspectClaudeProcessFrom(pid int) claudeHookProcess {
	return inspectHookAgents(pid, "", hookSpawnEnv{})
}

// claudeRecordsDirs lists the sessions dirs of every Claude config dir: the
// hook's CLAUDE_CONFIG_DIR, the profile's configured one, ~/.claude and its
// ~/.claude-* siblings (one per account). Each process of the walk adds the
// dir its own environment names.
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
	add(claudeProfileConfigDirFn())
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

// envValue returns key's value in a NUL-separated environment block.
func envValue(env []byte, key string) (string, bool) {
	prefix := []byte(key + "=")
	for _, kv := range bytes.Split(env, []byte{0}) {
		if bytes.HasPrefix(kv, prefix) {
			return string(kv[len(prefix):]), true
		}
	}
	return "", false
}

// parsePID reads a CLAUDE_PID value: a pid > 1, or 0.
func parsePID(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 1 {
		return 0
	}
	return n
}

// launchReceiptFn is a seam over session.LaunchReceiptForHook.
var launchReceiptFn = session.LaunchReceiptForHook

// launchProberFn is the start-identity source the receipt was written with.
var launchProberFn = procowner.NewProber

// refreshLaunchMemberFn is a seam over session.RefreshLaunchReceiptPaneChild.
var refreshLaunchMemberFn = session.RefreshLaunchReceiptPaneChild

// inspectHookAgents walks from pid (the hook's parent) up to the pane root
// and decides. instanceID "" decides nothing (the bg record only).
func inspectHookAgents(pid int, instanceID string, hook hookSpawnEnv) claudeHookProcess {
	p := claudeHookProcess{Reason: "no_process_evidence"}
	dirs := claudeRecordsDirs()
	anchor := tmuxServerPIDFromEnv()
	var receipt *procowner.Receipt
	if instanceID != "" {
		r, err := launchReceiptFn(instanceID)
		if err == nil {
			receipt = r
		}
	}
	leader := 0
	if receipt != nil {
		leader = receipt.Leader.PID
	}

	var chain []procHop
	reachedLeader := false
	for hop := 0; hop < maxProcWalkHops && pid > 1; hop++ {
		if anchor != 0 && pid == anchor {
			break // the pane's tmux server: above the pane root
		}
		ppid, _, ok := procParent(pid)
		h := procHop{pid: pid}
		env, envOK := procEnviron(pid)
		h.envOK = envOK
		if envOK {
			if v, ok := envValue(env, "CLAUDE_PID"); ok {
				h.claudePID = parsePID(v)
			}
			h.projectDir, h.hasPD = envValue(env, "CLAUDE_PROJECT_DIR")
		}
		hopDirs := dirs
		if v, ok := envValue(env, "CLAUDE_CONFIG_DIR"); envOK && ok && strings.TrimSpace(v) != "" {
			hopDirs = append([]string{filepath.Join(filepath.Clean(strings.TrimSpace(v)), "sessions")}, dirs...)
		}
		h.rec, h.state = readLiveClaudeRecord(hopDirs, pid)
		chain = append(chain, h)
		if leader != 0 && pid == leader {
			reachedLeader = true
			break
		}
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
	if instanceID == "" {
		return p
	}

	// A CLAUDE_PID the pane root itself was started with came from outside
	// the pane (the tmux server's environment): it names no agent here. The
	// same holds for a CLAUDE_PROJECT_DIR the pane root was started with:
	// a process carrying that inherited value proves nothing either way
	// about how it was spawned, so only a value Claude set itself (any
	// other value) counts as hook context.
	leaked := 0
	leakedPD, pdLeaked := "", false
	if reachedLeader {
		root := chain[len(chain)-1]
		leaked = root.claudePID
		leakedPD, pdLeaked = root.projectDir, root.hasPD
	}
	for i := range chain {
		chain[i].hookCtx = chain[i].hasPD && !(pdLeaked && chain[i].projectDir == leakedPD)
	}
	hookCtx := hook.hasPD && !(pdLeaked && hook.projectDir == leakedPD)
	index := map[int]int{}
	for i, h := range chain {
		index[h.pid] = i
	}
	agent := make([]bool, len(chain))
	mark := func(named, from int) {
		if named == 0 || named == leaked {
			return
		}
		// A process runs inside an agent ABOVE it: a marker naming the
		// process itself or one below it is a reused pid, not an agent.
		if j, ok := index[named]; ok && j > from {
			agent[j] = true
		}
	}
	firer := parsePID(hook.claudePID)
	if firer == leaked {
		firer = 0
	}
	mark(firer, -1)
	firerIdx, firerOnPath := index[firer]
	unreadable, unverified := false, false
	for i, h := range chain {
		if !h.envOK {
			unreadable = true
		}
		mark(h.claudePID, i)
		switch h.state {
		case recordLive:
			agent[i] = true
		case recordUnverified:
			// A record that cannot be tied to its process (no procStart)
			// may be an older Claude's: unknown, unless it is on the
			// firer itself, which its CLAUDE_PID already proves an agent.
			if !firerOnPath || i != firerIdx {
				unverified = true
			}
		}
	}
	for _, a := range agent {
		if a {
			p.Agents++
		}
	}
	if firer != 0 && firerOnPath {
		p.Firer = firer
	}

	// The agent the hook is credited to: the one its CLAUDE_PID names, or,
	// for a Claude too old to set CLAUDE_PID (none on the hook nor on any
	// process below the agent), the ONE agent on the path when that agent
	// is marked by its own live record.
	agentIdx, viaRecord := -1, false
	switch {
	case firer != 0 && firerOnPath:
		agentIdx = firerIdx
	case firer == 0 && p.Agents == 1:
		for i, a := range agent {
			if a && chain[i].state == recordLive && noClaudePIDBelow(chain, i, leaked) {
				agentIdx, viaRecord = i, true
			}
		}
	}
	wantPID := 0
	if agentIdx >= 0 && !viaRecord {
		wantPID = chain[agentIdx].pid
	}

	switch {
	case p.Agents >= 2:
		p.Verdict, p.Reason = verdictForeign, "nested_agent"
	case len(chain) == 0:
		p.Reason = "no_process_evidence"
	case agentIdx < 0 && firer == 0:
		p.Reason = "no_agent_marker"
	case agentIdx < 0:
		p.Reason = "agent_marker_off_path"
	case receipt == nil:
		p.Reason = "no_launch_receipt"
	case !reachedLeader:
		p.Reason = "launched_agent_not_on_path"
	case unreadable:
		p.Reason = "environment_unreadable"
	case unverified:
		p.Reason = "unverified_record_on_path"
	case !spawnedAsHook(chain, agentIdx, hookCtx, firer, wantPID, leaked):
		p.Reason = "not_spawned_as_hook"
	case !launchedAgent(instanceID, receipt, chain, agentIdx):
		p.Reason = "not_the_launched_agent"
	case viaRecord:
		p.Verdict, p.Reason = verdictOwner, "launched_agent_record"
	default:
		p.Verdict, p.Reason = verdictOwner, "launched_agent"
	}
	if p.Verdict == verdictOwner {
		p.receipt, p.agentPID = receipt, chain[agentIdx].pid
	}
	return p
}

// noClaudePIDBelow reports that no process below chain[idx] (and so,
// through inheritance, not the hook either) carries a CLAUDE_PID other than
// the leaked one: the agent at idx is a Claude that sets none.
func noClaudePIDBelow(chain []procHop, idx, leaked int) bool {
	for i := 0; i < idx; i++ {
		if chain[i].claudePID != 0 && chain[i].claudePID != leaked {
			return false
		}
	}
	return true
}

// launchedAgent reports whether chain[idx] is the receipt's leader or a
// member, verified live. A process that is, right now, the DIRECT child of
// the verified leader but not yet a member (a Claude restarted by hand in
// the pane's shell after the spawn window) is first recorded in the receipt
// by agent-deck's member refresh, which runs only when the agent proven
// earlier in this receipt generation is gone, and then verified by the same
// rule.
func launchedAgent(instanceID string, receipt *procowner.Receipt, chain []procHop, idx int) bool {
	pid := chain[idx].pid
	if launchedIdentity(receipt, pid) {
		return true
	}
	if idx != len(chain)-2 {
		return false
	}
	refreshed, err := refreshLaunchMemberFn(instanceID, pid)
	return err == nil && refreshed != nil && launchedIdentity(refreshed, pid)
}

// spawnedAsHook reports whether the agent at idx ran the hook's command AS
// A HOOK: the process it spawned on the hook's path (or the hook itself) was
// started with CLAUDE_PROJECT_DIR and with wantPID as its CLAUDE_PID (the
// agent's own pid; 0 for a Claude too old to set one), the pair Claude
// gives a hook command. A Bash tool call gets CLAUDE_PID without
// CLAUDE_PROJECT_DIR, an MCP server CLAUDE_PROJECT_DIR without CLAUDE_PID:
// a hook reached through either was fired by something the agent started
// (another agent, a script), not by the agent. When the agent itself was
// started with a CLAUDE_PROJECT_DIR of its own (not the pane's inherited
// one), the pair proves nothing. hookClaudePID is the hook's CLAUDE_PID with
// a leaked value already removed; a hop carrying the leaked value carries
// none of its own.
func spawnedAsHook(chain []procHop, idx int, hookCtx bool, hookClaudePID, wantPID, leaked int) bool {
	if chain[idx].hookCtx {
		return false
	}
	if idx == 0 {
		return hookCtx && hookClaudePID == wantPID
	}
	child := chain[idx-1]
	childPID := child.claudePID
	if childPID == leaked {
		childPID = 0
	}
	return child.hookCtx && childPID == wantPID
}

// launchedIdentity reports whether pid is, right now, the receipt's leader or
// one of its attributed members: same pid AND same start identity, measured
// by the provider that wrote the receipt, in the same boot.
func launchedIdentity(r *procowner.Receipt, pid int) bool {
	prober := launchProberFn()
	if r == nil || r.Provider != prober.Name() {
		return false
	}
	if boot, err := prober.BootID(); err != nil || boot != r.BootID {
		return false
	}
	leaderInfo, err := prober.Inspect(r.Leader.PID)
	if err != nil || leaderInfo.StartID != r.Leader.StartID {
		return false // the pane root is gone or its pid was reused
	}
	for _, m := range r.All() {
		if m.PID != pid {
			continue
		}
		if m.PID == r.Leader.PID {
			return true
		}
		info, err := prober.Inspect(pid)
		return err == nil && info.StartID == m.StartID
	}
	return false
}

// procStartFn is a seam over send.ProcStart.
var procStartFn = send.ProcStart

// readLiveClaudeRecord finds pid's Claude record in dirs and says how far it
// is tied to the live process at pid. A record naming another pid, or whose
// procStart is not the live process's (a stale record of a crashed Claude
// whose pid was reused), is ignored.
func readLiveClaudeRecord(dirs []string, pid int) (claudeSessionRecord, recordState) {
	var unverified claudeSessionRecord
	found := false
	for _, dir := range dirs {
		rec, ok := readClaudeSessionRecord(dir, pid)
		if !ok || (rec.PID != 0 && rec.PID != pid) {
			continue
		}
		if rec.ProcStart == "" {
			if !found {
				unverified, found = rec, true
			}
			continue
		}
		if live, err := procStartFn(pid); err == nil && live == rec.ProcStart {
			return rec, recordLive
		}
	}
	if found {
		return unverified, recordUnverified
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

// claudeInstanceFn is a test seam over session.IsClaudeInstance.
var claudeInstanceFn = session.IsClaudeInstance
