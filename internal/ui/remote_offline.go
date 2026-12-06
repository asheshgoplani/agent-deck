package ui

import (
	"fmt"
	"log/slog"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// An offline remote (its last poll never reached sshd and its link probe
// does not answer) must never slow or garble the local list:
//
//   - its header says "offline since 15:08" instead of the raw poll error;
//   - its rows carry the offline glyph and "· offline" instead of "?" and
//     "last known";
//   - Enter on one of its rows answers at once with
//     "pakbox is offline (last seen 15:08); retrying in 40s" instead of
//     handing the terminal to an ssh that prints "connect ... timed out"
//     over it after the dial timeout;
//   - polls back off as for any failed poll, and the hold is dropped the
//     moment the link probe answers again, so the host comes back on the
//     next frame rather than after the backoff.

// remoteOfflineGlyph marks the rows of an offline host.
const remoteOfflineGlyph = "⊘"

// remoteOfflineInfo is what the UI knows about an offline host.
type remoteOfflineInfo struct {
	// lastSeen is when the host last answered a poll; zero when it never
	// has.
	lastSeen time.Time
	// retryIn is how long the poll backoff still holds the host; zero when
	// the next tick may poll it.
	retryIn time.Duration
}

// remoteOffline reports whether name is offline: its last poll could not
// reach the host AND its latest link probe, taken in this process, failed.
// Two independent observations, so a poll record loaded from an earlier
// run (the host may be back) or one odd poll error never refuses an attach
// on its own.
func (h *Home) remoteOffline(name string) (remoteOfflineInfo, bool) {
	if !h.remoteLinkDown(name) {
		return remoteOfflineInfo{}, false
	}
	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	return h.remoteOfflineLocked(name)
}

// remoteLinkDown reports whether name's latest link probe failed within
// remoteLinkUpFreshness.
func (h *Home) remoteLinkDown(name string) bool {
	h.remoteLatencyMu.RLock()
	lat, ok := h.remoteLatency[name]
	h.remoteLatencyMu.RUnlock()
	return ok && lat.Offline && !lat.MeasuredAt.IsZero() && time.Since(lat.MeasuredAt) <= remoteLinkUpFreshness
}

// remoteOfflineLocked is remoteOffline for a caller that already knows the
// link probe failed and holds remoteSessionsMu.
func (h *Home) remoteOfflineLocked(name string) (remoteOfflineInfo, bool) {
	state, known := h.remotePolls[name]
	if !known || !state.Unreachable {
		return remoteOfflineInfo{}, false
	}
	info := remoteOfflineInfo{lastSeen: state.LastOKAt}
	// The rows' fetch stamp also says when the host last answered (it
	// survives an explicit retry, which drops the poll record), but only
	// for a host that has rows: a startup snapshot stamps a host it never
	// reached with the snapshot's own save time.
	if fetched := h.remoteFetchedAt[name]; len(h.remoteSessions[name]) > 0 && fetched.After(info.lastSeen) {
		info.lastSeen = fetched
	}
	now := h.remoteClock()
	if b := h.remotePollBackoffs[name]; b.active(now) {
		info.retryIn = b.until.Sub(now)
	}
	return info, true
}

// formatRemoteLastSeen renders a last-seen time as "15:08" today, or
// "Nov 29 15:08" on another day.
func formatRemoteLastSeen(t, now time.Time) string {
	t = t.Local()
	now = now.Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// headerNote is the remote header's one short status: "offline since 15:08"
// (or "offline" for a host never reached).
func (o remoteOfflineInfo) headerNote(now time.Time) string {
	if o.lastSeen.IsZero() {
		return "offline"
	}
	return "offline since " + formatRemoteLastSeen(o.lastSeen, now)
}

// previewNote is the host preview's status line: "Offline since 15:08", or
// "Offline (never reached)". The retry countdown is left to the footer a
// refused attach shows, so a resting preview does not tick.
func (o remoteOfflineInfo) previewNote(now time.Time) string {
	if o.lastSeen.IsZero() {
		return "Offline (never reached)"
	}
	return "Offline since " + formatRemoteLastSeen(o.lastSeen, now)
}

// attachRefusal is what Enter on an offline host's row answers with.
func (o remoteOfflineInfo) attachRefusal(name string, now time.Time) string {
	seen := "never reached"
	if !o.lastSeen.IsZero() {
		seen = "last seen " + formatRemoteLastSeen(o.lastSeen, now)
	}
	retry := "retrying now"
	if o.retryIn > 0 {
		retry = "retrying in " + formatRemoteRetry(o.retryIn)
	}
	return fmt.Sprintf("%s is offline (%s); %s", name, seen, retry)
}

// formatRemoteRetry renders a backoff remainder as "40s" or "3m".
func formatRemoteRetry(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", max(1, int((d+time.Second-1)/time.Second)))
	}
	return fmt.Sprintf("%dm", int((d+time.Minute-1)/time.Minute))
}

// refuseOfflineAttach answers an attach or open on an offline host's row at
// once: the footer says so, and a poll is started when the backoff does not
// hold the host. ok is false for a host that is not offline; the caller then
// attaches as usual.
func (h *Home) refuseOfflineAttach(name string) (tea.Cmd, bool) {
	info, offline := h.remoteOffline(name)
	if !offline {
		return nil, false
	}
	h.setOfflineRefusal(name, info)
	if info.retryIn > 0 {
		return nil, true
	}
	return h.remoteFetchNowCmd(), true
}

// reportOfflineRemote is refuseOfflineAttach for a caller that cannot run a
// command (insert mode): it only says so in the footer. The poll tick
// retries the host on its own.
func (h *Home) reportOfflineRemote(name string) bool {
	info, offline := h.remoteOffline(name)
	if offline {
		h.setOfflineRefusal(name, info)
	}
	return offline
}

func (h *Home) setOfflineRefusal(name string, info remoteOfflineInfo) {
	uiLog.Info("remote_attach_refused_offline", slog.String("remote", name), slog.Duration("retry_in", info.retryIn))
	h.setError(fmt.Errorf("%s", info.attachRefusal(name, h.remoteClock())))
}

// remoteFetchNowCmd starts a poll of every remote now (hosts held by backoff
// skip it, see beginRemotePoll). A fetch already in flight is followed by
// one more. Called on the UI loop.
func (h *Home) remoteFetchNowCmd() tea.Cmd {
	h.remoteSessionsMu.Lock()
	defer h.remoteSessionsMu.Unlock()
	if h.remotesFetchActive {
		h.remoteRefetchWanted = true
		return nil
	}
	h.remotesFetchActive = true
	return h.fetchRemoteSessions
}

// resumeRemotesBackOnline drops the poll backoff of every offline host in
// backUp (hosts whose link probe failed last time and answers now) and polls
// now when it dropped any: a host back on the network shows live rows on the
// next poll instead of after the remaining backoff. Only that down-to-up
// transition resumes, so a host that answers the probe but keeps failing
// its listing still backs off. Called on the UI loop.
func (h *Home) resumeRemotesBackOnline(backUp []string) tea.Cmd {
	resumed := false
	h.remoteSessionsMu.Lock()
	for _, name := range backUp {
		state, known := h.remotePolls[name]
		if !known || !state.Unreachable {
			continue
		}
		if _, held := h.remotePollBackoffs[name]; !held {
			continue
		}
		delete(h.remotePollBackoffs, name)
		resumed = true
		uiLog.Info("remote_back_online", slog.String("remote", name))
	}
	h.remoteSessionsMu.Unlock()
	if !resumed {
		return nil
	}
	return h.remoteFetchNowCmd()
}

// remotePollUnreachable reports whether name's last poll never reached the
// host (see session.RemotePollState.Unreachable).
func (h *Home) remotePollUnreachable(name string) bool {
	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	return h.remotePolls[name].Unreachable
}
