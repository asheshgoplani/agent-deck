package ui

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Remote sync in the TUI (DESIGN decisions 1, 4, 5 and 8 of the remote
// scale work; docs/remote-polling-contract.md "What a poll asks for").
//
//   - A poll asks for the active scope only. Archived rows are asked for
//     (scope archived, paged by the sync client) only while the archived
//     view is open; between visits the rows already held are kept but no
//     longer refreshed. The remote's active/archived totals come with every
//     reply (remoteSyncCounts).
//   - The first poll of a host in this process refreshes its hot rows
//     first (focus pass) and paints them before the active sync runs.
//     Moving the selection onto a remote row refreshes that row the same
//     way. Both hold the host's poll slot, so they never overlap a poll.
//   - A bare channel push ("changed" without rows) polls that host alone.
//   - A poll running longer than remotePollUpdatingAfter says "· updating";
//     a poll that timed out while the latency probe answers keeps the last
//     good rows, dimmed, instead of the unreachable markers.

// remoteSyncRunner is the optional part of a remote fetch runner that speaks
// the sync protocol (session.SSHRunner does). A runner without it is polled
// with FetchSessions, every row every time, as before.
type remoteSyncRunner interface {
	SyncSessions(ctx context.Context, scope string) (session.RemoteSyncResult, error)
	FocusSessions(ctx context.Context, scope string, ids []string) (session.RemoteSyncResult, error)
	SyncCapability() (supported, known bool)
}

const (
	// remotePollUpdatingAfter is how long a poll of one host runs before
	// its header says "· updating".
	remotePollUpdatingAfter = 3 * time.Second
	// remoteLinkUpFreshness is how recent a successful latency probe must be
	// for a timed-out poll to count as "slow, link up" rather than
	// unreachable.
	remoteLinkUpFreshness = 2 * time.Minute
	// remoteFocusMaxIDs bounds the ids one focus request names.
	remoteFocusMaxIDs = 256
	// remoteRowFocusMinGap is the shortest gap between two selection focus
	// refreshes of the same row.
	remoteRowFocusMinGap = 5 * time.Second
)

// remoteListing is one poll's answer for one host.
type remoteListing struct {
	sessions []session.RemoteSessionInfo
	stats    *session.ListStats
	// counts are the remote's per-scope totals (nil for a runner without
	// the sync protocol).
	counts *session.RemoteSyncCounts
	// activeOnly is set when sessions holds no archived rows because none
	// were asked for: the handler keeps the archived rows it holds.
	activeOnly bool
	// partial is set when the archived page failed while the active one
	// answered.
	partial bool
}

// remoteRunner builds the runner one fetch of name talks to.
func (h *Home) remoteRunner(name string, rc session.RemoteConfig) remoteFetchRunner {
	if h.newRemoteFetchRunner != nil {
		return h.newRemoteFetchRunner(name, rc)
	}
	return session.NewSSHRunner(name, rc)
}

// listRemoteSessions runs the session part of one poll: the active scope,
// plus the archived scope while the archived view is open. Against a remote
// known not to speak --sync it asks for everything at once, as before: the
// whole listing comes anyway, so splitting it would only cost a second one.
func (h *Home) listRemoteSessions(ctx context.Context, name string, runner remoteFetchRunner) (remoteListing, error) {
	sr, ok := runner.(remoteSyncRunner)
	if !ok {
		sessions, stats, err := runner.FetchSessions(ctx)
		return remoteListing{sessions: sessions, stats: stats}, err
	}
	scope := session.RemoteSyncScopeActive
	if supported, known := sr.SyncCapability(); known && !supported {
		scope = session.RemoteSyncScopeAll
	}
	res, err := sr.SyncSessions(ctx, scope)
	if err != nil {
		return remoteListing{}, err
	}
	out := remoteListing{sessions: res.Sessions, stats: res.Stats, counts: &res.Counts, activeOnly: scope == session.RemoteSyncScopeActive}
	if !out.activeOnly || !h.remoteArchivedView.Load() {
		return out, nil
	}
	// The archived view is open: bring its rows too. A legacy remote just
	// answered with every row and dropped the archived ones here, so ask
	// it for all of them in one listing instead.
	archScope := session.RemoteSyncScopeArchived
	if res.Wire.Legacy {
		archScope = session.RemoteSyncScopeAll
	}
	arch, err := sr.SyncSessions(ctx, archScope)
	if err != nil {
		uiLog.Info("remote_archived_sync_failed", slog.String("remote", name), slog.String("error", err.Error()))
		out.partial = true
		return out, nil
	}
	if archScope == session.RemoteSyncScopeAll {
		out.sessions, out.stats = arch.Sessions, arch.Stats
	} else {
		out.sessions = append(append(make([]session.RemoteSessionInfo, 0, len(res.Sessions)+len(arch.Sessions)), res.Sessions...), arch.Sessions...)
	}
	out.counts = &arch.Counts
	out.activeOnly = false
	return out, nil
}

// keepHeldArchived returns fetched (active rows only) followed by the
// archived rows held for the host that fetched does not list: the archived
// rows were not asked for this poll, so they stay as last seen. A row the
// active listing names wins (it was unarchived since).
func keepHeldArchived(held, fetched []session.RemoteSessionInfo) []session.RemoteSessionInfo {
	ids := make(map[string]bool, len(fetched))
	for i := range fetched {
		ids[fetched[i].ID] = true
	}
	out := fetched
	copied := false
	for _, rs := range held {
		if !rs.Archived || ids[rs.ID] {
			continue
		}
		if !copied {
			out = append(make([]session.RemoteSessionInfo, 0, len(fetched)+8), fetched...)
			copied = true
		}
		out = append(out, rs)
	}
	return out
}

// remoteHotTargets is what the UI loop last had selected and holding the
// mic, for the focus pass of a poll goroutine. Guarded by remoteSessionsMu.
type remoteHotTargets struct {
	selRemote, selID     string
	voiceRemote, voiceID string
}

// noteRemoteHotTargets records, for poll goroutines, whether the archived
// view is open, the selected row and the voice mic target. Called on the UI
// loop.
func (h *Home) noteRemoteHotTargets() {
	h.remoteArchivedView.Store(h.statusFilter == FilterModeArchived)
	var t remoteHotTargets
	if h.cursor >= 0 && h.cursor < len(h.flatItems) {
		if item := h.flatItems[h.cursor]; item.Type == session.ItemTypeRemoteSession && item.RemoteSession != nil {
			t.selRemote, t.selID = item.RemoteName, item.RemoteSession.ID
		}
	}
	if st := h.voiceState; st != nil && st.Target.Remote != "" {
		t.voiceRemote, t.voiceID = st.Target.Remote, st.Target.SessionID
	}
	h.remoteSessionsMu.Lock()
	h.remoteHot = t
	h.remoteSessionsMu.Unlock()
}

// remoteHotIDsLocked lists the ids of name's rows worth refreshing first:
// the selected row, the voice mic target, and every held row that was
// running, waiting or starting, a conductor or a favourite. Caller holds
// remoteSessionsMu.
func (h *Home) remoteHotIDsLocked(name string) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] && len(ids) < remoteFocusMaxIDs {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if h.remoteHot.selRemote == name {
		add(h.remoteHot.selID)
	}
	if h.remoteHot.voiceRemote != "" && strings.EqualFold(h.remoteHot.voiceRemote, name) {
		add(h.remoteHot.voiceID)
	}
	var rest []string
	for _, rs := range h.remoteSessions[name] {
		if rs.Archived {
			continue
		}
		switch rs.Status {
		case "running", "waiting", "starting":
			rest = append(rest, rs.ID)
			continue
		}
		if rs.ConductorName != "" || (rs.Favorite != nil && *rs.Favorite) {
			rest = append(rest, rs.ID)
		}
	}
	sort.Strings(rest)
	for _, id := range rest {
		add(id)
	}
	return ids
}

// remoteFocusFirst runs the focus pass of a host's first poll in this
// process, when the remote is known to speak --sync: the hot rows come back
// in one small request and paint before the active sync. ok is false when
// no focus pass ran or it failed (the poll goes on either way).
func (h *Home) remoteFocusFirst(gen uint64, name string, rc session.RemoteConfig, configured []string, runner remoteFetchRunner) (remoteSessionsFetchedMsg, bool) {
	sr, isSync := runner.(remoteSyncRunner)
	if !isSync {
		return remoteSessionsFetchedMsg{}, false
	}
	supported, known := sr.SyncCapability()
	h.remoteSessionsMu.Lock()
	primed := h.remoteFocusPrimed[name]
	if !primed && known {
		// Only a known verdict primes the host. While it is unknown (first
		// contact, or the remote's version changed) the poll learns it, and
		// until one poll of the host lands the next one may still run the
		// focus pass (markRemoteFocusPrimedLocked).
		h.markRemoteFocusPrimedLocked(name)
	}
	ids := h.remoteHotIDsLocked(name)
	h.remoteSessionsMu.Unlock()
	if primed || !known || !supported {
		return remoteSessionsFetchedMsg{}, false
	}
	return h.runRemoteFocus(gen, name, rc, configured, sr, ids)
}

// markRemoteFocusPrimedLocked records that name needs no focus-first pass
// any more in this process: one ran, or a poll of the host landed (its rows
// are then as fresh as a focus pass would make them). Caller holds
// remoteSessionsMu.
func (h *Home) markRemoteFocusPrimedLocked(name string) {
	if h.remoteFocusPrimed == nil {
		h.remoteFocusPrimed = make(map[string]bool)
	}
	h.remoteFocusPrimed[name] = true
}

// runRemoteFocus asks name for ids plus its hot set and shapes the answer
// as a focus result. The caller holds the host's poll slot.
func (h *Home) runRemoteFocus(gen uint64, name string, rc session.RemoteConfig, configured []string, sr remoteSyncRunner, ids []string) (remoteSessionsFetchedMsg, bool) {
	ctx, cancel := context.WithTimeout(h.ctx, rc.GetCommandTimeout())
	defer cancel()
	started := time.Now()
	res, err := sr.FocusSessions(ctx, session.RemoteSyncScopeActive, ids)
	if err != nil {
		uiLog.Info("remote_focus_failed", slog.String("remote", name), slog.String("error", err.Error()))
		return remoteSessionsFetchedMsg{}, false
	}
	uiLog.Debug("remote_focus", slog.String("remote", name), slog.Int("ids", len(ids)), slog.Int("rows", res.Wire.Upserts), slog.Int("bytes", res.Wire.Bytes), slog.Duration("took", time.Since(started)))
	// res.Sessions is every row the client holds for the scope, saved state
	// from an earlier process included. Only the rows the remote just sent
	// are fresh; the rest must keep their stale markers.
	got := make(map[string]bool, len(res.Refreshed))
	for _, id := range res.Refreshed {
		got[id] = true
	}
	rows := make([]session.RemoteSessionInfo, 0, len(got))
	for _, rs := range res.Sessions {
		if got[rs.ID] {
			rs.RemoteName = name
			rows = append(rows, rs)
		}
	}
	msg := remoteSessionsFetchedMsg{
		gen:        gen,
		pollName:   name,
		pollConfig: rc,
		focus:      true,
		sessions:   map[string][]session.RemoteSessionInfo{name: rows},
		syncCounts: map[string]session.RemoteSyncCounts{name: res.Counts},
	}
	for _, id := range ids {
		if !got[id] {
			msg.focusGone = append(msg.focusGone, id)
		}
	}
	return msg, true
}

// applyRemoteFocusPass upserts a focus result's rows into the host's rows and
// marks them fresh, so they render live even while the host's other rows
// are still the startup snapshot. Ids asked for that the remote no longer
// lists as active leave the active view. Nothing else is touched: the full
// poll that follows settles the rest.
func (h *Home) applyRemoteFocusPass(msg remoteSessionsFetchedMsg) {
	name := msg.pollName
	if !h.remotePollConfigMatches(name, msg.pollConfig) {
		return
	}
	h.remoteSessionsMu.Lock()
	if msg.gen < h.remoteFetchApplied[name] {
		h.remoteSessionsMu.Unlock()
		return
	}
	if h.remoteSessions == nil {
		h.remoteSessions = make(map[string][]session.RemoteSessionInfo)
	}
	h.remoteSessions[name] = upsertRemoteRows(h.remoteSessions[name], msg.sessions[name], msg.focusGone)
	h.noteRemoteOriginsSeenLocked(name, msg.sessions[name])
	if len(msg.focusGone) > 0 {
		// An active-only pass dropped held rows it could not see: one may
		// only have been archived, so the rows are no longer every row the
		// remote has (#3639). Absence recorded against the old listing goes
		// with it.
		delete(h.remoteListComplete, name)
		delete(h.remoteOriginGone, name)
	}
	if h.remoteFocusFresh == nil {
		h.remoteFocusFresh = make(map[string]map[string]time.Time)
	}
	fresh := h.remoteFocusFresh[name]
	if fresh == nil {
		fresh = make(map[string]time.Time)
		h.remoteFocusFresh[name] = fresh
	}
	now := time.Now()
	for _, rs := range msg.sessions[name] {
		fresh[rs.ID] = now
	}
	h.storeRemoteSyncCountsLocked(msg.syncCounts)
	h.remoteSessionsMu.Unlock()
	h.cachedStatusCounts.valid.Store(false)
	h.rebuildFlatItemsKeepingSelection()
}

// upsertRemoteRows replaces held rows by id with fresh ones (keeping their
// place), appends fresh rows not held, and drops the active rows named in
// gone.
func upsertRemoteRows(held, fresh []session.RemoteSessionInfo, gone []string) []session.RemoteSessionInfo {
	byID := make(map[string]session.RemoteSessionInfo, len(fresh))
	for _, rs := range fresh {
		byID[rs.ID] = rs
	}
	drop := make(map[string]bool, len(gone))
	for _, id := range gone {
		drop[id] = true
	}
	out := make([]session.RemoteSessionInfo, 0, len(held)+len(fresh))
	placed := make(map[string]bool, len(fresh))
	for _, rs := range held {
		if f, ok := byID[rs.ID]; ok {
			if !placed[rs.ID] {
				out = append(out, f)
				placed[rs.ID] = true
			}
			continue
		}
		if drop[rs.ID] && !rs.Archived {
			continue
		}
		out = append(out, rs)
	}
	for _, rs := range fresh {
		if !placed[rs.ID] {
			out = append(out, rs)
			placed[rs.ID] = true
		}
	}
	return out
}

// storeRemoteSyncCountsLocked keeps each remote's per-scope totals. Caller
// holds remoteSessionsMu.
func (h *Home) storeRemoteSyncCountsLocked(counts map[string]session.RemoteSyncCounts) {
	if len(counts) == 0 {
		return
	}
	if h.remoteSyncCounts == nil {
		h.remoteSyncCounts = make(map[string]session.RemoteSyncCounts)
	}
	for name, c := range counts {
		h.remoteSyncCounts[name] = c
	}
}

// remoteArchivedCount is how many archived sessions name's profile has, as
// its last sync reply said; known is false for a remote polled without the
// sync protocol (its archived rows are all held then).
func (h *Home) remoteArchivedCount(name string) (n int, known bool) {
	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	c, ok := h.remoteSyncCounts[name]
	return c.Archived, ok
}

// remoteRowFreshLocked reports whether a focus pass refreshed name/id since
// the host's last full poll, less than remoteRowStaleAge ago. Caller holds
// remoteSessionsMu.
func (h *Home) remoteRowFreshLocked(name, id string) bool {
	at, ok := h.remoteFocusFresh[name][id]
	return ok && time.Since(at) < remoteRowStaleAge
}

// remoteRowFocusCmd refreshes the selected remote row name/id with a focus
// request, at most once per remoteRowFocusMinGap per row. Called on the UI
// loop.
func (h *Home) remoteRowFocusCmd(name, id string) tea.Cmd {
	if name == "" || id == "" {
		return nil
	}
	key := name + "\x00" + id
	now := h.remoteClock()
	if last, ok := h.remoteRowFocusAt[key]; ok && now.Sub(last) < remoteRowFocusMinGap {
		return nil
	}
	if h.remoteRowFocusAt == nil {
		h.remoteRowFocusAt = make(map[string]time.Time)
	}
	h.remoteRowFocusAt[key] = now
	return func() tea.Msg {
		msg, ok := h.focusRemoteRow(name, id)
		if !ok {
			return nil
		}
		return msg
	}
}

// focusRemoteRow is one selection focus refresh. It takes the host's poll
// slot like a poll (skipped while a poll runs or the host is held by
// backoff) but records nothing about the host's health: it is an extra,
// not one of the polls the backoff counts. A remote not known to speak
// --sync is skipped, since a focus there would be a whole listing.
func (h *Home) focusRemoteRow(name, id string) (remoteSessionsFetchedMsg, bool) {
	config, err := session.LoadUserConfig()
	if err != nil || config == nil {
		return remoteSessionsFetchedMsg{}, false
	}
	rc, ok := config.Remotes[name]
	if !ok || rc.Paused {
		return remoteSessionsFetchedMsg{}, false
	}
	sr, ok := h.remoteRunner(name, rc).(remoteSyncRunner)
	if !ok {
		return remoteSessionsFetchedMsg{}, false
	}
	if supported, known := sr.SyncCapability(); !known || !supported {
		return remoteSessionsFetchedMsg{}, false
	}
	if !h.beginRemotePoll(name, rc) {
		return remoteSessionsFetchedMsg{}, false
	}
	defer h.releaseRemotePoll(name)
	gen := atomic.AddUint64(&h.remoteFetchSeq, 1)
	return h.runRemoteFocus(gen, name, rc, nil, sr, []string{id})
}

// remoteFeedIsBare reports whether name's channel runs the bare feed: its
// "changed" events carry no rows and each one asks for a delta poll.
func (h *Home) remoteFeedIsBare(name string) bool {
	if h.remoteFeedBare != nil {
		return h.remoteFeedBare(name)
	}
	ch := session.RemoteChannelFor(name)
	return ch != nil && ch.Bare()
}

// remoteBarePushCmd answers a bare "changed" event from name: one delta
// poll of that host alone. While a poll of it runs, the push is remembered
// and the poll is repeated once it lands (the running one may predate the
// change). Called on the UI loop.
func (h *Home) remoteBarePushCmd(name string) tea.Cmd {
	h.remoteSessionsMu.Lock()
	if h.remotePollActive[name] {
		if h.remotePushWanted == nil {
			h.remotePushWanted = make(map[string]bool)
		}
		h.remotePushWanted[name] = true
		h.remoteSessionsMu.Unlock()
		return nil
	}
	h.remoteSessionsMu.Unlock()
	return h.remoteHostRoundCmd(name)
}

// remotePendingPushCmd answers a bare push that came while name's poll slot
// was held by something whose result does not read remotePushWanted: a
// selection focus, or a poll whose result is dropped as stale or for a
// changed config. When a regular poll is running now, the flag is left for
// that poll to pick up. Called on the UI loop.
func (h *Home) remotePendingPushCmd(name string) tea.Cmd {
	if name == "" {
		return nil
	}
	h.remoteSessionsMu.Lock()
	if !h.remotePushWanted[name] || h.remotePollActive[name] {
		h.remoteSessionsMu.Unlock()
		return nil
	}
	delete(h.remotePushWanted, name)
	h.remoteSessionsMu.Unlock()
	return h.remoteHostRoundCmd(name)
}

// remoteHostRoundCmd is a fetch round of one configured host.
func (h *Home) remoteHostRoundCmd(name string) tea.Cmd {
	return func() tea.Msg {
		config, err := session.LoadUserConfig()
		if err != nil || config == nil {
			return nil
		}
		remotes := session.ActiveRemotes(config.Remotes)
		rc, ok := remotes[name]
		if !ok {
			return nil
		}
		names := make([]string, 0, len(remotes))
		for configured := range remotes {
			names = append(names, configured)
		}
		gen := atomic.AddUint64(&h.remoteFetchSeq, 1)
		return remoteFetchRoundMsg{gen: gen, fetches: []tea.Cmd{
			func() tea.Msg { return h.fetchOneRemote(gen, name, rc, names) },
		}}
	}
}

// remotePollUpdating reports whether a poll of name has been running for
// longer than remotePollUpdatingAfter. Caller holds remoteSessionsMu.
func (h *Home) remotePollUpdatingLocked(name string) bool {
	if !h.remotePollActive[name] {
		return false
	}
	started, ok := h.remotePollStarted[name]
	return ok && h.remoteClock().Sub(started) > remotePollUpdatingAfter
}

// remoteLinkUp reports whether name's latency probe answered within
// remoteLinkUpFreshness.
func (h *Home) remoteLinkUp(name string) bool {
	h.remoteLatencyMu.RLock()
	lat, ok := h.remoteLatency[name]
	h.remoteLatencyMu.RUnlock()
	return ok && !lat.Offline && !lat.MeasuredAt.IsZero() && time.Since(lat.MeasuredAt) <= remoteLinkUpFreshness
}

// remotePollSlowLinkUp reports whether name's last poll timed out while its
// link answers: the host is slow, not gone, so its last good rows stay on
// screen dimmed with "· updating, last good <age>" instead of "?" and
// "last known".
func (h *Home) remotePollSlowLinkUp(name string) bool {
	if !h.remoteLinkUp(name) {
		return false
	}
	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	return h.remotePollTimedOutLocked(name)
}

// remotePollTimedOutLocked reports whether name's last poll ended in a
// timeout. Caller holds remoteSessionsMu.
func (h *Home) remotePollTimedOutLocked(name string) bool {
	state, known := h.remotePolls[name]
	return known && state.LastPollStatus == "timeout"
}

// remoteUpdatingNote is the "· updating, last good <age>" text of a slow
// host with a live link.
func (h *Home) remoteUpdatingNote(name string) string {
	if age, known := h.remoteRowAge(name); known {
		return "· updating, last good " + formatRemoteAge(age)
	}
	return "· updating"
}

// remoteRowView is how one remote row renders its freshness.
type remoteRowView struct {
	// unavailable: "?" glyph and "last known" (host unreachable).
	unavailable bool
	// offline: with unavailable, the host's last poll never reached it and
	// its link is down: the offline glyph and "offline" instead.
	offline bool
	// slow: dimmed glyph and "updating, last good <age>" (poll timed out,
	// link up).
	slow bool
	// stale: dimmed glyph and "status <age> old".
	stale bool
	age   time.Duration
}

// remoteRowViewFor is the freshness of row name/id. A row a focus pass just
// refreshed renders live whatever the host's poll state.
func (h *Home) remoteRowViewFor(name, id string) remoteRowView {
	h.remoteSessionsMu.RLock()
	fresh := id != "" && h.remoteRowFreshLocked(name, id)
	h.remoteSessionsMu.RUnlock()
	if fresh {
		return remoteRowView{}
	}
	if h.remotePollSlowLinkUp(name) {
		age, _ := h.remoteRowAge(name)
		return remoteRowView{slow: true, stale: true, age: age}
	}
	if h.remotePollUnavailable(name) {
		_, offline := h.remoteOffline(name)
		return remoteRowView{unavailable: true, offline: offline}
	}
	age, stale := h.remoteRowStale(name)
	return remoteRowView{stale: stale, age: age}
}

// note is the row's freshness suffix text ("" for a live row).
func (v remoteRowView) note() string {
	switch {
	case v.offline:
		return "· offline"
	case v.unavailable:
		return "· last known"
	case v.slow && v.age > 0:
		return "· updating, last good " + formatRemoteAge(v.age)
	case v.slow:
		return "· updating"
	case v.stale:
		return "· status " + formatRemoteAge(v.age) + " old"
	}
	return ""
}

// glyph is the status glyph an unavailable row shows in place of its own.
func (v remoteRowView) glyph() string {
	if v.offline {
		return remoteOfflineGlyph
	}
	return "?"
}

// remoteArchivedViewOpenedCmd polls every remote at once when the archived
// view has just opened, so its archived rows arrive now rather than on the
// next tick. A poll already in flight is followed by one more (it may have
// started before the view opened). Called on the UI loop.
func (h *Home) remoteArchivedViewOpenedCmd() tea.Cmd {
	h.remoteSessionsMu.Lock()
	defer h.remoteSessionsMu.Unlock()
	if len(h.remotePollConfig) == 0 && len(h.remoteSessions) == 0 {
		return nil
	}
	if h.remotesFetchActive {
		h.remoteRefetchWanted = true
		return nil
	}
	h.remotesFetchActive = true
	return h.fetchRemoteSessions
}
