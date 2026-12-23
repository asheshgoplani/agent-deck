package ui

import (
	"fmt"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// seedRemotePolls publishes configured hosts even before their first successful
// listing. Observations are identity-bound; a repointed name starts unknown.
func (h *Home) seedRemotePolls(remotes map[string]session.RemoteConfig) {
	h.remotePollMu.Lock()
	defer h.remotePollMu.Unlock()
	states := session.LoadRemotePolls()
	h.remoteSessionsMu.Lock()
	defer h.remoteSessionsMu.Unlock()
	if h.remotePolls == nil {
		h.remotePolls = make(map[string]session.RemotePollState)
	}
	if h.remoteSessions == nil {
		h.remoteSessions = make(map[string][]session.RemoteSessionInfo)
	}
	for name, rc := range remotes {
		if old, exists := h.remotePollConfig[name]; exists && (old.Host != rc.Host || old.GetProfile() != rc.GetProfile() || old.GetAgentDeckPath() != rc.GetAgentDeckPath()) {
			delete(h.remoteSessions, name)
			delete(h.remoteGroups, name)
			delete(h.remoteFromCache, name)
			delete(h.remotePollBackoffs, name)
			delete(h.remoteFocusPrimed, name)
			delete(h.remoteFocusFresh, name)
			delete(h.remoteSyncCounts, name)
			delete(h.remoteListComplete, name)
			h.forgetRemoteOriginEvidenceLocked(name)
		}
		state := states[name]
		if !state.Matches(rc) {
			state = session.RemotePollState{LastPollStatus: "unknown"}
			// The record this hold was saved with is gone: it was reset
			// (`remote list --retry`, possibly from another process), so
			// nothing justifies holding the host back. A hold whose record
			// never reached the cache stays: dropping it would poll a
			// failing host on every tick.
			if h.remotePollBackoffs[name].saved {
				delete(h.remotePollBackoffs, name)
			}
		}
		h.remotePolls[name] = state
		if _, exists := h.remoteSessions[name]; !exists {
			h.remoteSessions[name] = nil
		}
	}
	h.remotePollConfig = make(map[string]session.RemoteConfig, len(remotes))
	for name, rc := range remotes {
		h.remotePollConfig[name] = rc
	}
	for name := range h.remotePolls {
		if _, exists := remotes[name]; !exists {
			delete(h.remotePolls, name)
		}
	}
	for _, evidence := range []map[string]map[string]bool{h.remoteOriginGone, h.remoteOriginLookups, h.remoteOriginSighted} {
		for name := range evidence {
			if _, exists := remotes[name]; !exists {
				h.forgetRemoteOriginEvidenceLocked(name)
			}
		}
	}
	for name := range h.remoteOriginNext {
		if _, exists := remotes[name]; !exists {
			h.forgetRemoteOriginEvidenceLocked(name)
		}
	}
	for name := range h.remotePollBackoffs {
		if _, exists := remotes[name]; !exists {
			delete(h.remotePollBackoffs, name)
		}
	}
}

// remoteAuthBlocked holds auxiliary SSH probes (latency, preview) for as long
// as the last poll failed authentication, even past RemoteAuthRetryBackoff:
// only the session poll re-attempts the credential (beginRemotePoll), so a
// broken key is tried once per backoff window rather than on every latency
// tick. A successful poll or an explicit retry clears the status.
func (h *Home) remoteAuthBlocked(name string, rc session.RemoteConfig) bool {
	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	state := h.remotePolls[name]
	return state.Matches(rc) && state.LastPollStatus == "auth_failed"
}

func (h *Home) beginRemotePoll(name string, rc session.RemoteConfig) bool {
	h.remoteSessionsMu.Lock()
	defer h.remoteSessionsMu.Unlock()
	state := h.remotePolls[name]
	// One poll per host at a time, and none while the host is held by
	// backoff after slow or failed polls (docs/remote-polling-contract.md).
	if rc.Paused || h.ctx.Err() != nil || h.remotePollActive[name] || (state.Matches(rc) && state.AuthBlocked(time.Now())) || h.remotePollBackoffs[name].active(h.remoteClock()) {
		return false
	}
	if h.remotePollActive == nil {
		h.remotePollActive = make(map[string]bool)
	}
	h.remotePollActive[name] = true
	if h.remotePollStarted == nil {
		h.remotePollStarted = make(map[string]time.Time)
	}
	h.remotePollStarted[name] = h.remoteClock()
	return true
}

// releaseRemotePoll frees name's poll slot without recording anything about
// the host (a selection focus refresh is not one of the polls backoff counts).
func (h *Home) releaseRemotePoll(name string) {
	h.remoteSessionsMu.Lock()
	delete(h.remotePollActive, name)
	delete(h.remotePollStarted, name)
	h.remoteSessionsMu.Unlock()
}

func (h *Home) finishRemotePoll(name string, rc session.RemoteConfig, started time.Time, err error) {
	h.remotePollMu.Lock()
	defer h.remotePollMu.Unlock()
	configured := h.remotePollConfigMatches(name, rc)
	elapsed := h.remoteClock().Sub(started)
	saved := false
	// Shutdown cancellation is not a new observation about the host.
	if h.ctx.Err() == nil && configured {
		var state session.RemotePollState
		state, saved = session.RecordRemotePollSaved(name, rc, elapsed, err)
		h.remoteSessionsMu.Lock()
		if h.remotePolls == nil {
			h.remotePolls = make(map[string]session.RemotePollState)
		}
		h.remotePolls[name] = state
		h.remoteSessionsMu.Unlock()
	}
	h.remoteSessionsMu.Lock()
	if h.ctx.Err() == nil && configured {
		h.recordRemotePollBackoffLocked(name, elapsed, err, saved)
	}
	delete(h.remotePollActive, name)
	delete(h.remotePollStarted, name)
	h.remoteSessionsMu.Unlock()
}

// remotePollUnavailable reports whether name's rows are not live: the startup
// snapshot, or a failed poll. A poll that timed out while the link answers is
// not that (remotePollSlowLinkUp): its rows render as last good, dimmed.
func (h *Home) remotePollUnavailable(name string) bool {
	linkUp := h.remoteLinkUp(name)
	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	return h.remotePollUnavailableLocked(name, linkUp)
}

// remotePollUnavailableLocked is remotePollUnavailable with the link state
// already read. Caller holds remoteSessionsMu.
func (h *Home) remotePollUnavailableLocked(name string, linkUp bool) bool {
	if linkUp && h.remotePollTimedOutLocked(name) {
		return false
	}
	state, known := h.remotePolls[name]
	return h.remoteFromCache[name] || (known && state.LastPollStatus != "ok")
}

// remoteRowStaleAge threshold (#2331): a poll that succeeds slowly (the
// remote's own status pass ran long under load) still returns a snapshot
// that is up to that long old by the time it renders, and remotePollUnavailable
// (above) says nothing about it — it only flags a poll that failed outright.
// remoteRowAge fills that gap using the same h.remoteFetchedAt stamp the
// on-disk startup cache already relies on for its own staleness check
// (remoteSessionsCacheMaxAge in remote_cache.go), just applied live instead
// of only at load time. remoteSessionsCacheSaveInterval (30s) is the
// shortest gap between two on-disk cache writes; a row is called stale once
// its in-memory fetch stamp is older than that same cadence, so the age
// marker appears no later than a healthy remote's own steady-state refresh
// rate would explain.
const remoteRowStaleAge = remoteSessionsCacheSaveInterval

// remoteRowAge reports how long ago name's rows last came from a live fetch
// (poll or push), and whether that is known at all — a remote polled since
// this process started always knows; one seeded purely from the on-disk
// startup cache reports its cached age via the same map (applyRemoteSessionsSnapshot
// sets remoteFetchedAt too), so a cold-start row and a slow-poll row render
// through the same "how old is this" path instead of two separate labels.
func (h *Home) remoteRowAge(name string) (time.Duration, bool) {
	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	return h.remoteRowAgeLocked(name)
}

// remoteRowAgeLocked is remoteRowAge for callers already holding
// remoteSessionsMu.
func (h *Home) remoteRowAgeLocked(name string) (time.Duration, bool) {
	fetched, known := h.remoteFetchedAt[name]
	if !known || fetched.IsZero() {
		return 0, false
	}
	return time.Since(fetched), true
}

// formatRemoteAge renders a stale-row age as "47s old" / "3m old", unlike
// humanizeSince (which floors anything under a minute to "just now" — wrong
// here, since remoteRowStaleAge itself is 30s, so every row this badge ever
// shows would otherwise read as "just now").
func formatRemoteAge(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
	return fmt.Sprintf("%dm", int(d/time.Minute))
}

// remoteRowStale reports whether name's rows are old enough to need the "·
// status Ns old" marker: known-stale-by-age, OR the poll itself is flagged
// unavailable/failed (remotePollUnavailable) but with no age on record yet
// (e.g. a remote configured this session that has never had a live fetch
// land — falls back to the plain "last known" wording callers already use).
func (h *Home) remoteRowStale(name string) (time.Duration, bool) {
	age, known := h.remoteRowAge(name)
	if h.remotePollSlowLinkUp(name) {
		// A timed-out poll with the link up: last good rows, dimmed.
		return age, true
	}
	if known && age >= remoteRowStaleAge {
		return age, true
	}
	return 0, false
}

func (h *Home) remotePollConfigMatches(name string, rc session.RemoteConfig) bool {
	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	current, exists := h.remotePollConfig[name]
	return h.remotePollConfig == nil || (exists && current.Host == rc.Host && current.GetProfile() == rc.GetProfile() && current.GetAgentDeckPath() == rc.GetAgentDeckPath())
}

// retryRemotePoll resets the selected host's persisted pause off the UI loop,
// then schedules its normal fetch with the complete configured host list so
// applying the result preserves the other hosts.
func (h *Home) retryRemotePoll(name string) tea.Cmd {
	return func() tea.Msg {
		config, err := session.LoadUserConfig()
		if err != nil {
			return remotePollRetryFailedMsg{err}
		}
		rc, exists := config.Remotes[name]
		if !exists {
			return remotePollRetryFailedMsg{fmt.Errorf("remote %q is no longer configured", name)}
		}
		if rc.Paused {
			return remotePollRetryFailedMsg{fmt.Errorf("remote %q is paused", name)}
		}
		h.remotePollMu.Lock()
		h.remoteSessionsMu.RLock()
		active := h.remotePollActive[name]
		h.remoteSessionsMu.RUnlock()
		if active {
			h.remotePollMu.Unlock()
			return remotePollRetryFailedMsg{fmt.Errorf("remote %q poll is already in progress", name)}
		}
		err = session.ResetRemotePoll(name)
		h.remotePollMu.Unlock()
		if err != nil {
			return remotePollRetryFailedMsg{err}
		}
		h.clearRemotePollBackoff(name)
		remotes := session.ActiveRemotes(config.Remotes)
		h.seedRemotePolls(remotes)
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

type remotePollRetryFailedMsg struct{ err error }
