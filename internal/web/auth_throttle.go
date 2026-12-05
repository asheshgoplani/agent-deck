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

// Failed owner-auth throttling. With an owner token configured, a device
// that keeps presenting wrong owner credentials is locked. While it is
// locked, every request from it that carries an owner credential is
// refused with 429, the right token included: a lock that let the right
// token through would tell a guesser when it hit, so it would not slow
// guessing at all. Other devices are not affected.
//
// Every request that carries an owner credential goes through one
// decision (authThrottle.decide), in one critical section:
//
//  1. Is the device refused whatever it presents (its own lock, the
//     loopback lock, or the overflow lock for a device the table has no
//     room for)? Then it gets
//     the one refusal response, written by refuseAuth, before any
//     credential is compared and before any header depends on one. So a
//     refused right token and a refused wrong one get identical answers.
//  2. Otherwise the credentials are compared, and a failed attempt is
//     charged to its device (and, over loopback, to the shared loopback
//     budget) before the lock is released, so parallel requests cannot
//     slip past the limit.
//  3. A charged attempt is refused only when the device had to be charged
//     to the overflow window. Anything else goes on to the handlers, which
//     answer 401 for a wrong credential; only there, after the decision,
//     is a stale token cookie cleared.
//
// A device is the remote IP (IPv6 grouped by /64). For a loopback peer (a
// local proxy such as Tailscale Serve or Funnel) it is the last
// X-Forwarded-For entry, the one that proxy appended; earlier entries, and
// X-Forwarded-For from any other peer, are ignored.
//
// authFailureLimit failures in authFailureWindow lock a device for
// authLockBase; a device that locks again within authLockDecay of its last
// lock ending is locked twice as long, up to authLockMax. In the long run a
// guesser gets about 80 failed guesses an hour per device; a stale app of
// the owner's recovers on its own when its lock runs out.
//
// A request is charged one failure per distinct wrong credential, at most
// authFailureMaxCounted, in the order the server checks them (bearer,
// first ?token=, token cookies, further ?token= values). A request with
// more than authFailureMaxTokenCookies token cookies, or with several
// Authorization headers, is refused (401) without comparing anything.
//
// All failures over loopback (any 127/8 or ::1 peer, and a RemoteAddr that
// is not an address) also share one budget, locked like a device at
// authFailureProxyLimit per window: behind Funnel an attacker with an IPv6
// /48 has 65536 devices, and a forwarder that passes the client's
// X-Forwarded-For through hands out a fresh device for every guess. While
// the loopback budget is locked, every proxied loopback device that has not
// signed in recently is refused in step 1, the right token included, so the
// lock limits guessing; an attacker can hold it as long as the attack
// lasts. A device that signed in recently (the right token, and nothing
// wrong, within authKnownTTL; at most authKnownMax remembered, kept across
// restarts in Config.SignedInDevicesFile) is not refused by the loopback or
// the overflow lock, so someone else's flood does not lock out the owner's
// devices in use. Its first failed attempt forgets it. Direct loopback
// clients (this machine, no X-Forwarded-For: any 127/8 or ::1 address) are
// one device, held to its own lock but never to the loopback lock, so the
// owner can always sign in here. A new proxied device of the owner's waits
// until the attack stops. A shared lock starting is reported to the owner
// (log, TUI, /connect).
//
// The table holds at most maxClients devices. It never evicts a locked
// device, one remembered for back-off, or a live window at half its limit
// or more; the loopback and overflow windows live outside it. A device that
// cannot get an entry is charged to the overflow window; past
// authFailureOverflowLimit, every device without an entry that has not
// signed in recently is locked until
// the overflow lock ends or the table has room again (expired entries are
// dropped first).
//
// The throttle does not replace a long random token; a non-loopback bind
// requires one (CheckBindSecurity).
const (
	authFailureLimit           = 20
	authFailureProxyLimit      = 100
	authFailureOverflowLimit   = 20
	authFailureWindow          = time.Minute
	authLockBase               = time.Minute
	authLockMax                = 15 * time.Minute
	authLockDecay              = 15 * time.Minute
	authFailureMaxClients      = 4096
	authFailureMaxCounted      = 4
	authFailureMaxTokenCookies = 2
	authKnownMax               = 1024
	authKnownTTL               = 30 * 24 * time.Hour
	authKnownRefresh           = time.Hour // how stale a sign-in time may get before it is rewritten
)

// authWindow is one failure window, with the lock and back-off level of
// the device (or shared budget) it belongs to.
type authWindow struct {
	start       time.Time
	count       int
	lockedUntil time.Time
	level       int // locks in a row, each within authLockDecay of the last
}

type authThrottle struct {
	mu         sync.Mutex
	now        func() time.Time
	maxClients int
	clients    map[string]*authWindow
	loopback   authWindow // every failure over loopback
	overflow   authWindow // devices the table has no room for
	// known holds the devices that recently signed in (all credentials
	// right), by when; the loopback and overflow locks spare them.
	known map[string]time.Time
	// checked, when set (tests only), runs inside the critical section
	// between the refusal check and the charge.
	checked func()
	// compared, when set (tests only), runs for each owner-token compare.
	compared func()

	// Set inside the critical section, acted on after it (no I/O and no
	// callbacks under mu).
	knownChanged bool
	sharedLocked string // "loopback" or "overflow": a shared lock just began

	store        *signedInStore                     // nil: the signed-in list is not kept
	onSharedLock func(kind string, until time.Time) // nil: not reported
}

func newAuthThrottle() *authThrottle {
	return &authThrottle{now: time.Now, maxClients: authFailureMaxClients, clients: map[string]*authWindow{}, known: map[string]time.Time{}}
}

// authClient is the device a request is charged to.
type authClient struct {
	key      string
	loopback bool // charged to the shared loopback budget too
	direct   bool // this machine (loopback, no X-Forwarded-For): spared by the loopback lock
}

// decide is the one decision for a request from c that carries owner
// credentials. judge compares them and returns the number of failures to
// charge (0: none wrong); it runs only when c is not refused outright. It
// returns how long the request is refused, or 0 to let it through.
func (t *authThrottle) decide(c authClient, judge func() int) time.Duration {
	t.mu.Lock()
	d := t.decideLocked(c, judge)
	save, shared := t.knownChanged && t.store != nil, t.sharedLocked
	t.knownChanged, t.sharedLocked = false, ""
	var until time.Time
	switch shared {
	case "loopback":
		until = t.loopback.lockedUntil
	case "overflow":
		until = t.overflow.lockedUntil
	}
	t.mu.Unlock()
	if save {
		t.saveKnown()
	}
	if shared != "" && t.onSharedLock != nil {
		t.onSharedLock(shared, until)
	}
	return d
}

func (t *authThrottle) decideLocked(c authClient, judge func() int) time.Duration {
	now := t.now()
	if d := t.refusedLocked(c, now); d > 0 {
		return d
	}
	if t.checked != nil {
		t.checked()
	}
	n := min(judge(), authFailureMaxCounted)
	if n <= 0 {
		t.rememberLocked(c.key, now)
		return 0
	}
	if _, ok := t.known[c.key]; ok {
		// A signed-in device that fails is no longer spared: a stale app
		// is failing anyway, and a spoofed key gets one guess.
		delete(t.known, c.key)
		t.knownChanged = true
	}
	return t.chargeLocked(c, n, now)
}

// saveKnown writes the signed-in list. Writes are serialized, and each
// writes the list as it is when it runs, so the file never goes back to an
// older list.
func (t *authThrottle) saveKnown() {
	t.store.mu.Lock()
	defer t.store.mu.Unlock()
	t.mu.Lock()
	snap := make(map[string]time.Time, len(t.known))
	for k, at := range t.known {
		snap[k] = at
	}
	t.mu.Unlock()
	t.store.save(snap)
}

// sharedLockedFor reports how long the loopback or overflow lock still
// runs (0: neither is on), for the owner's notices.
func (t *authThrottle) sharedLockedFor() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	return max(t.loopback.lockedUntil.Sub(now), t.overflow.lockedUntil.Sub(now), 0)
}

// rememberLocked records that key signed in, dropping the oldest
// remembered device when there are authKnownMax.
func (t *authThrottle) rememberLocked(key string, now time.Time) {
	at, ok := t.known[key]
	if ok && now.Sub(at) < authKnownRefresh {
		return
	}
	t.knownChanged = true
	if !ok && len(t.known) >= authKnownMax {
		var oldestKey string
		var oldest time.Time
		for k, at := range t.known {
			if oldestKey == "" || at.Before(oldest) {
				oldestKey, oldest = k, at
			}
		}
		delete(t.known, oldestKey)
	}
	t.known[key] = now
}

// knownLocked reports whether key signed in within authKnownTTL.
func (t *authThrottle) knownLocked(key string, now time.Time) bool {
	at, ok := t.known[key]
	return ok && now.Sub(at) < authKnownTTL
}

// refusedLocked reports how long c is refused whatever it presents.
func (t *authThrottle) refusedLocked(c authClient, now time.Time) time.Duration {
	st, hasEntry := t.clients[c.key]
	if hasEntry {
		if left := st.lockedUntil.Sub(now); left > 0 {
			return left
		}
	}
	if t.knownLocked(c.key, now) {
		return 0
	}
	var d time.Duration
	if c.loopback && !c.direct {
		d = max(t.loopback.lockedUntil.Sub(now), 0)
	}
	if left := t.overflow.lockedUntil.Sub(now); left > 0 && !hasEntry && t.fullLocked(now) {
		d = max(d, left)
	}
	return d
}

// chargeLocked charges n failures from c and returns how long this failed
// attempt is refused (0: answer it normally).
func (t *authThrottle) chargeLocked(c authClient, n int, now time.Time) time.Duration {
	if c.loopback && charge(&t.loopback, n, authFailureProxyLimit, now) {
		t.sharedLocked = "loopback"
	}
	st := t.entryLocked(c.key, now)
	if st == nil {
		of := &t.overflow
		if charge(of, n, authFailureOverflowLimit, now) {
			t.sharedLocked = "overflow"
		}
		return max(of.lockedUntil.Sub(now), of.start.Add(authFailureWindow).Sub(now))
	}
	charge(st, n, authFailureLimit, now)
	return 0
}

// charge adds n failures to w, locking it at limit, and reports whether
// it locked it. A window that is already locked keeps its lock (failures
// from devices it spares still count).
func charge(w *authWindow, n, limit int, now time.Time) bool {
	roll(w, now)
	w.count += n
	if w.count >= limit && !now.Before(w.lockedUntil) {
		lock(w, now)
		return true
	}
	return false
}

// roll opens a new window when w's has run out.
func roll(w *authWindow, now time.Time) {
	if now.Sub(w.start) >= authFailureWindow {
		w.start, w.count = now, 0
	}
}

// lock locks w, twice as long as last time when its last lock ended
// within authLockDecay, and opens a fresh window.
func lock(w *authWindow, now time.Time) {
	if w.level > 0 && now.Sub(w.lockedUntil) < authLockDecay {
		w.level++
	} else {
		w.level = 1
	}
	d := authLockBase
	for i := 1; i < w.level && d < authLockMax; i++ {
		d *= 2
	}
	w.lockedUntil = now.Add(min(d, authLockMax))
	w.start, w.count = now, 0
}

// entryLocked returns key's live window, making room for a new entry when
// the table is full. It returns nil when nothing may be dropped.
func (t *authThrottle) entryLocked(key string, now time.Time) *authWindow {
	if st, ok := t.clients[key]; ok {
		roll(st, now)
		return st
	}
	if len(t.clients) >= t.maxClients {
		t.pruneLocked(now)
	}
	if len(t.clients) >= t.maxClients && !t.evictLocked(now) {
		return nil
	}
	st := &authWindow{start: now}
	t.clients[key] = st
	return st
}

// fullLocked reports whether the table is full of entries that must stay,
// after dropping expired ones.
func (t *authThrottle) fullLocked(now time.Time) bool {
	if len(t.clients) < t.maxClients {
		return false
	}
	t.pruneLocked(now)
	if len(t.clients) < t.maxClients {
		return false
	}
	for _, st := range t.clients {
		if !keep(st, now) {
			return false
		}
	}
	return true
}

// keep reports whether st must not be evicted: locked, remembered for
// back-off, or a live window at half its limit or more.
func keep(st *authWindow, now time.Time) bool {
	if now.Before(st.lockedUntil) || (st.level > 0 && now.Sub(st.lockedUntil) < authLockDecay) {
		return true
	}
	return now.Sub(st.start) < authFailureWindow && 2*st.count >= authFailureLimit
}

// pruneLocked drops expired windows that need not be remembered.
func (t *authThrottle) pruneLocked(now time.Time) {
	for k, st := range t.clients {
		if now.Sub(st.start) >= authFailureWindow && !keep(st, now) {
			delete(t.clients, k)
		}
	}
}

// evictLocked drops the oldest entry that may go, reporting false when
// none may.
func (t *authThrottle) evictLocked(now time.Time) bool {
	var oldestKey string
	var oldest time.Time
	for k, st := range t.clients {
		if !keep(st, now) && (oldestKey == "" || st.start.Before(oldest)) {
			oldestKey, oldest = k, st.start
		}
	}
	if oldestKey == "" {
		return false
	}
	delete(t.clients, oldestKey)
	return true
}

// clientKey is the device r is charged to.
func clientKey(r *http.Request) authClient {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		// Not an address (no real listener produces one): it cannot be
		// placed, so it is charged to the loopback budget.
		return authClient{key: "?" + host, loopback: true}
	}
	addr = addr.Unmap()
	if !addr.IsLoopback() {
		return authClient{key: ipKey(addr)}
	}
	vals := r.Header.Values("X-Forwarded-For")
	if len(vals) == 0 {
		// This machine. All loopback addresses are one device, so binding
		// 127/8 aliases gives no fresh devices.
		return authClient{key: "local", loopback: true, direct: true}
	}
	if fwd, ok := parseForwarded(vals[len(vals)-1]); ok {
		return authClient{key: "fwd|" + ipKey(fwd), loopback: true}
	}
	// A malformed last entry: one device for all of them, apart from
	// direct loopback clients.
	return authClient{key: "fwd|?", loopback: true}
}

// parseForwarded parses the last entry of one X-Forwarded-For value.
func parseForwarded(v string) (netip.Addr, bool) {
	if i := strings.LastIndexByte(v, ','); i >= 0 {
		v = v[i+1:]
	}
	v = strings.TrimSpace(v)
	if ap, err := netip.ParseAddrPort(v); err == nil {
		return ap.Addr(), true
	}
	addr, err := netip.ParseAddr(strings.Trim(v, "[]"))
	return addr, err == nil
}

// ipKey is addr as a device key, IPv6 reduced to its /64.
func ipKey(addr netip.Addr) string {
	addr = addr.Unmap()
	if addr.Is6() {
		if p, err := addr.WithZone("").Prefix(64); err == nil {
			return p.String()
		}
	}
	return addr.String()
}

// ownerCredentials are the owner credentials a request carries, gathered
// without comparing any of them.
type ownerCredentials struct {
	bearer  string   // the one Authorization header's token
	headers []string // several Authorization headers: all refused
	queries []string // ?token= values, the first one first
	cookies []string // token cookie values
}

func (c *ownerCredentials) any() bool {
	return c.bearer != "" || len(c.headers) > 0 || len(c.queries) > 0 || len(c.cookies) > 0
}

// refusedUnchecked reports a request refused without comparing anything:
// several Authorization headers, or more token cookies than a browser
// holds (thousands would each be a guess the cookie check answers).
func (c *ownerCredentials) refusedUnchecked() bool {
	return len(c.headers) > 0 || len(c.cookies) > authFailureMaxTokenCookies
}

// gatherOwnerCredentials collects the owner credentials r carries. On the
// assistant routes the bearer is an assistant token, never an owner one.
func gatherOwnerCredentials(r *http.Request) ownerCredentials {
	var c ownerCredentials
	if !assistant.IsAssistantPath(r.URL.Path) {
		if tok, ok := assistant.RequestBearerToken(r.Header); ok {
			c.bearer = tok
		} else {
			c.headers = r.Header.Values("Authorization")
		}
	}
	for _, v := range r.URL.Query()["token"] {
		if v = strings.TrimSpace(v); v != "" {
			c.queries = append(c.queries, v)
		}
	}
	for _, ck := range r.CookiesNamed(tokenCookieName) {
		c.cookies = append(c.cookies, ck.Value)
	}
	return c
}

// authVerdict is what judging a request's credentials found.
type authVerdict struct {
	failures    int  // distinct wrong credentials, at most authFailureMaxCounted
	staleCookie bool // token cookies were sent, none right, and no right ?token=
}

// judgeOwnerCredentials compares c with the owner token, in the order the
// server checks them. Every slot is judged on its own: a right token in
// one slot does not hide a guess in another.
func (s *Server) judgeOwnerCredentials(c ownerCredentials) authVerdict {
	right := func(v string) bool {
		if s.authThrottle.compared != nil {
			s.authThrottle.compared()
		}
		return secureEqual(v, s.cfg.Token)
	}
	var v authVerdict
	var seen []string
	wrong := func(val string) {
		for _, w := range seen {
			if w == val {
				return
			}
		}
		if len(seen) < authFailureMaxCounted {
			seen = append(seen, val)
		}
	}
	if c.refusedUnchecked() {
		for _, h := range c.headers {
			wrong(h)
		}
		if len(c.cookies) > authFailureMaxTokenCookies {
			wrong("\x00too many token cookies")
		}
		return authVerdict{failures: len(seen)}
	}
	if c.bearer != "" && !right(c.bearer) {
		wrong(c.bearer)
	}
	queryRight := len(c.queries) > 0 && right(c.queries[0])
	if len(c.queries) > 0 && !queryRight {
		wrong(c.queries[0])
	}
	cookieRight := false
	for _, ck := range c.cookies {
		if right(ck) {
			cookieRight = true
		} else {
			wrong(ck)
		}
	}
	// Further ?token= values are never checked by the server; compare a
	// bounded number of them, however many the request repeats.
	for i, q := range c.queries[min(1, len(c.queries)):] {
		if len(seen) == authFailureMaxCounted || i == authFailureMaxCounted {
			break
		}
		if !right(q) {
			wrong(q)
		}
	}
	v.failures = len(seen)
	v.staleCookie = len(c.cookies) > 0 && !cookieRight && !queryRight
	return v
}

// throttleAuth applies the failed-auth lock. It sits in front of
// tokenCookie, whose ?token= check would otherwise be an unthrottled oracle.
func (s *Server) throttleAuth(next http.Handler) http.Handler {
	if s.cfg.Token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		creds := gatherOwnerCredentials(r)
		if !creds.any() {
			next.ServeHTTP(w, r)
			return
		}
		var v authVerdict
		if d := s.authThrottle.decide(clientKey(r), func() int {
			v = s.judgeOwnerCredentials(creds)
			return v.failures
		}); d > 0 {
			refuseAuth(w, d)
			return
		}
		// Past the decision: nothing below runs for a refused request.
		if creds.refusedUnchecked() {
			writeAPIError(w, http.StatusUnauthorized, ErrCodeUnauthorized, "unauthorized")
			return
		}
		if v.staleCookie {
			// A stale cookie (the token was rotated) would otherwise be
			// resent and fail on every request.
			http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: deletes the cookie; flags match the one tokenCookie sets
				Name: tokenCookieName, Value: "", Path: "/", MaxAge: -1,
				HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: requestCameOverHTTPS(r),
			})
		}
		next.ServeHTTP(w, r)
	})
}

// refuseAuth writes the one refusal response. It depends only on d, never
// on the credentials the request carried.
func refuseAuth(w http.ResponseWriter, d time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int((d+time.Second-1)/time.Second)))
	writeAPIError(w, http.StatusTooManyRequests, ErrCodeRateLimited, "too many failed sign-in attempts; retry later")
}
