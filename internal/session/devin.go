package session

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/recall/query"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Devin CLI adapter.
//
// Devin is Cognition's interactive terminal agent (the `devin` binary):
//
//	devin                          # interactive TUI
//	devin -c | --continue          # continue the most recent conversation
//	devin -r | --resume [<id>]     # resume a conversation (id optional)
//	devin list                     # list sessions in the current directory
//
// agent-deck integrates devin at the same level as muse: launch the TUI in
// a tmux pane with env_file sourcing. Per-tool flags and config sections do
// not exist for devin; the launch is the bare binary.
//
// Status detection: content patterns in internal/tmux/patterns.go, anchored
// on the live status line captured from a running pane — busy
// "… (esc twice to interrupt)", idle composer hints ("Type @ to mention
// files" …). Session discovery lives in devin_discovery.go: Devin records
// every local session in ~/.local/share/devin/cli/sessions.db, read
// read-only. The id this instance's run created is captured after spawn
// (PostStartSync and the status pass) from the session its pane's devin
// process holds, and persisted as devin_session_id; a restart resumes it
// with `devin --resume <id>`, re-discovering it first when none is recorded.

// GetDevinCommand returns the devin command to launch: the command of a
// [tools.devin] entry, which users set while devin was a custom tool and
// which stays honored now that it is built in, else the bare binary.
func GetDevinCommand() string {
	return GetToolCommand("devin")
}

// buildDevinCommand builds the launch command for a Devin session.
// Applies env sourcing. If baseCommand differs from the bare tool name
// "devin", it is treated as a user-supplied passthrough command and returned
// without flag injection — matching the buildMuseCommand pattern.
func (i *Instance) buildDevinCommand(baseCommand string) string {
	if i.Tool != "devin" {
		return baseCommand
	}

	envPrefix := i.buildEnvSourceCommand() + i.agentDeckEnvExports()

	// Passthrough: custom command from CLI (not the bare name)
	trimmed := strings.TrimSpace(baseCommand)
	if trimmed != "" && trimmed != "devin" {
		return envPrefix + trimmed
	}

	return envPrefix + GetDevinCommand()
}

// buildDevinResumeCommand builds the launch command that resumes a known
// devin session: the base command plus `--resume <id>` (devin's resume flag
// accepts an optional session id). An empty session ID falls back to a fresh
// launch rather than emitting a bare `--resume`, which would open devin's
// interactive session picker and wedge the pane.
//
// The base mirrors buildDevinCommand exactly: the instance's persisted
// command when it is a non-bare custom invocation, otherwise the default.
func (i *Instance) buildDevinResumeCommand(sessionID string) string {
	if i.Tool != "devin" {
		return ""
	}
	if strings.TrimSpace(sessionID) == "" {
		return i.buildDevinCommand(i.Command)
	}
	envPrefix := i.buildEnvSourceCommand() + i.agentDeckEnvExports()
	base := GetDevinCommand()
	if trimmed := strings.TrimSpace(i.Command); trimmed != "" && trimmed != "devin" {
		base = trimmed
	}
	return envPrefix + base + " --resume " + shellescape.Quote(strings.TrimSpace(sessionID))
}

// devinResumeTarget returns the devin session id a restart should resume:
// the recorded binding first, else the newest devin session bound to the
// instance's working directory (bounded by the instance's last start, so a
// restart cannot rebind to an older unrelated conversation). A discovery hit
// is recorded so the next restart does not have to scan again.
func (i *Instance) devinResumeTarget() string {
	if sid := i.devinRecordedResumeID(); sid != "" {
		return sid
	}
	epoch, bound := i.devinScanStart()
	if _, ok := i.claimDevinSession(bound, epoch); !ok {
		return ""
	}
	return i.devinBindingID()
}

// devinRecordedResumeID is the conversation this instance already owns: its
// Devin binding, else the generic session id a legacy [tools.devin] entry
// with resume_flag recorded before devin was built in (scope-checked by
// GetGenericSessionID). "" when neither exists.
func (i *Instance) devinRecordedResumeID() string {
	if sid := i.devinBindingID(); sid != "" {
		return sid
	}
	return strings.TrimSpace(i.GetGenericSessionID())
}

// devinRecordedResumeIDWith is devinRecordedResumeID with the generic id's
// scope taken from f, a locked copy (#3639).
func (i *Instance) devinRecordedResumeIDWith(f DisplayFields) string {
	if sid := i.devinBindingID(); sid != "" {
		return sid
	}
	return strings.TrimSpace(i.GenericSessionIDWith(f))
}

// devinStartCommand is the launch command of Start and StartWithMessage:
// resume the conversation this instance owns when it has one, so a stopped
// session that is started again continues it instead of opening a new one
// detection would then never capture. Otherwise a fresh launch, stamped as a
// new spawn for the discovery bound.
func (i *Instance) devinStartCommand() string {
	if sid := i.devinRecordedResumeID(); sid != "" {
		return i.buildDevinResumeCommand(sid)
	}
	i.beginDevinSpawn()
	return i.buildDevinCommand(i.Command)
}

// beginDevinSpawn stamps a fresh devin launch: DevinStartedAt lower-bounds
// the sessions.db scan, and the new epoch makes any discovery still in
// flight for the previous spawn unable to bind (recordDevinSession).
func (i *Instance) beginDevinSpawn() {
	i.devinLifeMu.Lock()
	defer i.devinLifeMu.Unlock()
	i.devinMu.Lock()
	i.DevinStartedAt = time.Now().UnixMilli()
	i.devinEpoch++
	i.devinAwaitingSpawn = false
	i.devinScans = 0
	i.devinMu.Unlock()
}

// clearDevinBinding drops the binding for a fresh restart: in memory, in
// the store, and DEVIN_SESSION_ID in the pane's environment (which
// SyncSessionIDsFromTmux would otherwise adopt back). It clears under
// devinLifeMu, the guard recordDevinSession holds from its epoch check
// through publishing. So a bind either finishes before the clear, which
// then removes it, or sees the advanced epoch and publishes nothing.
//
// The empty binding is saved before the pane variable is unset. If the save
// fails, the fresh restart fails and the old process keeps running, so the
// in-memory binding is put back to match the store, which still holds the
// old id, and the pane variable is left as it was.
func (i *Instance) clearDevinBinding() error {
	devinClearLocking(i)
	i.devinLifeMu.Lock()
	defer i.devinLifeMu.Unlock()
	i.devinMu.Lock()
	prevSID, prevAt, prevStarted := i.DevinSessionID, i.DevinDetectedAt, i.DevinStartedAt
	i.DevinSessionID = ""
	i.DevinDetectedAt = time.Time{}
	i.DevinStartedAt = 0
	i.lastDevinScanAt = time.Time{}
	i.devinScans = 0
	i.devinEpoch++
	// Until the next spawn stamps its start, LastStartedAt still holds the
	// previous run's start, and a scan under it would find and bind the
	// conversation this clear just dropped. claimDevinSession refuses while
	// this is set; beginDevinSpawn clears it.
	i.devinAwaitingSpawn = true
	i.devinMu.Unlock()
	if err := i.persistDevinSessionCleared(); err != nil {
		i.devinMu.Lock()
		i.DevinSessionID, i.DevinDetectedAt, i.DevinStartedAt = prevSID, prevAt, prevStarted
		i.devinAwaitingSpawn = false
		i.devinMu.Unlock()
		return err
	}
	if ts := i.tmuxSession; ts != nil {
		_ = ts.UnsetEnvironment("DEVIN_SESSION_ID")
	}
	return nil
}

// devinClearLocking runs in clearDevinBinding just before it takes
// devinLifeMu. Tests use it to know the clear has reached the guard.
var devinClearLocking = func(*Instance) {}

// devinScanStart is the epoch and discovery bound a scan runs under, read
// together under devinMu. Read separately, a fresh restart between the two
// reads paired the previous spawn's bound with the new epoch, and an old
// conversation passed recordDevinSession's epoch check.
func (i *Instance) devinScanStart() (epoch uint64, bound time.Time) {
	i.devinMu.Lock()
	epoch, started := i.devinEpoch, i.DevinStartedAt
	i.devinMu.Unlock()
	return epoch, devinBoundFrom(i.LastStartedAt, started)
}

// devinBinding snapshots the recorded binding: both fields from one
// observation, read under devinMu like every write to them.
func (i *Instance) devinBinding() (sessionID string, detectedAt time.Time) {
	i.devinMu.Lock()
	defer i.devinMu.Unlock()
	return strings.TrimSpace(i.DevinSessionID), i.DevinDetectedAt
}

func (i *Instance) devinBindingID() string {
	sid, _ := i.devinBinding()
	return sid
}

func (i *Instance) devinCurrentEpoch() uint64 {
	i.devinMu.Lock()
	defer i.devinMu.Unlock()
	return i.devinEpoch
}

// devinDiscoveryBound is the earliest a session row this instance's current
// run created can be stamped: the later of the persisted LastStartedAt and
// the in-process DevinStartedAt. Zero when neither is known (an instance
// that never started here or in a saved row).
func (i *Instance) devinDiscoveryBound() time.Time {
	_, bound := i.devinScanStart()
	return bound
}

func devinBoundFrom(lastStarted time.Time, started int64) time.Time {
	bound := lastStarted
	if started > 0 {
		if t := time.UnixMilli(started); t.After(bound) {
			bound = t
		}
	}
	return bound
}

// devinTranscriptSource is where a local Devin instance's conversation lives:
// Devin's session store and the session id this instance recorded. Only the
// recorded id is used. Discovering the newest same-directory session, as a
// restart may, could show another instance's conversation, and in a read
// path a wrong transcript is worse than none.
func devinTranscriptSource(inst *Instance) (path, sessionID string, err error) {
	switch {
	case inst == nil || inst.Tool != "devin":
		return "", "", fmt.Errorf("Devin transcript requires a Devin instance")
	case !inst.TranscriptIsResolvableLocally() || inst.IsSandboxed():
		return "", "", fmt.Errorf("the Devin session is not on this machine")
	}
	if sessionID = inst.devinBindingID(); sessionID == "" {
		return "", "", fmt.Errorf("no Devin session id recorded yet")
	}
	if path = GetDevinSessionsDBPath(); path == "" {
		return "", "", fmt.Errorf("cannot resolve the Devin session store")
	}
	return path, sessionID, nil
}

// devinRowsSource is LiveRowsSource for a Devin instance.
func devinRowsSource(inst *Instance) (query.RowsSource, query.RowsSession, error) {
	path, sid, err := devinTranscriptSource(inst)
	if err != nil {
		return query.RowsSource{}, query.RowsSession{}, fmt.Errorf("session %s has %w: %v", inst.Title, ErrNoNativeTranscript, err)
	}
	src := query.RowsSource{Harness: query.DevinHarness, Path: path, NativeID: sid}
	sess := query.RowsSession{ID: inst.ID, Harness: query.DevinHarness, NativeID: sid, Path: path, Title: inst.Title, Cwd: inst.EffectiveWorkingDir()}
	return src, sess, nil
}

// Devin writes its sessions row lazily: only when the first prompt is
// submitted, not at spawn. A launch with --message submits it seconds after
// the TUI becomes interactive; a plain launch waits for the user, possibly
// for minutes. So id capture runs on two paths, both binding through
// recordDevinSession:
//
//   - PostStartSync (postStartSyncDevin): a CLI that started the session
//     polls up to its wait budget before saving and exiting, which catches
//     the row a --message launch has just made devin write.
//   - the status pass (UpdateDevinSession): any long-lived process polling
//     status (TUI, web, daemon) retries while no id is recorded, every
//     devinStatusScanFast for a fresh spawn and devinStatusScanSlow after.
//
// Which row is this instance's is decided by ownership, not by time: see
// devinOwnedSession.
var (
	devinDetectWindow   = 3 * time.Minute
	devinStatusScanFast = 2 * time.Second
	devinStatusScanSlow = 30 * time.Second
	devinPostStartPoll  = 250 * time.Millisecond
	// devinStatusScanCap bounds the status-pass scans per spawn at the
	// cadence above (about 18 minutes). A session still without a row then
	// is scanned only every devinStatusScanCapped, which still binds someone
	// who types the first prompt late at a cost of a few reads an hour.
	devinStatusScanCap    = 120
	devinStatusScanCapped = 10 * time.Minute
)

// postStartSyncDevin is PostStartSync for devin: it waits up to maxWait for
// this spawn's sessions row. A CLI calls it right after StartWithMessage has
// submitted the prompt, which is what makes devin write the row, and exits
// soon after.
func (i *Instance) postStartSyncDevin(maxWait time.Duration) {
	epoch, bound := i.devinScanStart()
	deadline := time.Now().Add(maxWait)
	for !i.devinSessionRecorded() {
		if _, ok := i.claimDevinSession(bound, epoch); ok {
			return
		}
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(devinPostStartPoll)
	}
}

// UpdateDevinSession is the status pass's id capture for a devin session
// that has not recorded one yet (see the three paths above). It is
// rate-limited by lastDevinScanAt and does SQLite I/O and a process-table
// read, so callers run it without i.mu.
func (i *Instance) UpdateDevinSession() {
	if i.Tool != "devin" {
		return
	}
	// The scan runs unlocked and is not joined by teardown; the epoch it
	// started under, read with its bound in one observation, is what keeps a
	// result that lands after a fresh restart from binding the previous
	// conversation.
	i.devinMu.Lock()
	epoch, started := i.devinEpoch, i.DevinStartedAt
	bound := devinBoundFrom(i.LastStartedAt, started)
	interval := devinStatusScanSlow
	if bound.IsZero() || time.Since(bound) < devinDetectWindow {
		interval = devinStatusScanFast
	}
	if i.devinScans >= devinStatusScanCap {
		interval = devinStatusScanCapped
	}
	if strings.TrimSpace(i.DevinSessionID) != "" || (!i.lastDevinScanAt.IsZero() && time.Since(i.lastDevinScanAt) < interval) {
		i.devinMu.Unlock()
		return
	}
	i.lastDevinScanAt = time.Now()
	i.devinScans++
	i.devinMu.Unlock()
	if sessionID, ok := i.claimDevinSession(bound, epoch); ok {
		sessionLog.Debug("devin_session_detected_by_status_pass", slog.String("session_id", sessionID))
	}
}

// discoverDevinSession is the scan every capture path runs. A live local
// instance binds only the session its own pane's devin process holds
// (devinOwnedSession), never a row picked by time. Only when ownership
// cannot be checked does it fall back to the newest row for the working
// directory created since bound, skipping ids that other instances in this
// profile have recorded (one state-db read per scan).
func (i *Instance) discoverDevinSession(bound time.Time) string {
	if sessionID, checked := i.devinOwnedSession(); checked {
		return sessionID
	}
	if bound.IsZero() {
		return "" // an unbounded scan could bind another conversation
	}
	taken, crowded, known := i.devinFallbackPeers()
	if !known || crowded {
		// Peer ownership unknown this attempt, or another unbound devin
		// instance shares the folder: by time alone a new row there could be
		// either one's, so wait (the next attempt retries).
		return ""
	}
	return findLatestDevinSession(i.EffectiveWorkingDir(), bound, taken)
}

// devinFallbackPeers reads, in one store query, the devin ids other
// instances of this profile hold and whether another unarchived unbound
// devin instance shares this one's folder, under any spelling of it
// (normalizeDevinWorkspace resolves symlinks on both sides). known is false
// when the read failed: binding without that knowledge could take another
// instance's conversation, so discovery skips that attempt. Only a missing
// state database (no profile store, so no peers to read) is known and empty.
//
// Trade-off: a stopped or errored devin instance that never recorded an id
// also counts, so it blocks the fallback in its folder until it is
// archived, restarted and bound, or removed. That is deliberate: by time
// alone a new row there could still be the conversation it started, and
// waiting is safer than binding someone else's. Live local instances do not
// use this path, they bind by lock-file owner.
func (i *Instance) devinFallbackPeers() (taken map[string]bool, crowded, known bool) {
	var unboundPaths []string
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		var err error
		taken, unboundPaths, err = db.DevinPeers(i.ID)
		return err
	})
	switch {
	case errors.Is(err, errNoStateDB):
		return nil, false, true
	case err != nil:
		sessionLog.Debug("devin_bound_ids_read_failed", slog.String("instance_id", i.ID), slog.String("error", err.Error()))
		return nil, false, false
	}
	self := normalizeDevinWorkspace(i.ProjectPath)
	for _, path := range unboundPaths {
		if normalizeDevinWorkspace(path) == self {
			return taken, true, true
		}
	}
	return taken, false, true
}

// devinPaneProcessTree lists the PIDs of the instance's pane processes and
// all their descendants, the live processes the pane owns. Tests replace it.
var devinPaneProcessTree = func(i *Instance) ([]int, error) {
	return i.collectTmuxPaneProcessTreePIDs(nil)
}

// devinProcess is one live process as ps reports it: comm is the
// executable's own name (ps ucomm, no path), args the full command line.
type devinProcess struct {
	comm, args string
}

// devinProcesses returns the live processes among pids, read with one ps
// call; a dead PID is absent. A stale lock keeps a dead PID, and the OS can
// reuse it for an unrelated process, so a lock proves ownership only while a
// devin process holds it. Tests replace it.
var devinProcesses = func(pids []int) map[int]devinProcess {
	if len(pids) == 0 {
		return map[int]devinProcess{}
	}
	list := make([]string, len(pids))
	for k, pid := range pids {
		list[k] = strconv.Itoa(pid)
	}
	// #nosec G204 -- "ps" is a fixed binary; the only args are integer PIDs.
	raw, _ := exec.Command("ps", "-o", "pid=,ucomm=,args=", "-p", strings.Join(list, ",")).Output()
	// ps exits non-zero when some PID is not alive; the live ones are still
	// printed, so the output is parsed either way.
	return parseDevinProcesses(string(raw))
}

// parseDevinProcesses parses "pid ucomm args" lines. ucomm is the bare
// executable name, so a space in it would only split a name that is not
// "devin" anyway.
func parseDevinProcesses(raw string) map[int]devinProcess {
	out := map[int]devinProcess{}
	for _, line := range strings.Split(raw, "\n") {
		pidField, rest, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidField)
		if err != nil {
			continue
		}
		comm, args, _ := strings.Cut(strings.TrimSpace(rest), " ")
		out[pid] = devinProcess{comm: comm, args: strings.TrimSpace(args)}
	}
	return out
}

// isDevinProcess reports whether a process runs the devin binary, by its
// executable name. The command line's first field is not used: devin
// installed under a path with a space, or started through a wrapper that
// rewrites argv, still runs an executable named devin.
func isDevinProcess(p devinProcess) bool {
	return p.comm == "devin"
}

// devinRole is what a devin process is, read from its command line.
type devinRole int

const (
	devinPlain     devinRole = iota // a devin process that is neither below
	devinInProcess                  // "devin acp --process-model=in-process"
	devinDaemon                     // "devin daemon run --for-client"
	devinAmbiguous                  // the command line reads more than one way
)

// devinMaxCandidates caps how many possible executable ends
// devinProcessRole tries; a command line with more is ambiguous.
const devinMaxCandidates = 8

// devinProcessRole classifies a devin process by the arguments right after
// its executable. ps joins argv with spaces, so the executable's end is a
// guess: every "devin" or ".../devin" that ends a word is a candidate, as in
// "/opt/devin tools/bin/devin daemon run" or a prompt that names a devin
// path. When the candidates disagree, or there are more than
// devinMaxCandidates, the role is devinAmbiguous, and the caller must not
// trust it either way. Each candidate reads only the next few fields, so the
// cost stays linear in the command line's length.
func devinProcessRole(p devinProcess) devinRole {
	if !isDevinProcess(p) {
		return devinPlain
	}
	role, n := devinPlain, 0
	for from := 0; ; {
		k := strings.Index(p.args[from:], "devin")
		if k < 0 {
			return role
		}
		i, end := from+k, from+k+len("devin")
		from = i + 1
		if (i > 0 && p.args[i-1] != '/') || (end < len(p.args) && p.args[end] != ' ') {
			continue
		}
		if n++; n > devinMaxCandidates {
			return devinAmbiguous
		}
		r := devinRoleOf(leadingFields(p.args[end:], 3))
		if n > 1 && r != role {
			return devinAmbiguous
		}
		role = r
	}
}

func devinRoleOf(args []string) devinRole {
	switch {
	case len(args) > 1 && args[0] == "acp" && slices.Contains(args[1:], "--process-model=in-process"):
		return devinInProcess
	case len(args) > 1 && args[0] == "daemon" && args[1] == "run":
		return devinDaemon
	}
	return devinPlain
}

// leadingFields returns up to n space-separated fields from the start of s,
// without splitting the rest.
func leadingFields(s string, n int) []string {
	out := make([]string, 0, n)
	for len(out) < n {
		s = strings.TrimLeft(s, " ")
		if s == "" {
			break
		}
		f, rest, _ := strings.Cut(s, " ")
		out, s = append(out, f), rest
	}
	return out
}

// isDevinInProcessAgent reports whether a devin process is an in-process
// agent ("devin acp --process-model=in-process"), the child a pane's own
// devin starts when it does not use the shared daemon.
func isDevinInProcessAgent(p devinProcess) bool { return devinProcessRole(p) == devinInProcess }

// isDevinDaemon reports whether a devin process is the shared agent daemon
// ("devin daemon run --for-client").
func isDevinDaemon(p devinProcess) bool { return devinProcessRole(p) == devinDaemon }

// devinSessionLocksDir is where Devin keeps one <session-id>.lock per held
// session, next to sessions.db. A lock file holds the PID of the devin
// process holding that session; a stale one keeps a dead PID.
//
// Verified on Devin CLI 3000.15.14 (Linux):
//   - process_model = in-process (the default when config.json sets none):
//     the lock holder is "devin acp --process-model=in-process", a child of
//     the pane's own "devin" process, so the pane's process tree contains it.
//   - process_model = daemon: the lock holder is one shared "devin daemon run
//     --for-client" process that holds every daemon-mode session. It is a
//     child of whichever devin started it first ("devin daemon status" also
//     starts one), so it can sit in some other pane's tree or in none.
//     devinOwnedSession treats such locks as unattributable and falls back.
//   - session_store = files (DEVIN_SESSION_STORE=files): no sessions.db row
//     is written. Sessions live in sessions/<id>/ (meta.json, log.jsonl) next
//     to sessions.db, recent sqlite sessions are imported there on first use,
//     and the lock file is still written. Capture reads sessions.db only, so
//     a files-store session is not bound: its held lock has no row, which
//     reads as "not yet". Not supported.
//   - created_at is an integer of Unix seconds in the live sqlite store (and
//     in the files store's meta.json).
func devinSessionLocksDir() string {
	if db := GetDevinSessionsDBPath(); db != "" {
		return filepath.Join(filepath.Dir(db), "session_locks")
	}
	return ""
}

// devinOwnedSession returns the session this instance's pane holds: the
// newest sessions row whose lock file's PID is a live devin process in the
// pane's process tree. checked is false when ownership cannot be checked, for a
// remote instance, a pane with no live process, a store with no lock
// directory (Devin changed its layout), or a pane holding no lock of its own
// while the shared daemon holds some (process_model = daemon); the caller
// then falls back to the time bound. A checked "" means not yet: the pane
// holds no session that has a row, typically because the first prompt has
// not been sent.
func (i *Instance) devinOwnedSession() (sessionID string, checked bool) {
	if i.IsSSH() {
		return "", false
	}
	dir := devinSessionLocksDir()
	entries, err := os.ReadDir(dir)
	if dir == "" || err != nil {
		return "", false
	}
	pids, err := devinPaneProcessTree(i)
	if err != nil || len(pids) == 0 {
		return "", false
	}
	inPane := make(map[int]bool, len(pids))
	for _, pid := range pids {
		inPane[pid] = true
	}
	lockPID := map[string]int{}
	var lockPIDs []int
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".lock")
		if !ok || id == "" || e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			lockPID[id] = pid
			lockPIDs = append(lockPIDs, pid)
		}
	}
	procs := devinProcesses(append(lockPIDs, pids...))
	// A command line that reads more than one way (see devinProcessRole)
	// is never attributed: its lock binds nobody directly, and it decides
	// the fallback only when no clear process settles ownership first.
	paneInProcess, paneAmbiguous := false, false
	for _, pid := range pids {
		switch devinProcessRole(procs[pid]) {
		case devinAmbiguous:
			paneAmbiguous = true
		case devinInProcess:
			paneInProcess = true
		}
	}
	held := map[string]bool{}
	daemonHeld, ambiguousHeld := false, false
	for id, pid := range lockPID {
		p, alive := procs[pid]
		switch {
		case !alive || !isDevinProcess(p):
			// stale lock: dead PID, or a PID reused by another program
		case devinProcessRole(p) == devinAmbiguous:
			ambiguousHeld = true // could be the shared daemon
		case isDevinDaemon(p):
			daemonHeld = true // shared by every daemon-mode pane
		case inPane[pid]:
			held[id] = true
		}
	}
	if len(held) == 0 {
		switch {
		case paneInProcess:
			// The pane's own devin runs in-process and will hold a lock
			// of its own: a daemon elsewhere, clear or not, leaves it at
			// "not yet" rather than the newest-row fallback.
			return "", true
		case paneAmbiguous || daemonHeld || ambiguousHeld:
			// A daemon-mode session's lock names the shared daemon, not
			// its pane, and an ambiguous process may be that daemon:
			// ownership cannot be checked, use the fallback.
			return "", false
		}
		return "", true
	}
	ids := make([]any, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	if rows := queryDevinSessions("id IN ("+placeholders+")", ids...); len(rows) > 0 {
		return rows[0].SessionID, true // newest first
	}
	return "", true
}

func (i *Instance) devinSessionRecorded() bool {
	return i.devinBindingID() != ""
}

// claimDevinSession discovers and binds in one step. sessionID is the row
// discovery picked ("" for none); ok reports whether it is now this
// instance's binding. Two instances that pick the same row are settled by
// the store's conditional claim: the loser publishes nothing and retries.
func (i *Instance) claimDevinSession(bound time.Time, epoch uint64) (sessionID string, ok bool) {
	i.devinMu.Lock()
	awaiting := i.devinAwaitingSpawn
	i.devinMu.Unlock()
	if awaiting {
		return "", false // between a fresh-restart clear and the new spawn
	}
	sessionID = i.discoverDevinSession(bound)
	if sessionID == "" {
		return "", false
	}
	return sessionID, i.recordDevinSession(sessionID, epoch)
}

// devinTmuxPublishing runs in publishDevinSessionIDToTmux after its binding
// snapshot and before the write. Tests pause it there.
var devinTmuxPublishing = func(*Instance) {}

// publishDevinSessionIDToTmux re-publishes the binding as DEVIN_SESSION_ID
// in the pane (SyncSessionIDsToTmux, which the TUI tick runs on newly
// configured sessions). It holds devinLifeMu, the guard clearDevinBinding
// takes, from the snapshot through the write, and skips the write if the
// epoch moved after the snapshot. Otherwise a sync that read the old id
// before a fresh restart could write it after the clear, onto the
// replacement session, where SyncSessionIDsFromTmux would adopt it back.
func (i *Instance) publishDevinSessionIDToTmux() {
	i.devinLifeMu.Lock()
	defer i.devinLifeMu.Unlock()
	i.devinMu.Lock()
	sid, epoch := strings.TrimSpace(i.DevinSessionID), i.devinEpoch
	i.devinMu.Unlock()
	if sid == "" {
		return
	}
	devinTmuxPublishing(i)
	// Cannot fire today: the epoch only changes under devinLifeMu, which is
	// held here. It stays as a cheap backstop in case a future path advances
	// the epoch without that guard.
	if i.devinCurrentEpoch() != epoch {
		return
	}
	if ts := i.tmuxSession; ts != nil {
		_ = ts.SetEnvironment("DEVIN_SESSION_ID", sid)
	}
}

// devinRecordPublishing runs inside recordDevinSession's guard, after the
// epoch check and before anything is published. Tests pause it there.
var devinRecordPublishing = func(*Instance) {}

// recordDevinSession binds sessionID as this instance's devin session
// unless one is already recorded, a new spawn or a fresh restart moved the
// epoch past the one the scan began in, or the store says another instance
// claimed it first. It holds devinLifeMu from
// the epoch check through the store claim, the in-memory binding and
// DEVIN_SESSION_ID, so a fresh restart (clearDevinBinding) cannot land
// between the check and the publish.
func (i *Instance) recordDevinSession(sessionID string, epoch uint64) bool {
	i.devinLifeMu.Lock()
	defer i.devinLifeMu.Unlock()
	i.devinMu.Lock()
	stale := strings.TrimSpace(i.DevinSessionID) != "" || i.devinEpoch != epoch
	i.devinMu.Unlock()
	if stale {
		return false
	}
	devinRecordPublishing(i)
	if !i.claimDevinSessionInStore(sessionID) {
		return false
	}
	i.devinMu.Lock()
	i.DevinSessionID = sessionID
	i.DevinDetectedAt = time.Now()
	i.devinMu.Unlock()
	if ts := i.tmuxSession; ts != nil {
		if err := ts.SetEnvironment("DEVIN_SESSION_ID", sessionID); err != nil {
			sessionLog.Warn("devin_set_env_failed", slog.String("error", err.Error()))
		}
	}
	return true
}

// claimDevinSessionInStore records the binding in the owning state db unless
// another instance there already holds the id. An instance whose row is not
// saved yet does not claim (no durable claim to publish behind) and the next
// scan retries; nor does a failed write. With no state db at all there is no
// store to coordinate through and it claims.
func (i *Instance) claimDevinSessionInStore(sessionID string) bool {
	claimed := false
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		var err error
		claimed, err = db.ClaimDevinSessionBinding(i.ID, sessionID, time.Now())
		return err
	})
	switch {
	case errors.Is(err, errNoStateDB):
		return true
	case err != nil:
		sessionLog.Warn("devin_session_claim_failed", slog.String("instance_id", i.ID), slog.String("error", err.Error()))
		return false
	case !claimed:
		sessionLog.Debug("devin_session_claimed_elsewhere", slog.String("instance_id", i.ID), slog.String("session_id", sessionID))
	}
	return claimed
}
