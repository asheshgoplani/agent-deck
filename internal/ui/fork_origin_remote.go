package ui

import (
	"context"
	"log/slog"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// Issue #3639 on fleet rows: a remote fork carries the remote's forked_from
// (session.RemoteSessionInfo.ForkedFrom, an ID on that remote). Its row gets
// the same dim ⑂ a local fork gets, and its preview names the origin, looked
// up among the same remote's rows. Remote text is cleaned again here
// (termtext.CleanField) so nothing a remote sent can drive the terminal even
// if a row skipped the sanitizer. The id is matched exactly as sent.

// remoteIsFork reports whether a remote row is a fork.
func remoteIsFork(rs *session.RemoteSessionInfo) bool {
	return rs != nil && rs.ForkedFrom != ""
}

// remoteForkRowBadge is the dim ⑂ cue on a remote fork's classic row, ""
// on any other row. The selection-linked highlight of local rows is not
// offered: it needs the origin's row, which may live on another poll.
func remoteForkRowBadge(rs *session.RemoteSessionInfo, selected bool) string {
	if !remoteIsFork(rs) {
		return ""
	}
	c := currentForkBadges()
	if selected {
		return c.sel.text
	}
	return c.dim.text
}

// remoteForkShortIDLen is how much of an origin id names an origin the UI
// does not hold.
const remoteForkShortIDLen = 8

// remoteForkOriginLine is the preview line for a remote fork, "" otherwise:
// "⑂ fork of <origin title>", the origin looked up by id among the rows the
// UI holds for remoteName. A miss is "(deleted)" only when those rows are a
// complete listing (remoteListComplete) and an exact lookup across both
// scopes found the origin gone (remoteOriginGone); the default
// poll lists active rows only, an active-only focus pass drops rows it no
// longer sees, and a two-scope poll can miss a session that changed scope
// between its requests, so any other miss names the origin by its short id.
func (h *Home) remoteForkOriginLine(remoteName string, rs *session.RemoteSessionInfo) string {
	if !remoteIsFork(rs) {
		return ""
	}
	originID := string(rs.ForkedFrom)
	title, found := "", false
	h.remoteSessionsMu.RLock()
	rows := h.remoteSessions[remoteName]
	if i := remoteOriginRow(rows, originID, h.remoteOriginNext[remoteName]); i >= 0 {
		found = true
		title = strings.TrimSpace(termtext.CleanField(rows[i].Title))
		if title == "" {
			title = termtext.CleanField(rows[i].ID)
		}
	}
	// Both: the held rows are a complete listing that lacks the origin,
	// and an exact lookup found it gone.
	gone := h.remoteListComplete[remoteName] && h.remoteOriginGone[remoteName][originID]
	h.remoteSessionsMu.RUnlock()
	switch {
	case found:
	case gone:
		title = forkOriginDeletedLabel
	default:
		title = truncateDisplay(termtext.CleanField(originID), remoteForkShortIDLen, "…")
	}
	return forkGlyph + " fork of " + title
}

// remoteOriginRow is the index in rows of the session a fork of originID
// comes from, -1 when rows lack it: the row with that id, or, when the
// origin was switched to another harness on the remote, the row that
// replaced it. The remote's listings hide the archived source of a switch,
// so each hop is taken through a held replacement's Supersedes, as the
// local path follows SupersededBy (forkOrigin), or, for a source the
// listings hide, through the edge an origin lookup learned (next). The walk
// stops at a cycle and after forkOriginHops hops.
func remoteOriginRow(rows []session.RemoteSessionInfo, originID string, next map[string]string) int {
	id := originID
	seen := make(map[string]bool, 4)
	for hop := 0; hop <= forkOriginHops && id != "" && !seen[id]; hop++ {
		seen[id] = true
		succ := ""
		for i := range rows {
			if rows[i].ID == id {
				return i
			}
			if succ == "" && string(rows[i].Supersedes) == id && rows[i].ID != id {
				succ = rows[i].ID
			}
		}
		if succ == "" {
			succ = next[id]
		}
		id = succ
	}
	return -1
}

// remoteOriginLookupMaxIDs caps how many ids one origin lookup asks about
// across its rounds.
const remoteOriginLookupMaxIDs = 256

// remoteOriginNextMaxEdges caps the learned switch edges kept per remote.
// One lookup learns at most a few times remoteOriginLookupMaxIDs edges, so
// an honest remote stays far below it.
const remoteOriginNextMaxEdges = 1024

// remoteLookupRunner is a runner that can ask for rows the listings hide
// (session.SSHRunner.LookupSessions).
type remoteLookupRunner interface {
	LookupSessions(ctx context.Context, ids []string) ([]session.RemoteSessionInfo, error)
}

// remoteOriginLookupMsg is the answer of one exact origin lookup: of the
// ids asked for, present names those the remote still has, in either scope,
// or that a session replaced in a cross-harness switch; next holds the
// switch edges it learned (id -> replacement).
type remoteOriginLookupMsg struct {
	remote  string
	config  session.RemoteConfig
	gen     uint64 // remoteOriginGen[remote] when the lookup started
	ids     []string
	present map[string]bool
	next    map[string]string
	err     error
}

// remoteOriginLookupCmdLocked starts an exact lookup of the fork origins
// that remoteName's rows (a complete listing) lack and that are neither
// known gone nor already being looked up; nil when there are none. Caller
// holds remoteSessionsMu.
func (h *Home) remoteOriginLookupCmdLocked(remoteName string) tea.Cmd {
	rows := h.remoteSessions[remoteName]
	next := h.remoteOriginNext[remoteName]
	held := make(map[string]bool, len(rows))
	for i := range rows {
		held[rows[i].ID] = true
	}
	var ids []string
	asked := map[string]bool{}
	for i := range rows {
		id := string(rows[i].ForkedFrom)
		if id == "" || asked[id] || h.remoteOriginGone[remoteName][id] || h.remoteOriginLookups[remoteName][id] {
			continue
		}
		asked[id] = true
		// Held, or named through a known replacement.
		if remoteOriginRow(rows, id, next) >= 0 {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	// The sources the held replacements name but the listings hide: asked
	// about too, so a switch chain is followed back to an origin whose own
	// row may be gone while a replacement of it lives on.
	var hidden []string
	for i := range rows {
		if s := string(rows[i].Supersedes); s != "" && !held[s] && !asked[s] && next[s] == "" {
			asked[s] = true
			hidden = append(hidden, s)
		}
	}
	rc, ok := h.remotePollConfig[remoteName]
	if !ok {
		return nil
	}
	if h.remoteOriginLookups == nil {
		h.remoteOriginLookups = make(map[string]map[string]bool)
	}
	if h.remoteOriginLookups[remoteName] == nil {
		h.remoteOriginLookups[remoteName] = make(map[string]bool)
	}
	for _, id := range ids {
		h.remoteOriginLookups[remoteName][id] = true
	}
	runner := h.remoteRunner(remoteName, rc)
	ctx := h.ctx
	gen := h.remoteOriginGen[remoteName]
	return func() tea.Msg {
		lookupCtx, cancel := context.WithTimeout(ctx, rc.GetCommandTimeout())
		defer cancel()
		present, learned, err := lookupRemoteOrigins(lookupCtx, runner, ids, hidden, held)
		return remoteOriginLookupMsg{remote: remoteName, config: rc, gen: gen, ids: ids, present: present, next: learned, err: err}
	}
}

// lookupRemoteOrigins asks the remote which of ids it still has, in either
// scope, the hidden sources of cross-harness switches included
// (remoteLookupRunner): one request at one moment, so no scope change can
// hide a session. Each row it gets back names its switch edges
// (Supersedes, SupersededBy); a session an edge reaches that is neither
// held nor asked yet is asked about in the next round, so a chain of
// switches is followed to its live end, at most forkOriginHops rounds and
// remoteOriginLookupMaxIDs ids, cycle-safe. An origin with a known
// replacement is present: its line names the replacement, never
// "(deleted)". hidden are the held replacements' hidden sources, asked in
// the first round. A runner without the lookup answers from a focus
// request or its plain listing, which hide switched sources.
func lookupRemoteOrigins(ctx context.Context, runner remoteFetchRunner, ids, hidden []string, held map[string]bool) (map[string]bool, map[string]string, error) {
	lr, ok := runner.(remoteLookupRunner)
	if !ok {
		present, err := listRemoteOrigins(ctx, runner, ids)
		return present, nil, err
	}
	next := make(map[string]string)
	found := make(map[string]bool)
	queued := make(map[string]bool)
	ask := make([]string, 0, len(ids)+len(hidden))
	for _, id := range append(append([]string(nil), ids...), hidden...) {
		if !queued[id] && len(ask) < remoteOriginLookupMaxIDs {
			queued[id] = true
			ask = append(ask, id)
		}
	}
	for round := 0; round <= forkOriginHops && len(ask) > 0; round++ {
		rows, err := lr.LookupSessions(ctx, ask)
		if err != nil {
			return nil, nil, err
		}
		var more []string
		follow := func(id string) {
			if id != "" && !held[id] && !queued[id] && len(queued) < remoteOriginLookupMaxIDs {
				queued[id] = true
				more = append(more, id)
			}
		}
		for i := range rows {
			r := &rows[i]
			// The reply also carries the remote's hot rows; only the
			// asked rows are evidence here.
			if !queued[r.ID] {
				continue
			}
			found[r.ID] = true
			if s := string(r.Supersedes); s != "" && s != r.ID {
				if next[s] == "" {
					next[s] = r.ID
				}
				follow(s)
			}
			if s := string(r.SupersededBy); s != "" && s != r.ID {
				if next[r.ID] == "" {
					next[r.ID] = s
				}
				follow(s)
			}
		}
		ask = more
	}
	present := make(map[string]bool, len(ids))
	for _, id := range ids {
		if found[id] || next[id] != "" {
			present[id] = true
		}
	}
	return present, next, nil
}

// listRemoteOrigins is the lookup of a runner without LookupSessions: a
// focus request over both scopes, or the plain full listing from a remote
// without the sync protocol.
func listRemoteOrigins(ctx context.Context, runner remoteFetchRunner, ids []string) (map[string]bool, error) {
	var rows []session.RemoteSessionInfo
	if sr, ok := runner.(remoteSyncRunner); ok {
		res, err := sr.FocusSessions(ctx, session.RemoteSyncScopeAll, ids)
		if err != nil {
			return nil, err
		}
		rows = res.Sessions
	} else {
		listed, _, err := runner.FetchSessions(ctx)
		if err != nil {
			return nil, err
		}
		rows = listed
	}
	present := make(map[string]bool, len(ids))
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	for i := range rows {
		if want[rows[i].ID] {
			present[rows[i].ID] = true
		}
	}
	return present, nil
}

// forgetRemoteOriginEvidenceLocked drops what remoteName's lookups learned
// and the lookups still in flight, and moves its generation on so their
// answers are ignored: the name now means another host (or none), and the
// old host's answer says nothing about the new one. Caller holds
// remoteSessionsMu.
func (h *Home) forgetRemoteOriginEvidenceLocked(remoteName string) {
	delete(h.remoteOriginGone, remoteName)
	delete(h.remoteOriginLookups, remoteName)
	delete(h.remoteOriginSighted, remoteName)
	delete(h.remoteOriginNext, remoteName)
	if h.remoteOriginGen == nil {
		h.remoteOriginGen = make(map[string]uint64)
	}
	h.remoteOriginGen[remoteName]++
}

// noteRemoteOriginsSeenLocked records that the remote just sent rows (a
// poll, a focus pass, a push or a confirmed create): each is present now.
// That outdates any absence recorded for it, so the id leaves
// remoteOriginGone and a later miss shows its short id until a fresh exact
// lookup answers; and a lookup of it still in flight may have answered
// before the session came back, so its "gone" is not recorded
// (remoteOriginSighted). Only rows the remote sent count: held rows kept
// from an earlier listing are no new evidence. Caller holds
// remoteSessionsMu.
func (h *Home) noteRemoteOriginsSeenLocked(remoteName string, rows []session.RemoteSessionInfo) {
	gone, inFlight := h.remoteOriginGone[remoteName], h.remoteOriginLookups[remoteName]
	if len(gone) == 0 && len(inFlight) == 0 {
		return
	}
	for i := range rows {
		id := rows[i].ID
		delete(gone, id)
		if !inFlight[id] {
			continue
		}
		if h.remoteOriginSighted == nil {
			h.remoteOriginSighted = make(map[string]map[string]bool)
		}
		if h.remoteOriginSighted[remoteName] == nil {
			h.remoteOriginSighted[remoteName] = make(map[string]bool)
		}
		h.remoteOriginSighted[remoteName][id] = true
	}
}

// applyRemoteOriginLookup records the ids a lookup found gone. A failed
// lookup, or one for a remote whose config changed since, records nothing:
// the origin keeps its short id and the next complete listing asks again.
// A lookup started before the remote was repointed (an older generation)
// touches nothing: its in-flight marks were cleared with the repoint, and
// the ids it holds may be in flight again for the new host. An id the
// remote was seen to have after the lookup started (remoteOriginSighted)
// is not recorded gone: that answer is older than the sighting.
func (h *Home) applyRemoteOriginLookup(msg remoteOriginLookupMsg) {
	matches := h.remotePollConfigMatches(msg.remote, msg.config)
	h.remoteSessionsMu.Lock()
	defer h.remoteSessionsMu.Unlock()
	if msg.gen != h.remoteOriginGen[msg.remote] {
		return
	}
	sighted := make(map[string]bool, len(msg.ids))
	for _, id := range msg.ids {
		delete(h.remoteOriginLookups[msg.remote], id)
		if h.remoteOriginSighted[msg.remote][id] {
			sighted[id] = true
			delete(h.remoteOriginSighted[msg.remote], id)
		}
	}
	if msg.err != nil {
		uiLog.Info("remote_origin_lookup_failed", slog.String("remote", msg.remote), slog.String("error", msg.err.Error()))
		return
	}
	if !matches {
		return
	}
	if len(msg.next) > 0 {
		if h.remoteOriginNext == nil {
			h.remoteOriginNext = make(map[string]map[string]string)
		}
		if h.remoteOriginNext[msg.remote] == nil {
			h.remoteOriginNext[msg.remote] = make(map[string]string, len(msg.next))
		}
		learned := h.remoteOriginNext[msg.remote]
		for id, succ := range msg.next {
			learned[id] = succ
		}
		// A remote that forges edges must not grow this without bound:
		// evict older edges (not the ones just learned) past the cap.
		for id := range learned {
			if len(learned) <= remoteOriginNextMaxEdges {
				break
			}
			if _, fresh := msg.next[id]; !fresh {
				delete(learned, id)
			}
		}
	}
	for _, id := range msg.ids {
		if msg.present[id] || sighted[id] {
			delete(h.remoteOriginGone[msg.remote], id)
			continue
		}
		if h.remoteOriginGone == nil {
			h.remoteOriginGone = make(map[string]map[string]bool)
		}
		if h.remoteOriginGone[msg.remote] == nil {
			h.remoteOriginGone[msg.remote] = make(map[string]bool)
		}
		h.remoteOriginGone[msg.remote][id] = true
	}
}
