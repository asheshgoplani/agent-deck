package web

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/assistant"
)

// Failed owner-auth throttling (W-3). When an owner token is configured,
// a client that presents a wrong owner credential authFailureLimit times
// within authFailureWindow gets 429 + Retry-After on every request that
// carries an owner credential until the window ends, the right token
// included, so the lockout is not an oracle. Requests without any
// credential are not counted. On the assistant routes the bearer header
// carries an assistant token (256 bits, checked by the assistant handler),
// so only an owner ?token= or token cookie counts there.
//
// A client is its remote IP; IPv6 addresses are grouped by /64, the
// smallest block one host is usually given. X-Forwarded-For is not
// trusted: behind a local reverse proxy all clients share the proxy's
// address, which favours lockout over guessing.
//
// Memory is bounded at authFailureMaxClients entries. When the table is
// full the entry whose window started first is evicted, so a flood from
// many addresses never locks out a client that has not failed. The
// throttle is defence in depth: a non-loopback bind also requires a long
// random owner token (CheckBindSecurity).
const (
	authFailureLimit      = 20
	authFailureWindow     = time.Minute
	authFailureMaxClients = 4096
)

type authFailureWindowState struct {
	start time.Time
	count int
}

type authThrottle struct {
	mu      sync.Mutex
	clients map[string]*authFailureWindowState
	now     func() time.Time
}

func newAuthThrottle() *authThrottle {
	return &authThrottle{clients: map[string]*authFailureWindowState{}, now: time.Now}
}

// retryAfter reports how long key stays locked out (0 when it is not).
func (t *authThrottle) retryAfter(key string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	st, ok := t.clients[key]
	if !ok {
		return 0
	}
	left := st.start.Add(authFailureWindow).Sub(t.now())
	if left <= 0 {
		delete(t.clients, key)
		return 0
	}
	if st.count < authFailureLimit {
		return 0
	}
	return left
}

// fail records one failed attempt for key.
func (t *authThrottle) fail(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if st, ok := t.clients[key]; ok && now.Sub(st.start) < authFailureWindow {
		st.count++
		return
	}
	if _, exists := t.clients[key]; !exists && len(t.clients) >= authFailureMaxClients {
		t.pruneLocked(now)
		if len(t.clients) >= authFailureMaxClients {
			t.evictOldestLocked()
		}
	}
	t.clients[key] = &authFailureWindowState{start: now, count: 1}
}

func (t *authThrottle) pruneLocked(now time.Time) {
	for k, st := range t.clients {
		if now.Sub(st.start) >= authFailureWindow {
			delete(t.clients, k)
		}
	}
}

func (t *authThrottle) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	for k, st := range t.clients {
		if oldestKey == "" || st.start.Before(oldest) {
			oldestKey, oldest = k, st.start
		}
	}
	delete(t.clients, oldestKey)
}

// lockedFor is how long r's client stays locked out.
func (t *authThrottle) lockedFor(r *http.Request) time.Duration {
	return t.retryAfter(clientKey(r))
}

// clientKey is the throttle key for r: its remote IP, with IPv6 addresses
// reduced to their /64.
func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	addr = addr.Unmap()
	if addr.Is6() {
		if p, err := addr.WithZone("").Prefix(64); err == nil {
			return p.String()
		}
	}
	return addr.String()
}

// ownerCredentialStatus reports whether r presents any owner credential
// (bearer header when withBearer, ?token= or the token cookie), whether any
// presented one is wrong, and whether a presented cookie is wrong. Each slot
// (and each token cookie) is judged on its own: a right token in one slot
// must not hide a guess in another, or a client holding nothing but a guess
// list could not be told apart from one holding the token, and the guess
// slot would be unthrottled.
func (s *Server) ownerCredentialStatus(r *http.Request, withBearer bool) (presented, wrong, wrongCookie bool) {
	if withBearer {
		tok, ok := assistant.RequestBearerToken(r.Header)
		if !ok {
			return true, true, false // several Authorization headers: a refused credential
		}
		if tok != "" {
			presented = true
			wrong = wrong || !secureEqual(tok, s.cfg.Token)
		}
	}
	if q := r.URL.Query()["token"]; len(q) > 0 {
		for _, v := range q {
			if v = strings.TrimSpace(v); v != "" {
				presented = true
				wrong = wrong || !secureEqual(v, s.cfg.Token)
			}
		}
	}
	for _, c := range r.CookiesNamed(tokenCookieName) {
		presented = true
		if !secureEqual(c.Value, s.cfg.Token) {
			wrong, wrongCookie = true, true
		}
	}
	return presented, wrong, wrongCookie
}

// throttleAuth applies the failed-auth lockout. It sits in front of
// tokenCookie, whose ?token= check would otherwise be a free oracle.
func (s *Server) throttleAuth(next http.Handler) http.Handler {
	if s.cfg.Token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The assistant routes' bearer is an assistant token, not an owner
		// credential; an owner ?token= or cookie there still counts.
		presented, wrong, wrongCookie := s.ownerCredentialStatus(r, !assistant.IsAssistantPath(r.URL.Path))
		if !presented {
			next.ServeHTTP(w, r)
			return
		}
		if d := s.authThrottle.lockedFor(r); d > 0 {
			secs := int((d + time.Second - 1) / time.Second)
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			writeAPIError(w, http.StatusTooManyRequests, ErrCodeRateLimited, "too many failed sign-in attempts; retry later")
			return
		}
		if wrong {
			s.authThrottle.fail(clientKey(r))
			// A stale cookie (the token was rotated) would otherwise be
			// resent by every app request and keep the browser locked out.
			// A right cookie is kept: the wrong credential was elsewhere.
			if wrongCookie && !s.hasValidTokenCookie(r) {
				http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: deletes the cookie; flags match the one tokenCookie sets
					Name: tokenCookieName, Value: "", Path: "/", MaxAge: -1,
					HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: requestCameOverHTTPS(r),
				})
			}
		}
		next.ServeHTTP(w, r)
	})
}
