package web

import (
	"fmt"
	"net"
	"strings"
)

// CheckBindSecurity refuses an unauthenticated bind to a non-loopback address.
//
// Authentication is opt-in (an empty token authorizes every request), so a
// non-loopback bind with no token turns the box into an unauthenticated
// remote-code-execution surface (terminal-bridge keystroke injection +
// POST /api/sessions). When that combination is detected and the operator has
// not explicitly acknowledged it via insecureBind, this returns an actionable
// error so the server refuses to start. See /tmp/sec-web-REPORT.md finding #1.
//
// A token on a non-loopback bind must also pass ExposedTokenStrong (W-3):
// anyone on the network can guess at it. --insecure-bind overrides only the
// first rule, as its help says: it allows a bind with no token, never a
// weak one.
func CheckBindSecurity(listenAddr, token string, insecureBind bool) error {
	if insecureBind && token == "" {
		return nil
	}
	loopback, err := bindIsLoopback(listenAddr)
	if err != nil {
		if token != "" && ExposedTokenStrong(token) {
			return nil
		}
		return fmt.Errorf("invalid --listen address %q: %w", listenAddr, err)
	}
	if loopback {
		return nil
	}
	if token != "" {
		if ExposedTokenStrong(token) {
			return nil
		}
		return fmt.Errorf(
			"refusing to bind %q with a weak auth token: a token reachable from the network needs at least "+
				"%d characters with at least %d different characters (about 128 bits when random).\n"+
				"  Generate one:  (umask 077; openssl rand -hex 32 > ~/.config/agent-deck/web-token)\n"+
				"  and start with: --token-file ~/.config/agent-deck/web-token",
			listenAddr, MinExposedTokenLength, minExposedTokenDistinct,
		)
	}
	return fmt.Errorf(
		"refusing to bind %q without an auth token: this exposes an unauthenticated "+
			"remote-code-execution surface (terminal bridge + session-create API) to the network.\n"+
			"  Fix one of:\n"+
			"    - bind loopback only:  --listen 127.0.0.1:8420  (default)\n"+
			"    - set an auth token:   --token <secret> or --token-file <path>\n"+
			"    - override (unsafe):   --insecure-bind",
		listenAddr,
	)
}

// MinExposedTokenLength is the shortest owner token accepted on a
// non-loopback bind: 32 hex characters carry 128 random bits.
const MinExposedTokenLength = 32

// minExposedTokenDistinct rejects long but repetitive tokens ("aaaa...").
// A random hex string of 32 characters practically always has more.
const minExposedTokenDistinct = 8

// ExposedTokenStrong is the simple strength rule for a token reachable from
// the network: at least MinExposedTokenLength characters, of which at least
// minExposedTokenDistinct are different. It cannot prove randomness; it
// refuses the obviously guessable ("secret", a word, a short PIN).
func ExposedTokenStrong(token string) bool {
	if len(token) < MinExposedTokenLength {
		return false
	}
	seen := map[rune]struct{}{}
	for _, r := range token {
		seen[r] = struct{}{}
	}
	return len(seen) >= minExposedTokenDistinct
}

// IsLoopbackBind reports whether listenAddr binds a loopback interface only
// (127.0.0.0/8, ::1 or "localhost"). An empty host or a hostname it cannot
// classify is not loopback.
func IsLoopbackBind(listenAddr string) (bool, error) {
	return bindIsLoopback(listenAddr)
}

// bindIsLoopback reports whether listenAddr binds to a loopback interface only.
// An empty host (e.g. ":9000") means all interfaces and is NOT loopback.
func bindIsLoopback(listenAddr string) (bool, error) {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return false, err
	}
	host = strings.TrimSpace(host)
	if host == "" {
		// ":9000" / "0.0.0.0:..." style — binds every interface.
		return false, nil
	}
	if strings.EqualFold(host, "localhost") {
		return true, nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		// A non-localhost hostname we can't classify; treat as non-loopback
		// (fail safe — refuse rather than assume it's local).
		return false, nil
	}
	return ip.IsLoopback(), nil
}

// checkBindSecurity is the server-bound wrapper around CheckBindSecurity used
// as a defense-in-depth gate at Start() time.
func (s *Server) checkBindSecurity() error {
	return CheckBindSecurity(s.cfg.ListenAddr, s.cfg.Token, s.cfg.InsecureBind)
}
