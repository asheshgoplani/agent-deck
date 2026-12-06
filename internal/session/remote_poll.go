package session

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// RemotePollState describes the last session-list poll. Identity prevents a
// renamed or reconfigured remote from inheriting another host's auth block.
type RemotePollState struct {
	Host           string    `json:"host"`
	Profile        string    `json:"profile"`
	AgentDeckPath  string    `json:"agent_deck_path"`
	LastPollMS     *int64    `json:"last_poll_ms"`
	LastPollStatus string    `json:"last_poll_status"`
	LastPollError  string    `json:"last_poll_error"`
	CheckedAt      time.Time `json:"checked_at"`
	// Unreachable is set when the last poll never reached the host's sshd
	// (connect timed out, refused, no route, name not resolved): the host
	// is offline, not slow. A poll whose remote command ran past its
	// deadline is a timeout without it.
	Unreachable bool `json:"unreachable,omitempty"`
	// LastOKAt is when a poll of this host (same identity) last succeeded;
	// zero when none has. It survives failed polls, so an offline host can
	// say when it was last seen.
	LastOKAt time.Time `json:"last_ok_at,omitempty"`
}

func (s RemotePollState) Matches(rc RemoteConfig) bool {
	return s.Host == rc.Host && s.Profile == rc.GetProfile() && s.AgentDeckPath == rc.GetAgentDeckPath()
}

// RemoteAuthRetryBackoff bounds how long a cached auth failure keeps a remote
// out of automatic polling. A single transient SSH auth failure -- most often
// the desktop ssh-agent/GCR keyring not having loaded its key yet when the
// notifier starts at session login -- used to pause that remote until a human
// ran `agent-deck remote list --retry`; because the observation is persisted,
// even a daemon/TUI restart re-hydrated the same block. The hold is now
// time-bounded: once the observation is older than this window the next poll
// is attempted, so the remote self-heals when the environment recovers
// (keyring unlocked, agent restarted, network back). A host whose credentials
// are genuinely broken simply re-fails once per window instead of being polled
// on every tick.
const RemoteAuthRetryBackoff = 2 * time.Minute

// AuthBlocked reports whether this observation should still suppress the next
// automatic poll. Only an auth failure observed within RemoteAuthRetryBackoff
// holds; an older one is re-attemptable. A zero CheckedAt (a freshly seeded
// state) never holds, and neither does a future CheckedAt -- a backward wall
// clock adjustment must not extend the hold past the backoff window.
func (s RemotePollState) AuthBlocked(now time.Time) bool {
	if s.LastPollStatus != "auth_failed" || s.CheckedAt.IsZero() {
		return false
	}
	age := now.Sub(s.CheckedAt)
	if age < 0 {
		return false
	}
	return age < RemoteAuthRetryBackoff
}

// LoadRemotePolls reads locally cached observations without contacting SSH.
// Writers replace the cache atomically, so readers need not wait on the writer
// mutex or its cross-process claim lock.
func LoadRemotePolls() map[string]RemotePollState {
	polls := loadRemoteVersionCache().Polls
	if polls == nil {
		return map[string]RemotePollState{}
	}
	return polls
}

// RecordRemotePoll stores a safe reason, never raw SSH stderr. Cache writes use
// the existing cross-process lock and atomic replacement of the version cache.
func RecordRemotePoll(name string, rc RemoteConfig, elapsed time.Duration, err error) RemotePollState {
	state, _ := RecordRemotePollSaved(name, rc, elapsed, err)
	return state
}

// RecordRemotePollSaved is RecordRemotePoll that also reports whether the
// observation reached the cache. A caller holding state derived from the
// record can then tell an explicit reset (the saved record is gone) from a
// write that never landed.
func RecordRemotePollSaved(name string, rc RemoteConfig, elapsed time.Duration, err error) (RemotePollState, bool) {
	ms := max(int64(0), elapsed.Milliseconds())
	status, reason := remotePollError(err)
	now := time.Now()
	state := RemotePollState{Host: rc.Host, Profile: rc.GetProfile(), AgentDeckPath: rc.GetAgentDeckPath(), LastPollMS: &ms, LastPollStatus: status, LastPollError: reason, CheckedAt: now, Unreachable: remotePollUnreachable(err)}
	if err == nil {
		state.LastOKAt = now
	}
	saveErr := updateRemoteVersionCache(func(cache *remoteVersionCache) {
		if cache.Polls == nil {
			cache.Polls = map[string]RemotePollState{}
		}
		// A failed poll keeps the identity's last success, so an offline
		// host can still say when it was last seen.
		if prev, ok := cache.Polls[name]; ok && err != nil && prev.Matches(rc) {
			state.LastOKAt = prev.LastOKAt
		}
		cache.Polls[name] = state
	})
	if saveErr != nil {
		logging.ForComponent(logging.CompSession).Warn("remote_poll_cache_write_failed", slog.String("remote", name), slog.String("error", saveErr.Error()))
	}
	return state, saveErr == nil
}

// ResetRemotePoll explicitly releases an authentication block for a new attempt.
func ResetRemotePoll(name string) error {
	return updateRemoteVersionCache(func(cache *remoteVersionCache) { delete(cache.Polls, name) })
}

// remotePollUnreachable reports whether err carries ssh's own report that
// the dial failed: a line beginning "ssh: connect to host ..." (timed out,
// refused, no route, network unreachable, host down) or "ssh: Could not
// resolve hostname". Only lines ssh itself prints start with "ssh: "; the
// remote command's own stderr ("Connection refused" from a tmux socket, a
// reset mid-command) never marks the host offline.
func remotePollUnreachable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	for _, line := range strings.Split(strings.ToLower(err.Error()), "\n") {
		line = strings.TrimSpace(line)
		// run() prefixes the first line with its own wrap text.
		if i := strings.LastIndex(line, ": ssh: "); i >= 0 {
			line = line[i+2:]
		}
		if strings.HasPrefix(line, "ssh: could not resolve hostname ") {
			return true
		}
		if !strings.HasPrefix(line, "ssh: connect to host ") {
			continue
		}
		for _, cause := range []string{"timed out", "connection refused", "no route to host", "network is unreachable", "host is down"} {
			if strings.HasSuffix(line, cause) {
				return true
			}
		}
	}
	return false
}

func remotePollError(err error) (string, string) {
	if err == nil {
		return "ok", ""
	}
	if errors.Is(err, context.Canceled) {
		return "unknown", "poll canceled"
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "permission denied ("), strings.Contains(message, "authentication failed"), strings.Contains(message, "tailscale ssh requires"), strings.Contains(message, "reauthentication"), strings.Contains(message, "authenticate to continue"):
		return "auth_failed", "auth failed"
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(message, "timed out"), strings.Contains(message, "timeout"):
		return "timeout", "timeout"
	case strings.Contains(message, "connection refused"), strings.Contains(message, "no route to host"), strings.Contains(message, "network is unreachable"), strings.Contains(message, "could not resolve hostname"), strings.Contains(message, "host is down"):
		return "host_down", "host down"
	default:
		return "error", "poll failed"
	}
}
