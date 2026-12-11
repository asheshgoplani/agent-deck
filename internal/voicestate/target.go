package voicestate

import (
	"strings"
	"time"
)

// MatchesTarget reports whether this voice state targets the session row
// identified by id, profile, and remote ("" for a local row, remote host name
// for a remote row). Matching follows the TUI voice badge rules
// (internal/ui/voice_badge.go), with case-insensitive remote-name matching:
//   - nil, inactive, off, or missing target.sessionId never matches;
//   - matching is by session id only, never by title;
//   - a local row (remote == "") matches only when target.remote == "" and
//     target.profile is empty or equals profile (defaultProfile when empty);
//   - a remote row (remote != "") matches only when target.remote != "" and
//     equals remote case-insensitively.
func (s *State) MatchesTarget(id, profile, remote, defaultProfile string) bool {
	if s == nil || !s.On || id == "" || s.Target.SessionID == "" || s.Badge(time.Time{}).Full == "" {
		return false
	}
	if id != s.Target.SessionID {
		return false
	}
	rowRemote := strings.TrimSpace(remote)
	targetRemote := strings.TrimSpace(s.Target.Remote)
	if rowRemote == "" {
		if targetRemote != "" {
			return false
		}
		if s.Target.Profile == "" {
			return true
		}
		mine := profile
		if mine == "" {
			mine = defaultProfile
		}
		return s.Target.Profile == mine
	}
	return targetRemote != "" && strings.EqualFold(rowRemote, targetRemote)
}
