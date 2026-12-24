package session

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A fresh Claude start (`launch`, `session start`) reaches its empty prompt
// before its kickoff is typed. With no transcript yet, that edge took
// emitTurn's legacy branch and reached the parent as urgent: its Stop hook
// blocked on "<child>: idle" and a conductor woke for nothing (#2954). It is
// the twin of a restart's boot (#2792, restart_resume.go).
//
// The start leaves a token in runtime/fresh-start/<id>.json, written just
// before the spawn and removed if the spawn fails, for a command that starts
// a new conversation in the claude binary itself, whose turns this host can
// see: local, unwrapped, hooks on. Any other start removes a stale one. A
// resuming restart leaves none (its boot is the restart token's); RestartFresh
// starts a new conversation through Start and gets one. The daemon then
// turns the child's arrival at its empty prompt with no turn since the start
// (turn_seq unchanged, #3012) into one info line. The line has its own
// identity in the inbox, so a second sighting, on another path or after a
// daemon restart, folds into it. A pane that shows nothing recognisable yet,
// or a prompt reached before a hook event since the start shows that this
// process's hooks fire, is judged again next poll, until the boot timeout. A
// menu, a login or model error is delivered as before. An error or a turn
// spends the token silently, and nothing else does before
// restartTokenOrphanAge: a child launched with no kickoff and acknowledged
// later (waiting -> idle at the same prompt) is still at its boot. That long
// life is why the token needs Claude's hooks installed in its config dir:
// with them every turn bumps the instance's turn_seq, kept by the hook
// handler under the status lock whatever [health] says and in <id>.turnseq
// as well as the hook file, so a /clear, a compaction, an inherited claude -p
// or the TUI removing the hook file on attach-return cannot hide it. A token
// an older binary wrote, with no turn_seq, is judged by the rules before it
// (freshStartTurnSeenLegacy) until it is spent or ages out.

// freshStartDir holds the tokens under the runtime data dir.
const freshStartDir = "fresh-start"

type freshStartToken struct {
	At time.Time `json:"at"`
	// SessionID is the conversation the start runs (freshStartTurnSeen).
	SessionID string `json:"session_id,omitempty"`
	// TurnSeq is the hook file's turn_seq at the start (#3012): any other
	// count since is a turn (a higher one) or the hook file recreated (a
	// lower one), and either way something happened. Nil on a token written
	// before the judge read it: one at 0 left the field out.
	TurnSeq *uint64 `json:"turn_seq,omitempty"`
}

// freshStartObservable reports whether claudeCmd runs the claude binary itself
// (bare or a path), with no alias (#1822 F3, e.g. cdw) or inline env before
// it, which may pick a config dir the transcript lookup and hooks do not see.
// The restart token asks it too, before it records turn_seq.
func freshStartObservable(claudeCmd string) bool {
	fields := strings.Fields(claudeCmd)
	return len(fields) > 0 && !isShellEnvAssignment(fields[0]) && isClaudeCommand(claudeCmd)
}

// noteFreshStart writes i's token before the spawn when the command just built
// starts a new conversation (launchesFresh, consumed here) whose turns this
// host sees (claudeTurnSeqObservable). Otherwise it removes a stale one and
// records the spawn for judgeUntokenedBoot.
func noteFreshStart(i *Instance, now time.Time) {
	fresh := i.launchesFresh.Swap(false)
	clearFreshStartToken(i.ID)
	clearUntokenedStart(i.ID)
	if !fresh || !claudeTurnSeqObservable(i) {
		noteUntokenedStart(i, now)
		return
	}
	seq := readHookTurnSeq(i.ID)
	writeTokenFile(freshStartDir, i.ID, ".json", freshStartToken{At: now, SessionID: i.ClaudeSessionID, TurnSeq: &seq})
}

// claudeTurnSeqObservable reports whether every turn of i's Claude process
// bumps the instance's turn_seq (#3012): a Claude child not over SSH, in a
// sandbox or behind a wrapper, with Claude's hooks on and installed, without
// drift, in the config dir its spawn runs under. A config that does not load
// counts as not. The fresh-start and restart tokens record turn_seq only then.
func claudeTurnSeqObservable(i *Instance) bool {
	if !IsClaudeCompatible(i.Tool) || i.notLocal() || i.hasEffectiveWrapper() {
		return false
	}
	if cfg, err := LoadUserConfig(); err != nil || (cfg != nil && !cfg.Claude.GetHooksEnabled()) {
		return false
	}
	// The dir the spawn runs under: the ambient one when the builder left
	// CLAUDE_CONFIG_DIR to the command (#1822 F3), else what it exported.
	dir, _ := SpawnClaudeConfigDirForInstance(i)
	if i.configDirLeftToCommand {
		if dir = AmbientClaudeConfigDir(); dir == "" {
			home, _ := os.UserHomeDir()
			dir = filepath.Join(home, ".claude")
		}
	}
	return CheckClaudeHooksInstalled(dir)
}

func readFreshStartToken(id string) (freshStartToken, bool) {
	var tok freshStartToken
	path, err := runtimeTokenPath(freshStartDir, id, ".json")
	if err != nil {
		return tok, false
	}
	data, err := os.ReadFile(path)
	return tok, err == nil && json.Unmarshal(data, &tok) == nil && !tok.At.IsZero()
}

func clearFreshStartToken(id string) {
	if path, err := runtimeTokenPath(freshStartDir, id, ".json"); err == nil {
		_ = os.Remove(path)
	}
}

// spendFreshStartToken removes tok, and only tok: a start that wrote a newer
// token since it was read keeps its own.
func spendFreshStartToken(id string, tok freshStartToken) {
	if cur, ok := readFreshStartToken(id); ok && cur.At.Equal(tok.At) {
		clearFreshStartToken(id)
	}
}

// hookEventSince reports whether the hook file holds an event stamped at or
// after the start (whole seconds, the file's resolution, when it carries no
// ReceivedAt).
func hookEventSince(hs *HookStatus, tok freshStartToken) bool {
	if hs == nil || strings.TrimSpace(hs.Event) == "" {
		return false
	}
	if !hs.ReceivedAt.IsZero() {
		return !hs.ReceivedAt.Before(tok.At)
	}
	return !hs.UpdatedAt.Before(tok.At.Truncate(time.Second))
}

// freshStartTurnSeen reports a turn since the start: the hook file's
// turn_seq is not the token's (higher: a turn; lower: the hook file was
// recreated, so something happened), or the conversation moved. A token with
// no turn_seq is judged by freshStartTurnSeenLegacy.
func freshStartTurnSeen(inst *Instance, tok freshStartToken) bool {
	if tok.TurnSeq == nil {
		return freshStartTurnSeenLegacy(inst, tok)
	}
	return readHookTurnSeq(inst.ID) != *tok.TurnSeq || freshStartConversationMoved(inst, tok, restartHookStatus(inst.ID))
}

// freshStartConversationMoved reports a conversation other than the start's:
// the instance saved on another one, or a SessionStart since the start of
// another one in the hook file (a /clear, even with no turn before it). An id
// the row or the file does not have yet is no other conversation.
func freshStartConversationMoved(inst *Instance, tok freshStartToken, hs *HookStatus) bool {
	if tok.SessionID == "" {
		return false
	}
	if inst.ClaudeSessionID != "" && inst.ClaudeSessionID != tok.SessionID {
		return true
	}
	return hookEventSince(hs, tok) && strings.EqualFold(strings.TrimSpace(hs.Event), "SessionStart") && hs.SessionID != "" && hs.SessionID != tok.SessionID
}

// freshStartTurnSeenLegacy is freshStartTurnSeen for a token an older binary
// wrote, with no turn_seq: it rebuilds the answer from a user or assistant
// record in the transcript, or a hook event since the start other than the
// process's own SessionStart and SessionEnd, in the hook file or its history.
// The hook file keeps only the last event, so a turn then a /clear (or a
// claude -p that inherited the instance id) leaves just a SessionStart and a
// new, empty transcript: a moved conversation counts too, as does a second
// SessionStart in the history. With no history since the start (off, or the
// hooks never fired) turns may go unseen: past the boot timeout it counts as
// one, so the token is spent as before. It goes with the last such token.
func freshStartTurnSeenLegacy(inst *Instance, tok freshStartToken) bool {
	hs := restartHookStatus(inst.ID)
	if freshStartConversationMoved(inst, tok, hs) {
		return true
	}
	if path := inst.GetJSONLPath(); path != "" {
		if _, err := os.Stat(path); err == nil && !noTurnSince(path, 0) {
			return true
		}
	}
	if hookEventSince(hs, tok) && !hookSessionEnd(hs) && !strings.EqualFold(strings.TrimSpace(hs.Event), "SessionStart") {
		return true
	}
	turn, seen := hookHistoryTurnSince(inst.ID, tok.At)
	return turn || (!seen && time.Since(tok.At) > restartBootTimeout())
}

// freshStartHooksSeen reports whether a turn of this process would show right
// now: its hooks have fired since the start (an event in the hook file other
// than a SessionEnd, which may be an older process's; or a SessionStart in the
// hook event history, which that late SessionEnd can land over in the file).
// For a token with no turn_seq the transcript path resolving counts too, as
// the legacy judge reads the transcript.
func freshStartHooksSeen(inst *Instance, tok freshStartToken) bool {
	if tok.TurnSeq == nil && inst.GetJSONLPath() != "" {
		return true
	}
	hs := restartHookStatus(inst.ID)
	return (hookEventSince(hs, tok) && !hookSessionEnd(hs)) || restartSessionStartSince(inst.ID, tok.At)
}

// freshStartVerdict is what a flip is against the child's fresh-start token.
type freshStartVerdict int

const (
	freshStartNews   freshStartVerdict = iota // deliver as before
	freshStartBoot                            // at its empty prompt with no turn: the info line
	freshStartNotYet                          // not provably the boot yet: judged again next poll
)

// judgeFreshStart decides a flip of inst to `to` at ts against its token.
// substate is what the pass cached for the pane; with nothing cached (the TUI
// owns the statuses, or the pane read recognised nothing) the pane is read.
// A blocking event of this process (latestBlockingHook: captured, the hook
// file or the history) that no later event answered is news: captured is the
// hook the daemon read for this pass, and an async SessionStart can land over
// it in the file before the history line is the only record of it.
// SessionStart reads as waiting before Claude draws its input box, so a pane
// that still shows nothing is not yet the boot. Nor is the empty prompt until
// a turn would be seen right now (freshStartHooksSeen): otherwise a kickoff
// run whose hooks never fire would come back to the prompt with turn_seq
// unchanged, looking like the boot. The boot timeout
// bounds both waits: past it the empty prompt or an unrecognised pane spends
// the token and is news, so a later prompt adds no line after it.
func judgeFreshStart(inst *Instance, to string, ts time.Time, substate string, captured *HookStatus) (freshStartToken, freshStartVerdict) {
	tok, ok := readFreshStartToken(inst.ID)
	if !ok || ts.Before(tok.At.Truncate(time.Second)) {
		return tok, freshStartNews
	}
	if _, blocked := latestBlockingHook(inst.ID, captured, tok.At); blocked {
		return tok, freshStartNews
	}
	st := normalizeStatusString(to)
	if st == string(StatusError) || freshStartTurnSeen(inst, tok) {
		spendFreshStartToken(inst.ID, tok)
		return tok, freshStartNews
	}
	if st != string(StatusWaiting) && st != string(StatusIdle) {
		return tok, freshStartNews
	}
	if substate == string(tmux.SubstateNone) {
		substate = restartPaneSubstate(inst)
	}
	expired := time.Since(tok.At) > restartBootTimeout()
	switch tmux.Substate(substate) {
	case tmux.SubstateIdleAtEmptyPrompt:
		if freshStartHooksSeen(inst, tok) {
			return tok, freshStartBoot
		}
		if expired {
			spendFreshStartToken(inst.ID, tok)
			return tok, freshStartNews
		}
		return tok, freshStartNotYet
	case tmux.SubstateNone:
		if expired {
			spendFreshStartToken(inst.ID, tok)
			return tok, freshStartNews
		}
		return tok, freshStartNotYet
	}
	return tok, freshStartNews
}

// untokenedStartDir holds, under the runtime data dir, what judgeUntokenedBoot
// knows of a Claude spawn that got no fresh-start token: <id>.json is written
// just before the spawn, and <id>.boot once the daemon has seen its boot. Both
// hold the spawn time, so a confirmation counts for its own spawn only.
const untokenedStartDir = "untokened-start"

const (
	untokenedSpawnSuffix = ".json"
	untokenedBootSuffix  = ".boot"
)

type untokenedStart struct {
	At time.Time `json:"at"`
}

// noteUntokenedStart records a Claude spawn at now. A Start calls it through
// noteFreshStart, a restart directly.
func noteUntokenedStart(i *Instance, now time.Time) {
	if IsClaudeCompatible(i.Tool) {
		writeTokenFile(untokenedStartDir, i.ID, untokenedSpawnSuffix, untokenedStart{At: now})
	}
}

// noteUntokenedRespawn replaces the record of i's previous spawn with one
// for the spawn that follows at once. A restart calls it right before each
// spawn of a Claude child, after the preparation that runs before it.
func noteUntokenedRespawn(i *Instance) {
	clearUntokenedStart(i.ID)
	noteUntokenedStart(i, time.Now())
}

func readUntokenedStart(id, suffix string) (time.Time, bool) {
	path, err := runtimeTokenPath(untokenedStartDir, id, suffix)
	if err != nil {
		return time.Time{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, false
	}
	var start untokenedStart
	if err := json.Unmarshal(data, &start); err != nil || start.At.IsZero() {
		return time.Time{}, false
	}
	return start.At, true
}

// untokenedSpawnKeyPart is the part of a poll key for inst's untokened spawn
// record (a Claude child), "" when it has none: "|spawn@<UnixNano>". It goes
// right after the empty transcript signal and before any attention part, so a
// key without it, once the record is swept, is a prefix of the key with it
// and reads as no news.
func untokenedSpawnKeyPart(inst *Instance) string {
	if !IsClaudeCompatible(inst.Tool) {
		return ""
	}
	at, ok := readUntokenedStart(inst.ID, untokenedSpawnSuffix)
	if !ok {
		return ""
	}
	return "|spawn@" + strconv.FormatInt(at.UnixNano(), 10)
}

func clearUntokenedStart(id string) {
	for _, suffix := range []string{untokenedSpawnSuffix, untokenedBootSuffix} {
		if path, err := runtimeTokenPath(untokenedStartDir, id, suffix); err == nil {
			_ = os.Remove(path)
		}
	}
}

// hookHistoryEnabled reports whether the hook handler writes the hook event
// history (<id>.events.jsonl): it shares the health sampler's kill switch.
func hookHistoryEnabled() bool {
	cfg, err := LoadUserConfig()
	return err == nil && cfg != nil && cfg.Health.IsEnabled()
}

// blockingHookSince reports whether hs is a PermissionRequest or a blocking
// Notification (hookEventBlocksTurn) of the process started at tok.At.
func blockingHookSince(hs *HookStatus, tok freshStartToken) bool {
	return hs != nil && hookEventBlocksTurn(hs.Event) && hookEventSince(hs, tok)
}

// judgeUntokenedBoot is judgeFreshStart for a Claude child that got no
// fresh-start token: a custom or wrapped launch command, whose builder branch
// cannot tell whether it starts a new conversation. Its boot edges took the
// legacy branch and woke the parent with an untiered, urgent status line.
//
// The edge is the boot when the child has no readable transcript, shows its
// empty prompt, and the last hook of this spawn is its SessionStart, with a
// turn count recorded as zero (hookTurnSeqZero, #3012) and the SessionStart
// in the hook event history. That SessionStart also shows that the hooks fire
// in whatever config dir a wrapper picked. Any other hook since the spawn is
// news: a PermissionRequest or a blocking Notification moves no count, and
// the first runs before its dialog is drawn. captured is the hook the daemon
// read for this pass: SessionStart is async and can land over a blocking
// event after the daemon read it, so a blocking event there is news too. The
// history is the only record of what the hook file lost, so with it off
// ([health] enabled = false) nothing proves the boot and the edge is news. A
// count that is missing or unreadable is news too.
//
// With no SessionStart yet, or a pane that shows nothing recognisable, the
// edge is not judged yet, until the boot timeout, counted from the spawn (a
// queued launch is older than that when it starts). Past it the edge is news,
// as a login screen must be. A confirmed boot is remembered for its spawn: the
// same prompt acknowledged later (waiting -> idle) is still the boot. A menu
// or an error is news at once.
func judgeUntokenedBoot(inst *Instance, readableTranscript bool, to string, ts time.Time, substate string, captured *HookStatus) freshStartVerdict {
	st := normalizeStatusString(to)
	if readableTranscript || !IsClaudeCompatible(inst.Tool) || (st != string(StatusIdle) && st != string(StatusWaiting)) {
		return freshStartNews
	}
	spawnedAt, ok := readUntokenedStart(inst.ID, untokenedSpawnSuffix)
	if !ok || ts.Before(spawnedAt.Truncate(time.Second)) {
		return freshStartNews
	}
	// The hook file before the count: the handler writes them the other way
	// round, so a SessionStart seen here has its count on disk.
	spawn := freshStartToken{At: spawnedAt}
	if blockingHookSince(captured, spawn) {
		return freshStartNews
	}
	hs := restartHookStatus(inst.ID)
	fired := hookEventSince(hs, spawn)
	ended := fired && hookSessionEnd(hs)
	started := fired && !ended && strings.EqualFold(strings.TrimSpace(hs.Event), "SessionStart")
	if (fired && !ended && !started) || !hookHistoryEnabled() {
		return freshStartNews
	}
	// SessionStart is async and can land over a PermissionRequest.
	other, seen := hookHistoryTurnSince(inst.ID, spawnedAt)
	if other {
		return freshStartNews
	}
	// The handler appends the history line after it writes the hook file:
	// until the line is there, the SessionStart is not proven.
	started = started && seen
	zero, readable := hookTurnSeqZero(inst.ID)
	// claudeTurnSeqObservable checks the dir the deck resolves. A command
	// that sets CLAUDE_CONFIG_DIR itself runs under a dir the deck cannot
	// see, so a zero there proves nothing.
	if !readable || (started && !zero) || strings.Contains(inst.Command, "CLAUDE_CONFIG_DIR") || !claudeTurnSeqObservable(inst) {
		return freshStartNews
	}
	bootOf, confirmed := readUntokenedStart(inst.ID, untokenedBootSuffix)
	confirmed = confirmed && bootOf.Equal(spawnedAt) && zero && !ended
	expired := ts.Sub(spawnedAt) > restartBootTimeout()
	if expired && !confirmed {
		return freshStartNews
	}
	if substate == string(tmux.SubstateNone) {
		substate = restartPaneSubstate(inst)
	}
	switch tmux.Substate(substate) {
	case tmux.SubstateIdleAtEmptyPrompt:
		if confirmed {
			return freshStartBoot
		}
		if started {
			// The confirmation is what keeps the boot quiet (quietBootSince):
			// without it the dropped edge's poll key would hide a later menu.
			// Judge again next poll; past the boot timeout the edge is news.
			if !writeTokenFile(untokenedStartDir, inst.ID, untokenedBootSuffix, untokenedStart{At: spawnedAt}) {
				return freshStartNotYet
			}
			return freshStartBoot
		}
		return freshStartNotYet
	case tmux.SubstateNone:
		if expired {
			return freshStartNews
		}
		return freshStartNotYet
	}
	return freshStartNews
}

// bootPaneRecheck bounds how often bootAttention captures the pane of a
// quiet boot when the pass cached no substate for it (the TUI owns the
// statuses): at most once per child per interval.
const bootPaneRecheck = 10 * time.Second

// bootAttentionPrefix starts the identity bootAttention gives one occurrence
// of attention in a quiet boot. It is the poll key's attention part and the
// LastOutputHash of the wake, so the notifier and the inbox tell two
// occurrences apart and the notify record keeps the one the parent was told.
const bootAttentionPrefix = "boot-attention:"

// sameHookEventSlack is how far apart two times of one hook event can read:
// the hook file keeps whole seconds and the history line reads the clock up
// to restartHistoryClockLag later.
const sameHookEventSlack = time.Second + restartHistoryClockLag

// bootPaneSample is what bootAttention remembers of a child in a quiet boot.
type bootPaneSample struct {
	since time.Time // the boot these fields belong to
	at    time.Time // when sub was captured (the throttled capture only)
	sub   string
	// clearAt is the last time the pane showed nothing that asks for an answer.
	clearAt time.Time
	// pane is the pane attention seen last ("pane:<substate>"), paneAt the
	// first time it was seen in its current run.
	pane   string
	paneAt time.Time
	// hookAt is the time of the blocking hook event in hand, its identity's
	// time; hook is that event as last read (latestBlockingHook).
	hookAt time.Time
	hook   blockingHookEvent
	// last is the identity bootAttention gave last; a busy instance keeps it.
	last string
}

// quietBootSince returns the start of the boot the daemon kept quiet for
// inst, while no turn has run since: an untokened spawn whose boot it
// confirmed (the .boot of the current spawn record, the count still zero), or
// a fresh-start token (#2954) with no turn seen.
func quietBootSince(inst *Instance) (time.Time, bool) {
	if spawnedAt, ok := readUntokenedStart(inst.ID, untokenedSpawnSuffix); ok {
		bootOf, confirmed := readUntokenedStart(inst.ID, untokenedBootSuffix)
		if zero, readable := hookTurnSeqZero(inst.ID); confirmed && bootOf.Equal(spawnedAt) && zero && readable {
			return spawnedAt, true
		}
		return time.Time{}, false
	}
	if tok, ok := readFreshStartToken(inst.ID); ok && !freshStartTurnSeen(inst, tok) {
		return tok.At, true
	}
	return time.Time{}, false
}

// bootAttention gives the identity of what asks for an answer from a Claude
// child at waiting or idle in a quiet boot (quietBootSince), "" for none. The
// boot's status and empty signal do not change when a menu opens, so the poll
// key carries this identity, and the wake carries it as its LastOutputHash.
//
// A blocking hook event of this process (captured, in the hook file or in
// its history) is the attention until it is answered: the pane is seen clear
// blockingHookGrace after it (the hook fires before its dialog is drawn), or
// a later hook event that is not a SessionStart comes in. A pane that shows
// nothing recognisable answers nothing. A menu or an error
// on the pane is the attention otherwise; each run of it is one occurrence,
// so a later menu is news even after the parent heard of an earlier one.
func (d *TransitionDaemon) bootAttention(inst *Instance, to string, captured *HookStatus, now time.Time) string {
	st := normalizeStatusString(to)
	if (st != string(StatusWaiting) && st != string(StatusIdle)) || !IsClaudeCompatible(inst.Tool) {
		return ""
	}
	since, ok := quietBootSince(inst)
	if !ok {
		delete(d.bootPanes, inst.ID)
		return ""
	}
	s := d.bootPanes[inst.ID]
	if !s.since.Equal(since) {
		s = bootPaneSample{since: since}
	}
	// A status refresh that ran past statusProbeBudget can still hold inst.mu
	// (refreshInstanceStatusBounded), and a writer waiting for it fails
	// TryRLock too. The pane reads below take that lock: waiting for it
	// stalls the whole poll. A busy instance keeps the identity it had, so its
	// poll key holds, and the next poll reads it again.
	if !inst.mu.TryRLock() {
		return s.last
	}
	inst.mu.RUnlock()
	sub, seenAt := string(turnCachedSubstate(inst)), now
	if sub == string(tmux.SubstateNone) {
		// A capture older than the last clear the cache showed is stale: a
		// menu after that clear is a new occurrence, so capture again.
		if s.at.IsZero() || now.Sub(s.at) >= bootPaneRecheck || now.Before(s.at) || s.at.Before(s.clearAt) {
			s.at, s.sub = now, restartPaneSubstate(inst)
		}
		sub, seenAt = s.sub, s.at
	}
	// A pane that reads as nothing recognisable (SubstateNone: unreadable, or
	// a frame no detector knows) is no evidence either way: it keeps what was
	// seen before. Any other substate shows that the pane asks nothing.
	switch {
	case sub == string(tmux.SubstateInteractiveMenu) || paneErrorText(sub) != "":
		if pane := "pane:" + sub; pane != s.pane {
			s.pane, s.paneAt = pane, seenAt
		}
	case sub != string(tmux.SubstateNone):
		if seenAt.After(s.clearAt) {
			s.clearAt = seenAt
		}
		s.pane, s.paneAt = "", time.Time{}
	}
	pane := s.pane
	switch ev, ok := latestBlockingHook(inst.ID, captured, since); {
	case !ok:
		s.hookAt, s.hook = time.Time{}, blockingHookEvent{}
	case !s.hookAt.IsZero() && s.hook.same(ev):
		s.hook = s.hook.merge(ev)
	default:
		s.hookAt, s.hook = ev.at(), ev
	}
	s.last = ""
	switch {
	case !s.hookAt.IsZero() && s.clearAt.Sub(s.hookAt) < blockingHookGrace:
		s.last = bootAttentionID(since, "hook:"+s.hook.event, s.hookAt)
	case pane != "":
		s.last = bootAttentionID(since, pane, s.paneAt)
	}
	if d.bootPanes == nil {
		d.bootPanes = map[string]bootPaneSample{}
	}
	d.bootPanes[inst.ID] = s
	return s.last
}

func bootAttentionID(since time.Time, kind string, at time.Time) string {
	return fmt.Sprintf("%s%d:%s@%d", bootAttentionPrefix, since.UnixNano(), kind, at.UnixNano())
}

// splitBootAttentionID returns the boot and kind part of id and its time.
func splitBootAttentionID(id string) (bootKind string, at time.Time, ok bool) {
	i := strings.LastIndexByte(id, '@')
	if !strings.HasPrefix(id, bootAttentionPrefix) || i < 0 {
		return "", time.Time{}, false
	}
	n, err := strconv.ParseInt(id[i+1:], 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	return id[:i], time.Unix(0, n), true
}

// adoptToldAttention reports whether told, the identity of the last wake
// the notifier recorded for inst, is the occurrence current names, and makes
// bootAttention give told for it from now on. A daemon that was down cannot
// see a pane close and open again: a pane attention of the same boot and kind
// is the told one. A blocking hook is the told one when it is the same event
// (toldHookEvent).
func (d *TransitionDaemon) adoptToldAttention(id, current, told string) bool {
	curKind, _, ok := splitBootAttentionID(current)
	toldKind, toldAt, ok2 := splitBootAttentionID(told)
	if !ok || !ok2 || curKind != toldKind {
		return false
	}
	s := d.bootPanes[id]
	switch {
	case strings.Contains(curKind, ":hook:"):
		if !toldHookEvent(id, s.hook.event, toldAt).same(s.hook) {
			return false
		}
		s.hookAt = toldAt
	default:
		s.paneAt = toldAt
	}
	s.last = told
	d.bootPanes[id] = s
	return true
}

// keepUnreadAttention seeds told, the last wake's identity, when the first
// pass after a daemon restart could not read the child: its instance was busy
// or its pane unrecognisable. That is no evidence that the attention is gone.
func (d *TransitionDaemon) keepUnreadAttention(inst *Instance, told string) bool {
	kind, at, ok := splitBootAttentionID(told)
	since, quiet := quietBootSince(inst)
	if !ok || !quiet {
		return false
	}
	kind, ok = strings.CutPrefix(kind, fmt.Sprintf("%s%d:", bootAttentionPrefix, since.UnixNano()))
	s, read := d.bootPanes[inst.ID]
	if !ok || !s.clearAt.IsZero() || (read && !strings.HasPrefix(kind, "pane:")) {
		return false
	}
	s.since, s.last = since, told
	if strings.HasPrefix(kind, "pane:") {
		s.pane, s.paneAt = kind, at
	} else if event, ok := strings.CutPrefix(kind, "hook:"); ok {
		s.hookAt, s.hook = at, toldHookEvent(inst.ID, event, at)
	}
	if d.bootPanes == nil {
		d.bootPanes = map[string]bootPaneSample{}
	}
	d.bootPanes[inst.ID] = s
	return true
}

// toldHookEvent is the blocking hook event a wake named by at: the first
// history line that fits (a later one is another event), else the hook file's.
func toldHookEvent(id, event string, at time.Time) blockingHookEvent {
	for _, ev := range restartHookHistory(id) {
		if strings.EqualFold(strings.TrimSpace(ev.Event), event) && fileThenHistory(at, ev.At) {
			return blockingHookEvent{event: event, histAt: ev.At}
		}
	}
	return blockingHookEvent{event: event, fileAt: at}
}

// restoreAttentionClear returns told, the last wake's identity, or "" when the
// old daemon saw it answered (markAttentionClear). The new one then starts from
// that clear pane: told hides no later menu and is not told again.
func (d *TransitionDaemon) restoreAttentionClear(inst *Instance, told string) string {
	kind, at, ok := splitBootAttentionID(told)
	if !ok || !strings.HasSuffix(kind, ":clear") {
		return told
	}
	if d.bootPanes == nil {
		d.bootPanes = map[string]bootPaneSample{}
	}
	since, _ := quietBootSince(inst) // a clear pane of an earlier boot answers nothing in this one
	d.bootPanes[inst.ID] = bootPaneSample{since: since, clearAt: at}
	return ""
}

// blockingHookEvent is one PermissionRequest or blocking Notification, as
// latestBlockingHook read it: its time in captured or the hook file (fileAt),
// in its history line (histAt), or both when they agree.
type blockingHookEvent struct {
	event  string
	fileAt time.Time
	histAt time.Time
}

func (e blockingHookEvent) at() time.Time {
	if !e.histAt.IsZero() {
		return e.histAt
	}
	return e.fileAt
}

// same reports whether e and o are one event. Two reads from one source are
// one event only at the same time: the hook file keeps its event's
// ReceivedAt, and each history line is its own event. Across the sources the
// history line is up to sameHookEventSlack later (fileThenHistory).
func (e blockingHookEvent) same(o blockingHookEvent) bool {
	if !strings.EqualFold(e.event, o.event) {
		return false
	}
	switch {
	case !e.histAt.IsZero() && !o.histAt.IsZero():
		return e.histAt.Equal(o.histAt)
	case !e.fileAt.IsZero() && !o.fileAt.IsZero():
		return e.fileAt.Equal(o.fileAt)
	}
	fileAt, histAt := e.fileAt, o.histAt
	if fileAt.IsZero() {
		fileAt, histAt = o.fileAt, e.histAt
	}
	return fileThenHistory(fileAt, histAt)
}

// merge is e with the times o adds to it, o being the same event.
func (e blockingHookEvent) merge(o blockingHookEvent) blockingHookEvent {
	if !o.fileAt.IsZero() {
		e.fileAt = o.fileAt
	}
	if !o.histAt.IsZero() {
		e.histAt = o.histAt
	}
	return e
}

// fileThenHistory reports whether a history line at histAt can be the event
// the hook file holds at fileAt: the handler writes the file, then appends
// the line with a later clock read (cmd/agent-deck appendHookEvent), and the
// file's UpdatedAt is truncated to the second.
func fileThenHistory(fileAt, histAt time.Time) bool {
	d := histAt.Sub(fileAt)
	return d >= 0 && d <= sameHookEventSlack
}

// latestBlockingHook returns the last PermissionRequest or blocking
// Notification of the process started at since, from captured, the hook file
// or the history, unless a later hook event that is not a SessionStart
// (async, it can land at any time) answered it. The hook file's event and the
// last history line are one event when they have the same name and the line
// is the file's (fileThenHistory); otherwise the later one is returned.
func latestBlockingHook(id string, captured *HookStatus, since time.Time) (blockingHookEvent, bool) {
	tok := freshStartToken{At: since}
	var file, hist blockingHookEvent
	var other time.Time
	for _, hs := range []*HookStatus{captured, restartHookStatus(id)} {
		if !hookEventSince(hs, tok) {
			continue
		}
		at := hs.ReceivedAt
		if at.IsZero() {
			at = hs.UpdatedAt
		}
		switch e := strings.TrimSpace(hs.Event); {
		case hookEventBlocksTurn(e):
			if at.After(file.fileAt) {
				file = blockingHookEvent{event: e, fileAt: at}
			}
		case !strings.EqualFold(e, "SessionStart") && at.After(other):
			other = at
		}
	}
	for _, ev := range restartHookHistory(id) {
		if ev.At.Before(since) {
			continue
		}
		switch e := strings.TrimSpace(ev.Event); {
		case hookEventBlocksTurn(e):
			if ev.At.After(hist.histAt) {
				hist = blockingHookEvent{event: e, histAt: ev.At}
			}
		case !strings.EqualFold(e, "SessionStart") && ev.At.After(other):
			other = ev.At
		}
	}
	latest := file
	switch {
	case file.fileAt.IsZero():
		latest = hist
	case hist.histAt.IsZero():
	case strings.EqualFold(file.event, hist.event) && fileThenHistory(file.fileAt, hist.histAt):
		latest = file.merge(hist)
	case hist.histAt.After(file.fileAt):
		latest = hist
	}
	if latest.event == "" || other.Sub(latest.at()) > sameHookEventSlack {
		return blockingHookEvent{}, false
	}
	return latest, true
}

// emitFreshStartBoot is emitTurn's result for a fresh child at its prompt: one
// info line for a parented child. Like the restart's line it goes past the
// notifier's dedup state, under its own identity in the inbox: the same line
// committed again, pending or consumed, is not written twice.
func (d *TransitionDaemon) emitFreshStartBoot(inst *Instance, event TransitionNotificationEvent, tok freshStartToken, selfConductor bool) TransitionNotificationEvent {
	event.DeliveryResult = transitionDeliveryDropped
	if selfConductor || inst.ReportTargetID() == "" {
		return event
	}
	event.Tier = TurnTierInfo
	event.Trigger = TurnTriggerSystem
	event.Text = "Started; at its prompt, no turn yet."
	event.LastOutputHash = "fresh-start:" + tok.At.UTC().Format(time.RFC3339Nano)
	return d.commitRestartRecord(inst, event)
}

// sweepFreshStartTokens spends tokens silently: on a turn, and past
// restartTokenOrphanAge, whether or not a profile still has the session.
func (d *TransitionDaemon) sweepFreshStartTokens(byID map[string]*Instance, now time.Time) {
	dir, err := runtimeDataPath(freshStartDir)
	if err != nil {
		return
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		tok, ok := readFreshStartToken(id)
		inst := byID[id]
		switch {
		case !ok:
			clearFreshStartToken(id) // unreadable: nothing to judge by
		case now.Sub(tok.At) > restartTokenOrphanAge, inst != nil && freshStartTurnSeen(inst, tok):
			spendFreshStartToken(id, tok)
		}
	}
	sweepUntokenedStarts(byID, now)
}

// sweepUntokenedStarts removes the spawn records and confirmations of sessions
// no profile has had for restartTokenOrphanAge. Those of the sessions in byID
// are kept fresh instead: a boot can be acknowledged days later. byID holds
// one profile, so a record outside it is removed only when no profile's
// registry holds its session (hookRegistryIDs). A registry that cannot be
// read keeps every record until the next try, a day later.
func sweepUntokenedStarts(byID map[string]*Instance, now time.Time) {
	dir, err := runtimeDataPath(untokenedStartDir)
	if err != nil {
		return
	}
	entries, _ := os.ReadDir(dir)
	var (
		registered  map[string]bool
		registryErr error
		loaded      bool
	)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		id := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		path, age := filepath.Join(dir, e.Name()), now.Sub(info.ModTime())
		if byID[id] != nil {
			if age > restartTokenOrphanAge/2 {
				_ = os.Chtimes(path, now, now)
			}
			continue
		}
		if age <= restartTokenOrphanAge {
			continue
		}
		if !loaded {
			registered, registryErr = hookRegistryIDs()
			loaded = true
			if registryErr != nil {
				sessionLog.Warn("untokened_start_sweep_registry_unreadable", slog.String("error", registryErr.Error()))
			}
		}
		if registryErr != nil || registered[id] {
			_ = os.Chtimes(path, now, now)
			continue
		}
		_ = os.Remove(path)
	}
}
