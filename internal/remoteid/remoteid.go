// Package remoteid holds the one check for a session ID another machine
// sent. It has no imports so that every package that reads remote answers
// (session, triggers, ...) can share it without an import cycle.
package remoteid

// MaxLen bounds an accepted remote session ID.
const MaxLen = 128

// ValidSessionID reports whether id, exactly as the remote sent it, has the
// shape of an agent-deck or tool session ID: 1 to MaxLen of [A-Za-z0-9._:-].
// Anything else (a control character, an invisible one, a space) is
// refused, not cleaned: a cleaned ID could name a different session.
func ValidSessionID(id string) bool {
	if id == "" || len(id) > MaxLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}
