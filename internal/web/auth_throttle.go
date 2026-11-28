package web

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/assistant"
)

// Failed owner-auth throttling (W-3). When an owner token is configured,
// a client (by remote IP) that presents a wrong credential authFailureLimit
// times within authFailureWindow gets 429 + Retry-After on every request
// that carries a credential until the window ends, the right token
// included, so the lockout is not an oracle. Requests without any
// credential and the assistant routes (their own 256-bit tokens) are not
// counted. X-Forwarded-For is not trusted: behind a local reverse proxy all
// clients share the proxy's address, which favours lockout over guessing.
const (
	authFailureLimit      = 20
	authFailureWindow     = time.Minute
	authFailureMaxClients = 4096
)

// authFailureOverflowKey collects failures once the table is full, so a
// flood of source addresses still ends up throttled instead of growing the
// map.
const authFailureOverflowKey = "overflow"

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
	st, ok := t.clients[key]
	if ok && now.Sub(st.start) >= authFailureWindow {
		ok = false
	}
	if !ok {
		if _, exists := t.clients[key]; !exists && len(t.clients) >= authFailureMaxClients {
			t.pruneLocked(now)
			if len(t.clients) >= authFailureMaxClients {
				key = authFailureOverflowKey
				if st, ok = t.clients[key]; ok && now.Sub(st.start) < authFailureWindow {
					st.count++
					return
				}
			}
		}
		t.clients[key] = &authFailureWindowState{start: now, count: 1}
		return
	}
	st.count++
}

func (t *authThrottle) pruneLocked(now time.Time) {
	for k, st := range t.clients {
		if now.Sub(st.start) >= authFailureWindow {
			delete(t.clients, k)
		}
	}
}

// lockedFor is how long r's client stays locked out. Once the table has
// overflowed, the shared overflow bucket applies too; the longer wins.
func (t *authThrottle) lockedFor(r *http.Request) time.Duration {
	d := t.retryAfter(clientIP(r))
	if o := t.retryAfter(authFailureOverflowKey); o > d {
		d = o
	}
	return d
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ownerCredentialStatus reports whether r presents any owner credential
// (bearer header, ?token= or the token cookie) and whether one matches.
func (s *Server) ownerCredentialStatus(r *http.Request) (presented, valid bool) {
	tok, ok := assistant.RequestBearerToken(r.Header)
	if !ok {
		return true, false // several Authorization headers: a refused credential
	}
	if tok != "" {
		presented = true
		valid = valid || secureEqual(tok, s.cfg.Token)
	}
	if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
		presented = true
		valid = valid || secureEqual(q, s.cfg.Token)
	}
	if len(r.CookiesNamed(tokenCookieName)) > 0 {
		presented = true
		valid = valid || s.hasValidTokenCookie(r)
	}
	return presented, valid
}

// throttleAuth applies the failed-auth lockout. It sits in front of
// tokenCookie, whose ?token= check would otherwise be a free oracle.
func (s *Server) throttleAuth(next http.Handler) http.Handler {
	if s.cfg.Token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if assistant.IsAssistantPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		presented, valid := s.ownerCredentialStatus(r)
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
		if !valid {
			s.authThrottle.fail(clientIP(r))
			// A stale cookie (the token was rotated) would otherwise be
			// resent by every app request and keep the browser locked out.
			if len(r.CookiesNamed(tokenCookieName)) > 0 {
				http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: deletes the cookie; flags match the one tokenCookie sets
					Name: tokenCookieName, Value: "", Path: "/", MaxAge: -1,
					HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: requestCameOverHTTPS(r),
				})
			}
		}
		next.ServeHTTP(w, r)
	})
}
