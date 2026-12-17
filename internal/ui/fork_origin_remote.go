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
	if i := remoteOriginRow(rows, originID); i >= 0 {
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
// so the chain is followed backwards, through each replacement's
// Supersedes, as the local path follows SupersededBy (forkOrigin). A hop
// through a source the listings hide cannot be followed; that origin keeps
// its short id or the lookup's answer.
func remoteOriginRow(rows []session.RemoteSessionInfo, originID string) int {
	id := originID
	for hop := 0; hop <= forkOriginHops; hop++ {
		next := -1
		for i := range rows {
			if rows[i].ID == id {
				return i
			}
			if next < 0 && string(rows[i].Supersedes) == id && rows[i].ID != id {
				next = i
			}
		}
		if next < 0 {
			return -1
		}
		id = rows[next].ID
	}
	return -1
}

// remoteOriginLookupMsg is the answer of one exact origin lookup: of the
// ids asked for, present names those the remote still has, in either scope.
type remoteOriginLookupMsg struct {
	remote  string
	config  session.RemoteConfig
	gen     uint64 // remoteOriginGen[remote] when the lookup started
	ids     []string
	present map[string]bool
	err     error
}

// remoteOriginLookupCmdLocked starts an exact lookup of the fork origins
// that remoteName's rows (a complete listing) lack and that are neither
// known gone nor already being looked up; nil when there are none. Caller
// holds remoteSessionsMu.
func (h *Home) remoteOriginLookupCmdLocked(remoteName string) tea.Cmd {
	rows := h.remoteSessions[remoteName]
	held := make(map[string]bool, len(rows))
	for i := range rows {
		held[rows[i].ID] = true
		// A switched origin is named through its replacement.
		if s := string(rows[i].Supersedes); s != "" {
			held[s] = true
		}
	}
	var ids []string
	asked := map[string]bool{}
	for i := range rows {
		id := string(rows[i].ForkedFrom)
		if id == "" || held[id] || asked[id] || h.remoteOriginGone[remoteName][id] || h.remoteOriginLookups[remoteName][id] {
			continue
		}
		asked[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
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
		present, err := lookupRemoteOrigins(lookupCtx, runner, ids)
		return remoteOriginLookupMsg{remote: remoteName, config: rc, gen: gen, ids: ids, present: present, err: err}
	}
}

// lookupRemoteOrigins asks the remote, in one request, which of ids it has
// in either scope: a focus request over both scopes (one listing at one
// moment, so no scope change can hide a session), or the plain full listing
// from a remote without the sync protocol.
func lookupRemoteOrigins(ctx context.Context, runner remoteFetchRunner, ids []string) (map[string]bool, error) {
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
