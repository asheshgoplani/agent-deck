package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/assistant"
)

// Acceptance tests for the failed-auth throttle. Each TestThrottle_Tnn is
// test nn of THROTTLE-DESIGN.md (a past proof of concept or an invariant).

const tsProxy = "127.0.0.1:41000" // Tailscale Serve / Funnel: a loopback peer

// areq is one request to the server under test.
type areq struct {
	method  string
	path    string // default /api/menu
	remote  string // default 192.0.2.1:5000
	xff     string
	bearer  string
	headers []string // several Authorization headers
	queries []string // ?token= values
	cookies []string // agentdeck_token cookies
}

func newThrottleTestServer(t *testing.T) (*Server, *time.Time) {
	t.Helper()
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: strongTestToken, MenuData: &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}})
	now := time.Unix(1_700_000_000, 0)
	srv.authThrottle.now = func() time.Time { return now }
	return srv, &now
}

func do(srv *Server, q areq) *httptest.ResponseRecorder {
	if q.method == "" {
		q.method = http.MethodGet
	}
	if q.path == "" {
		q.path = "/api/menu"
	}
	path := q.path
	for i, v := range q.queries {
		sep := "&"
		if i == 0 && !strings.Contains(path, "?") {
			sep = "?"
		}
		path += sep + "token=" + v
	}
	var body *strings.Reader
	if q.method == http.MethodPost {
		body = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	} else {
		body = strings.NewReader("")
	}
	req := newLocalRequest(q.method, path, body)
	if q.method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = q.remote
	if req.RemoteAddr == "" {
		req.RemoteAddr = "192.0.2.1:5000"
	}
	if q.xff != "" {
		req.Header.Set("X-Forwarded-For", q.xff)
	}
	if q.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+q.bearer)
	}
	for _, h := range q.headers {
		req.Header.Add("Authorization", "Bearer "+h)
	}
	for _, c := range q.cookies {
		req.AddCookie(&http.Cookie{Name: tokenCookieName, Value: c})
	}
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

func wantCode(t *testing.T, rr *httptest.ResponseRecorder, want int, what string) {
	t.Helper()
	if rr.Code != want {
		t.Fatalf("%s = %d, want %d (body %q)", what, rr.Code, want, rr.Body.String())
	}
}

// wire is the whole response as it goes out: status line, every header
// (sorted), body.
func wire(rr *httptest.ResponseRecorder) string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%d\r\n", rr.Code)
	_ = rr.Header().Write(&b)
	b.WriteString("\r\n")
	b.Write(rr.Body.Bytes())
	return b.String()
}

func wantSame(t *testing.T, a, b *httptest.ResponseRecorder, what string) {
	t.Helper()
	if wa, wb := wire(a), wire(b); wa != wb {
		t.Fatalf("%s: responses differ\n--- right\n%s\n--- wrong\n%s", what, wa, wb)
	}
}

// lockDevice sends authFailureLimit wrong bearers from remote/xff.
func lockDevice(t *testing.T, srv *Server, remote, xff string) {
	t.Helper()
	for i := 0; i < authFailureLimit; i++ {
		do(srv, areq{remote: remote, xff: xff, bearer: fmt.Sprintf("lock-%d", i)})
	}
	wantCode(t, do(srv, areq{remote: remote, xff: xff, bearer: strongTestToken}), http.StatusTooManyRequests, "right token from the device just locked")
}

// remaining is how many single failures remote/xff can still make before
// it is refused (it uses them up).
func remaining(srv *Server, remote, xff string) int {
	for i := 0; i < 200; i++ {
		if do(srv, areq{remote: remote, xff: xff, bearer: fmt.Sprintf("probe-%d", i)}).Code == http.StatusTooManyRequests {
			return i
		}
	}
	return 200
}

// spendLoopback spends the shared loopback budget with one failure from
// each of authFailureProxyLimit new forwarded devices.
func spendLoopback(t *testing.T, srv *Server, tag int) {
	t.Helper()
	for i := 0; i < authFailureProxyLimit; i++ {
		wantCode(t, do(srv, areq{remote: tsProxy, xff: fmt.Sprintf("100.%d.%d.%d", 70+tag, i/250, i%250), bearer: "spend"}), http.StatusUnauthorized, "failure within the loopback budget")
	}
}

// fillTable fills a small table with devices that each made failures
// wrong attempts.
func fillTable(srv *Server, size, failures int) {
	srv.authThrottle.maxClients = size
	for d := 0; d < size; d++ {
		for i := 0; i < failures; i++ {
			do(srv, areq{remote: fmt.Sprintf("10.1.%d.%d:5000", d/250, d%250), bearer: fmt.Sprintf("fill-%d", i)})
		}
	}
}

// lockOverflow makes authFailureOverflowLimit failures from new devices
// while the table has no room for them.
func lockOverflow(t *testing.T, srv *Server) {
	t.Helper()
	for i := 0; i < authFailureOverflowLimit; i++ {
		wantCode(t, do(srv, areq{remote: fmt.Sprintf("10.9.%d.%d:5000", i/250, i%250), bearer: "of"}), http.StatusTooManyRequests, "new device on a full table")
	}
}

func TestThrottle_T01_ProxyLockoutSparesOtherDevices(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	for i := 0; i < 3*authFailureLimit; i++ {
		do(srv, areq{remote: tsProxy, xff: "100.64.0.5", bearer: "stale-token-from-old-phone"})
	}
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.0.5", bearer: strongTestToken}), http.StatusTooManyRequests, "device A")
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.0.6", bearer: strongTestToken}), http.StatusOK, "device B bearer")
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.0.6", cookies: []string{strongTestToken}}), http.StatusOK, "device B cookie")
	rr := do(srv, areq{path: "/", remote: tsProxy, xff: "100.64.0.6", queries: []string{strongTestToken}})
	wantCode(t, rr, http.StatusOK, "device B sign-in link")
	if !strings.Contains(rr.Header().Get("Set-Cookie"), tokenCookieName+"="+strongTestToken) {
		t.Fatalf("sign-in link did not issue the cookie: %q", rr.Header().Get("Set-Cookie"))
	}
	wantCode(t, do(srv, areq{remote: "127.0.0.1:50000", bearer: strongTestToken}), http.StatusOK, "direct loopback browser")
}

func TestThrottle_T02_LockRefusesRightToken(t *testing.T) {
	srv, now := newThrottleTestServer(t)
	for i := 0; i < authFailureLimit; i++ {
		wantCode(t, do(srv, areq{bearer: fmt.Sprintf("g%d", i)}), http.StatusUnauthorized, "guess")
	}
	rr := do(srv, areq{bearer: strongTestToken})
	wantCode(t, rr, http.StatusTooManyRequests, "right token after N wrong")
	if got := rr.Header().Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After = %q, want 60", got)
	}
	*now = now.Add(authLockBase - time.Second)
	wantCode(t, do(srv, areq{bearer: strongTestToken}), http.StatusTooManyRequests, "right token at lock-1s")
	*now = now.Add(2 * time.Second)
	wantCode(t, do(srv, areq{bearer: strongTestToken}), http.StatusOK, "right token at lock+1s")
}

func TestThrottle_T03_Backoff(t *testing.T) {
	srv, now := newThrottleTestServer(t)
	lockFor := func() string {
		for i := 0; i < authFailureLimit; i++ {
			do(srv, areq{bearer: fmt.Sprintf("b%d", i)})
		}
		return do(srv, areq{bearer: strongTestToken}).Header().Get("Retry-After")
	}
	for _, want := range []int{1, 2, 4, 8, 15, 15} {
		got := lockFor()
		if got != fmt.Sprint(want*60) {
			t.Fatalf("lock lasts %ss, want %d min", got, want)
		}
		*now = now.Add(time.Duration(want)*time.Minute + time.Second)
	}
	*now = now.Add(authLockDecay)
	if got := lockFor(); got != "60" {
		t.Fatalf("after 15 quiet minutes the lock lasts %ss, want 60", got)
	}
}

func TestThrottle_T04_ForgedXFFPrefixIgnored(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	lockDevice(t, srv, tsProxy, "203.0.113.9, 100.64.0.5")
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.0.5", bearer: strongTestToken}), http.StatusTooManyRequests, "100.64.0.5")
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "203.0.113.9", bearer: strongTestToken}), http.StatusOK, "forged prefix 203.0.113.9")
}

func TestThrottle_T05_RemoteXFFIgnored(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	for i := 0; i < authFailureLimit; i++ {
		do(srv, areq{remote: "192.0.2.7:5000", xff: fmt.Sprintf("100.64.3.%d", i), bearer: "g"})
	}
	wantCode(t, do(srv, areq{remote: "192.0.2.7:5000", xff: "100.64.3.200", bearer: strongTestToken}), http.StatusTooManyRequests, "remote peer rotating XFF")
}

// The owner's device in use (it signed in before) is not locked out by
// the spent loopback budget; a new device is refused, right token too.
func TestThrottle_T06_XFFRotationOverLoopback(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.99.0.2", bearer: strongTestToken}), http.StatusOK, "owner device signs in")
	spendLoopback(t, srv, 0)
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.99.0.1", bearer: "g"}), http.StatusTooManyRequests, "next guess, new XFF")
	// This machine (no XFF) is held to its own device lock only.
	wantCode(t, do(srv, areq{remote: tsProxy, bearer: "g"}), http.StatusUnauthorized, "guess from this machine, no XFF")
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.99.0.2", bearer: strongTestToken}), http.StatusOK, "right token, the owner's unlocked device")
	wantSame(t, do(srv, areq{remote: tsProxy, xff: "100.99.0.3", bearer: strongTestToken}), do(srv, areq{remote: tsProxy, xff: "100.99.0.3", bearer: "g"}), "new device")
	wantCode(t, do(srv, areq{remote: "192.0.2.9:5000", bearer: "g"}), http.StatusUnauthorized, "direct remote guess")
	wantCode(t, do(srv, areq{remote: "192.0.2.9:5000", bearer: strongTestToken}), http.StatusOK, "direct remote right token")
}

// Loopback aliases (127/8, ::1) without X-Forwarded-For are all this
// machine: one device, so binding aliases gives no fresh devices. It is
// held to its own lock, and spared by the loopback lock so the owner can
// always sign in here.
func TestThrottle_T07_LoopbackAliasesShareBudget(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	for i := 0; i < authFailureLimit; i++ {
		wantCode(t, do(srv, areq{remote: fmt.Sprintf("127.0.%d.%d:4000", i/200, 1+i%200), bearer: "g"}), http.StatusUnauthorized, "alias guess")
	}
	wrong := do(srv, areq{remote: "127.9.9.9:4000", bearer: "g"})
	wantCode(t, wrong, http.StatusTooManyRequests, "127.9.9.9")
	wantCode(t, do(srv, areq{remote: "[::1]:4000", bearer: "g"}), http.StatusTooManyRequests, "::1")
	wantSame(t, do(srv, areq{remote: "127.0.5.5:4000", bearer: strongTestToken}), wrong, "right token from an alias of the locked machine")

	srv2, _ := newThrottleTestServer(t)
	spendLoopback(t, srv2, 0)
	wantCode(t, do(srv2, areq{remote: "127.0.0.1:50000", bearer: strongTestToken}), http.StatusOK, "this machine during the loopback lock")
	wantCode(t, do(srv2, areq{remote: "[::1]:50000", bearer: strongTestToken}), http.StatusOK, "this machine (::1) during the loopback lock")
}

func TestThrottle_T08_UnparsableRemoteAddr(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	spendLoopback(t, srv, 0)
	wantCode(t, do(srv, areq{remote: "not-an-address", bearer: "g"}), http.StatusTooManyRequests, "unparsable RemoteAddr")
}

// R3's PoC: 1000 guesses on a spent budget, then the right token got 200.
// Now the guesses are refused before anything is compared, and so is D's
// right token; the owner's device in use still gets in.
func TestThrottle_T09_SpentBudgetStillCharges(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.9.10", bearer: strongTestToken}), http.StatusOK, "owner device signs in")
	spendLoopback(t, srv, 0)
	for i := 0; i < authFailureLimit; i++ {
		wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.9.9", bearer: fmt.Sprintf("g%d", i)}), http.StatusTooManyRequests, "guess on a spent budget")
	}
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.9.9", bearer: strongTestToken}), http.StatusTooManyRequests, "right token from D")
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.9.10", bearer: strongTestToken}), http.StatusOK, "right token from another device")
}

func TestThrottle_T10_CookieFlood(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	flood := make([]string, 2900)
	for i := range flood {
		flood[i] = fmt.Sprintf("c%d", i)
	}
	flood[1234] = strongTestToken
	wantCode(t, do(srv, areq{remote: "192.0.2.10:1", cookies: flood}), http.StatusUnauthorized, "2900 cookies with the right one")
	if got := remaining(srv, "192.0.2.10:1", ""); got != authFailureLimit-1 {
		t.Fatalf("2900 cookies were charged %d failures, want 1", authFailureLimit-got)
	}
	for i := 0; i < authFailureLimit; i++ {
		do(srv, areq{remote: "192.0.2.11:1", cookies: flood})
	}
	wantCode(t, do(srv, areq{remote: "192.0.2.11:1", bearer: strongTestToken}), http.StatusTooManyRequests, "after N cookie floods")
}

func TestThrottle_T11_CountedCap(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	many := make([]string, 50)
	for i := range many {
		many[i] = fmt.Sprintf("q%d", i)
	}
	do(srv, areq{remote: "192.0.2.12:1", queries: many})
	if got := remaining(srv, "192.0.2.12:1", ""); got != authFailureLimit-authFailureMaxCounted {
		t.Fatalf("50 ?token= charged %d, want %d", authFailureLimit-got, authFailureMaxCounted)
	}
	do(srv, areq{remote: "192.0.2.13:1", bearer: "b", queries: []string{"q0", "q1", "q2", "q3", "q4"}, cookies: []string{"c0", "c1"}})
	if got := remaining(srv, "192.0.2.13:1", ""); got != authFailureLimit-authFailureMaxCounted {
		t.Fatalf("bearer+5 ?token=+2 cookies charged %d, want %d", authFailureLimit-got, authFailureMaxCounted)
	}
	// The checked slots (bearer, first ?token=, the cookies) come first:
	// with them all wrong and the rest right, still 4.
	srv2, _ := newThrottleTestServer(t)
	do(srv2, areq{remote: "192.0.2.14:1", bearer: "b", queries: []string{"q0", strongTestToken, strongTestToken}, cookies: []string{"c0", "c1"}})
	if got := remaining(srv2, "192.0.2.14:1", ""); got != authFailureLimit-authFailureMaxCounted {
		t.Fatalf("checked slots charged %d, want %d", authFailureLimit-got, authFailureMaxCounted)
	}
}

func TestThrottle_T12_MultipleAuthorizationHeaders(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	for i := 0; i < authFailureLimit/2; i++ {
		wantCode(t, do(srv, areq{headers: []string{"stale-a", "stale-b"}}), http.StatusUnauthorized, "two Authorization headers")
	}
	wantCode(t, do(srv, areq{bearer: strongTestToken}), http.StatusTooManyRequests, "after N/2 double-header requests")
}

func TestThrottle_T13_FullTableBusy(t *testing.T) {
	srv, now := newThrottleTestServer(t)
	fillTable(srv, 64, authFailureLimit/2)
	*now = now.Add(time.Second)
	wantCode(t, do(srv, areq{remote: "10.8.0.1:1", bearer: "g"}), http.StatusTooManyRequests, "new failure on a busy table")
	wantCode(t, do(srv, areq{remote: "10.8.0.2:1", bearer: strongTestToken}), http.StatusOK, "right token, overflow not locked")
	lockOverflow(t, srv)
	wantCode(t, do(srv, areq{remote: "10.8.0.3:1", bearer: strongTestToken}), http.StatusTooManyRequests, "right token, overflow locked")
	// Nothing busy was evicted: device 0 still has exactly half its budget.
	for i := 0; i < authFailureLimit/2; i++ {
		wantCode(t, do(srv, areq{remote: "10.1.0.0:5000", bearer: fmt.Sprintf("x%d", i)}), http.StatusUnauthorized, "busy device kept its window")
	}
	wantCode(t, do(srv, areq{remote: "10.1.0.0:5000", bearer: strongTestToken}), http.StatusTooManyRequests, "busy device locked at its own limit")
	*now = now.Add(authFailureWindow - time.Second) // windows expired, overflow still locked
	wantCode(t, do(srv, areq{remote: "10.8.0.4:1", bearer: "g"}), http.StatusUnauthorized, "new failure once quiet windows may go")
}

func TestThrottle_T14_FloodDoesNotUnlock(t *testing.T) {
	srv, now := newThrottleTestServer(t)
	srv.authThrottle.maxClients = 64
	lockDevice(t, srv, "192.0.2.66:1", "")
	for i := 0; i < 64+500; i++ {
		*now = now.Add(time.Millisecond)
		do(srv, areq{remote: fmt.Sprintf("10.2.%d.%d:1", i/250, i%250), bearer: "g"})
	}
	wantCode(t, do(srv, areq{remote: "192.0.2.66:1", bearer: strongTestToken}), http.StatusTooManyRequests, "locked device after the flood")
}

func TestThrottle_T15_LoopbackWindowSurvivesChurn(t *testing.T) {
	srv, now := newThrottleTestServer(t)
	srv.authThrottle.maxClients = 64
	do(srv, areq{remote: tsProxy, xff: "100.80.0.1", bearer: "g"})
	for i := 0; i < 200; i++ {
		*now = now.Add(time.Millisecond)
		do(srv, areq{remote: fmt.Sprintf("10.3.%d.%d:1", i/250, i%250), bearer: "g"})
	}
	for i := 0; i < authFailureProxyLimit-1; i++ {
		do(srv, areq{remote: tsProxy, xff: fmt.Sprintf("100.81.%d.%d", i/250, i%250), bearer: "g"})
	}
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.82.0.1", bearer: "g"}), http.StatusTooManyRequests, "loopback guess after churn")
}

func TestThrottle_T16_OverflowNoOracle(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	fillTable(srv, 64, authFailureLimit)
	var last *httptest.ResponseRecorder
	for i := 0; i < 1000; i++ {
		last = do(srv, areq{remote: fmt.Sprintf("[2001:db8:77::%x]:1", i+1), bearer: fmt.Sprintf("g%d", i)})
		wantCode(t, last, http.StatusTooManyRequests, "wrong guess from a new /64")
	}
	right := do(srv, areq{remote: "[2001:db8:77::ffff]:1", bearer: strongTestToken})
	wantCode(t, right, http.StatusTooManyRequests, "right token from the new /64")
	wantSame(t, right, last, "overflow lock")
}

func TestThrottle_T17_OverflowFreesExpired(t *testing.T) {
	srv, now := newThrottleTestServer(t)
	fillTable(srv, 64, authFailureLimit/2)
	*now = now.Add(30 * time.Second)
	lockOverflow(t, srv)
	*now = now.Add(31 * time.Second) // windows expired, overflow locked
	wantCode(t, do(srv, areq{remote: "10.8.1.1:1", bearer: strongTestToken}), http.StatusOK, "right token from a new device")
}

func TestThrottle_T18_OverflowRetryAfter(t *testing.T) {
	srv, now := newThrottleTestServer(t)
	srv.authThrottle.maxClients = 64
	spendLoopback(t, srv, 0)
	*now = now.Add(30 * time.Second)
	fillTable(srv, 64, authFailureLimit)
	for i := 0; i < authFailureOverflowLimit; i++ {
		do(srv, areq{remote: tsProxy, xff: fmt.Sprintf("100.90.0.%d", i), bearer: "g"})
	}
	right := do(srv, areq{remote: tsProxy, xff: "100.91.0.1", bearer: strongTestToken})
	wrong := do(srv, areq{remote: tsProxy, xff: "100.91.0.1", bearer: "g"})
	wantCode(t, right, http.StatusTooManyRequests, "right token")
	wantSame(t, right, wrong, "spent budget + full table")
}

// newAssistantThrottleServer has an owner token, a fake clock and the
// assistant service wired (so /mcp answers from the real handler).
func newAssistantThrottleServer(t *testing.T) (*Server, string) {
	t.Helper()
	srv, tok, _ := newAssistantServer(t, Config{Token: strongTestToken, MenuData: &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}})
	now := time.Unix(1_700_000_000, 0)
	srv.authThrottle.now = func() time.Time { return now }
	return srv, tok
}

func TestThrottle_T19_AssistantBearerNoOracle(t *testing.T) {
	srv, botTok := newAssistantThrottleServer(t)
	if rr := do(srv, areq{method: http.MethodPost, path: assistant.MCPPath, bearer: botTok}); rr.Code != http.StatusOK {
		t.Fatalf("assistant token on /mcp = %d, want 200 (service wired)", rr.Code)
	}
	lockDevice(t, srv, "192.0.2.1:5000", "")
	for _, path := range []string{assistant.MCPPath, assistant.APIPathPrefix + "sessions"} {
		method := http.MethodPost
		if path != assistant.MCPPath {
			method = http.MethodGet
		}
		right := do(srv, areq{method: method, path: path, bearer: strongTestToken})
		wrong := do(srv, areq{method: method, path: path, bearer: "wrong-owner-guess"})
		if right.Code == http.StatusOK || right.Code == http.StatusServiceUnavailable {
			t.Fatalf("%s owner bearer = %d, want refused by the assistant handler", path, right.Code)
		}
		wantSame(t, right, wrong, path)
	}
}

func TestThrottle_T20_AssistantQueryCounted(t *testing.T) {
	srv, _ := newAssistantThrottleServer(t)
	for i := 0; i < authFailureLimit; i++ {
		do(srv, areq{method: http.MethodPost, path: assistant.MCPPath, queries: []string{fmt.Sprintf("g%d", i)}})
	}
	wantCode(t, do(srv, areq{bearer: strongTestToken}), http.StatusTooManyRequests, "after N ?token= guesses on /mcp")
	srv2, _ := newAssistantThrottleServer(t)
	for _, path := range []string{assistant.MCPPath, assistant.APIPathPrefix + "sessions"} {
		rr := do(srv2, areq{method: http.MethodPost, path: path, queries: []string{strongTestToken}})
		if sc := rr.Header().Get("Set-Cookie"); strings.Contains(sc, tokenCookieName) {
			t.Fatalf("%s set the owner cookie: %q", path, sc)
		}
	}
}

func TestThrottle_T21_LockedCookieNoOracle(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	lockDevice(t, srv, "192.0.2.1:5000", "")
	for _, path := range []string{"/api/menu", "/"} {
		right := do(srv, areq{path: path, cookies: []string{strongTestToken}})
		wrong := do(srv, areq{path: path, cookies: []string{"stale-cookie"}})
		wantCode(t, right, http.StatusTooManyRequests, path+" right cookie")
		if right.Header().Get("Set-Cookie") != "" {
			t.Fatalf("refused response sets a cookie: %q", right.Header().Get("Set-Cookie"))
		}
		wantSame(t, right, wrong, path)
	}
}

func TestThrottle_T22_StaleCookieRecovers(t *testing.T) {
	srv, now := newThrottleTestServer(t)
	stale := []string{"rotated-away-token"}
	rr := do(srv, areq{cookies: stale})
	wantCode(t, rr, http.StatusUnauthorized, "stale cookie")
	if !strings.Contains(rr.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("401 for a stale cookie did not clear it: %q", rr.Header().Get("Set-Cookie"))
	}
	for i := 0; i < 3*authFailureLimit; i++ {
		do(srv, areq{cookies: stale}) // the browser ignored the clearing (or raced it)
	}
	wantCode(t, do(srv, areq{path: "/", queries: []string{strongTestToken}, cookies: stale}), http.StatusTooManyRequests, "sign-in link while locked")
	*now = now.Add(authLockBase + time.Second)
	rr = do(srv, areq{path: "/", queries: []string{strongTestToken}, cookies: stale})
	wantCode(t, rr, http.StatusOK, "sign-in link once the lock ends")
	if !strings.Contains(rr.Header().Get("Set-Cookie"), tokenCookieName+"="+strongTestToken) {
		t.Fatalf("sign-in did not issue the cookie: %q", rr.Header().Values("Set-Cookie"))
	}
	for i := 0; i < 3*authFailureLimit; i++ {
		wantCode(t, do(srv, areq{cookies: []string{strongTestToken}}), http.StatusOK, "signed-in browser")
	}
}

func TestThrottle_T23_MixedCredentialsFail(t *testing.T) {
	for _, mix := range []areq{
		{bearer: strongTestToken, queries: []string{"wrong"}},
		{bearer: strongTestToken, cookies: []string{"wrong"}},
		{queries: []string{strongTestToken}, cookies: []string{"wrong"}},
	} {
		srv, _ := newThrottleTestServer(t)
		for i := 0; i < authFailureLimit; i++ {
			do(srv, mix)
		}
		wantCode(t, do(srv, areq{bearer: strongTestToken}), http.StatusTooManyRequests, fmt.Sprintf("after N mixed %+v", mix))
	}
}

func TestThrottle_T24_RightEverySlot(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	for i := 0; i < 3*authFailureLimit; i++ {
		wantCode(t, do(srv, areq{bearer: strongTestToken, queries: []string{strongTestToken}, cookies: []string{strongTestToken}}), http.StatusOK, "right token in every slot")
	}
}

// T25: the check and the charge are one critical section. Device X has
// N-1 failures; request A (its Nth) is held between its check and its
// charge while request B starts. B must wait for A's charge and be refused.
// If the lock were released in between, B would pass the check, reach the
// hook itself, and get 401.
func TestThrottle_T25_CheckAndChargeAtomic(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	for i := 0; i < authFailureLimit-1; i++ {
		do(srv, areq{bearer: fmt.Sprintf("g%d", i)})
	}
	var mu sync.Mutex
	calls := 0
	bChecked := make(chan struct{})
	var bCode int
	var wg sync.WaitGroup
	srv.authThrottle.checked = func() {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n != 1 {
			close(bChecked)
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			bCode = do(srv, areq{bearer: "b-guess"}).Code
		}()
		select {
		case <-bChecked:
		case <-time.After(300 * time.Millisecond):
		}
	}
	wantCode(t, do(srv, areq{bearer: "a-guess"}), http.StatusUnauthorized, "A, the Nth failure")
	wg.Wait()
	if bCode != http.StatusTooManyRequests {
		t.Fatalf("B, checked while A was being charged = %d, want 429", bCode)
	}
}

func TestThrottle_T26_IPv6Slash64(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	for i := 0; i < authFailureLimit; i++ {
		do(srv, areq{remote: fmt.Sprintf("[2001:db8:1:2::%x]:1", i+1), bearer: "g"})
	}
	wantCode(t, do(srv, areq{remote: "[2001:db8:1:2:ffff::1]:1", bearer: strongTestToken}), http.StatusTooManyRequests, "same /64")
	wantCode(t, do(srv, areq{remote: "[2001:db8:1:3::1]:1", bearer: strongTestToken}), http.StatusOK, "other /64")
}

// T27: for every refusal path and every credential slot, the same request
// with the right and with a wrong credential gets byte-identical responses.
//
// One path refuses a failed attempt only after charging it (a device the
// full table has no room for, before the overflow locks): there the right
// token is let through by design (I7), and the oracle is bounded by the
// overflow window (20 a minute, then the overflow lock). For it, the test
// checks that the refusal does not depend on the wrong credential's slot,
// and the "full table, overflow charged to its lock" row above that right
// and wrong are identical once the overflow locks.
func TestThrottle_T27_RefusalsIdenticalForRightAndWrong(t *testing.T) {
	slots := map[string]func(tok string) areq{
		"bearer":       func(tok string) areq { return areq{bearer: tok} },
		"query":        func(tok string) areq { return areq{queries: []string{tok}} },
		"cookie":       func(tok string) areq { return areq{cookies: []string{tok}} },
		"query on /":   func(tok string) areq { return areq{path: "/", queries: []string{tok}} },
		"cookie on /":  func(tok string) areq { return areq{path: "/", cookies: []string{tok}} },
		"two cookies":  func(tok string) areq { return areq{cookies: []string{"other", tok}} },
		"many cookies": func(tok string) areq { return areq{cookies: []string{"a", "b", tok}} },
		"two headers":  func(tok string) areq { return areq{headers: []string{"a", tok}} },
		"mcp query": func(tok string) areq {
			return areq{method: http.MethodPost, path: assistant.MCPPath, queries: []string{tok}}
		},
		"mcp bearer": func(tok string) areq { return areq{method: http.MethodPost, path: assistant.MCPPath, bearer: tok} },
	}
	type path struct {
		name   string
		remote string
		xff    string
		setup  func(t *testing.T, srv *Server)
	}
	paths := []path{
		{"device lock", "192.0.2.1:5000", "", func(t *testing.T, srv *Server) { lockDevice(t, srv, "192.0.2.1:5000", "") }},
		{"overflow lock", "10.200.0.1:1", "", func(t *testing.T, srv *Server) { fillTable(srv, 64, authFailureLimit); lockOverflow(t, srv) }},
		{"spent loopback budget", tsProxy, "100.64.50.1", func(t *testing.T, srv *Server) { spendLoopback(t, srv, 0) }},
		{"spent loopback budget, unparsable RemoteAddr", "not-an-address", "", func(t *testing.T, srv *Server) { spendLoopback(t, srv, 0) }},
		{"full table, overflow charged to its lock", "10.200.0.2:1", "", func(t *testing.T, srv *Server) { fillTable(srv, 64, authFailureLimit/2); lockOverflow(t, srv) }},
		{"too many cookies on a locked device", "192.0.2.1:5000", "", func(t *testing.T, srv *Server) { lockDevice(t, srv, "192.0.2.1:5000", "") }},
	}
	for _, p := range paths {
		for name, slot := range slots {
			if p.name == "too many cookies on a locked device" && name != "many cookies" {
				continue
			}
			t.Run(p.name+"/"+name, func(t *testing.T) {
				srv, _ := newAssistantThrottleServer(t)
				p.setup(t, srv)
				r, w := slot(strongTestToken), slot("wrong-guess")
				r.remote, r.xff, w.remote, w.xff = p.remote, p.xff, p.remote, p.xff
				right, wrong := do(srv, r), do(srv, w)
				if name != "mcp bearer" {
					wantCode(t, right, http.StatusTooManyRequests, "right")
				}
				wantSame(t, right, wrong, p.name+"/"+name)
			})
		}
	}
	// Refusals of a charged failed attempt carry nothing from the
	// credential: the same response for a wrong credential in any slot.
	for _, p := range []path{
		{"full table", "", "", func(t *testing.T, srv *Server) { fillTable(srv, 64, authFailureLimit/2) }},
	} {
		t.Run(p.name+"/charged refusal", func(t *testing.T) {
			var first *httptest.ResponseRecorder
			i := 0
			for name, slot := range slots {
				if name == "mcp bearer" {
					continue
				}
				srv, _ := newAssistantThrottleServer(t)
				p.setup(t, srv)
				i++
				q := slot("wrong-guess")
				q.remote, q.xff = p.remote, fmt.Sprintf("100.65.0.%d", i)
				if p.remote == "" {
					q.remote = fmt.Sprintf("10.201.0.%d:1", i)
				}
				if p.remote != tsProxy {
					q.xff = ""
				}
				rr := do(srv, q)
				wantCode(t, rr, http.StatusTooManyRequests, name)
				if first == nil {
					first = rr
				}
				wantSame(t, first, rr, name)
				r := slot(strongTestToken)
				r.remote, r.xff = q.remote, q.xff
				// The right token alone is let through (I5, I7). "two
				// cookies" always carries a wrong one too (I12), and the
				// other two are refused without comparing anything (I8).
				if name != "many cookies" && name != "two headers" && name != "two cookies" {
					if rr := do(srv, r); rr.Code == http.StatusTooManyRequests {
						t.Fatalf("%s right token = 429, want it let through", name)
					}
				}
			}
		})
	}
}

// Round 1 review F1 (blocker): with the loopback budget spent, fresh
// devices (a pass-through forwarder's XFF, or Funnel with IPv6 /64s of a
// /48) must not get a right/wrong answer. A device that only ever guessed
// is not remembered as signed in.
func TestThrottle_T28_SpentBudgetFreshDevicesNoOracle(t *testing.T) {
	for _, v := range []struct {
		name string
		xff  func(i int) string
	}{
		{"ipv4 xff rotation", func(i int) string { return fmt.Sprintf("100.%d.%d.%d", 100+i/62500, i/250%250, i%250) }},
		{"funnel ipv6 /64s", func(i int) string { return fmt.Sprintf("2001:db8:5:%x::1", i) }},
	} {
		t.Run(v.name, func(t *testing.T) {
			srv, now := newThrottleTestServer(t)
			do(srv, areq{remote: tsProxy, xff: "100.64.200.1", bearer: "early-guess"})
			*now = now.Add(authFailureWindow) // the early guess is in an older window
			spendLoopback(t, srv, 0)
			var last *httptest.ResponseRecorder
			for i := 0; i < 5000; i++ {
				last = do(srv, areq{remote: tsProxy, xff: v.xff(i), bearer: fmt.Sprintf("g%d", i)})
				wantCode(t, last, http.StatusTooManyRequests, "guess from a fresh device")
			}
			right := do(srv, areq{remote: tsProxy, xff: v.xff(5001), bearer: strongTestToken})
			wantSame(t, right, last, "fresh device, spent budget")
			wantSame(t, do(srv, areq{remote: tsProxy, xff: "100.64.200.1", bearer: strongTestToken}), last, "device that only guessed")
			if got := right.Header().Get("Retry-After"); got != "60" {
				t.Fatalf("loopback lock Retry-After = %q, want 60", got)
			}
			// Spent again right after the lock: twice as long.
			*now = now.Add(authLockBase + time.Second)
			spendLoopback(t, srv, 1)
			if got := do(srv, areq{remote: tsProxy, xff: "100.64.201.1", bearer: strongTestToken}).Header().Get("Retry-After"); got != "120" {
				t.Fatalf("second loopback lock Retry-After = %q, want 120", got)
			}
		})
	}
}

// Round 1 review F2: a flood that fills the table and locks the overflow
// does not lock out the owner's devices in use (through Funnel and
// directly on this machine); a device that never signed in is refused.
func TestThrottle_T29_OverflowSparesSignedInDevices(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.0.7", bearer: strongTestToken}), http.StatusOK, "owner phone via Funnel signs in")
	wantCode(t, do(srv, areq{remote: "127.0.0.1:50000", cookies: []string{strongTestToken}}), http.StatusOK, "owner local browser signs in")
	fillTable(srv, 64, authFailureLimit)
	lockOverflow(t, srv)
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.0.7", bearer: strongTestToken}), http.StatusOK, "owner phone during the flood")
	wantCode(t, do(srv, areq{remote: "127.0.0.1:50001", cookies: []string{strongTestToken}}), http.StatusOK, "owner local browser during the flood")
	wantCode(t, do(srv, areq{remote: "10.9.9.9:1", bearer: strongTestToken}), http.StatusTooManyRequests, "device that never signed in")
	// A signed-in device that guesses is still held to its own lock.
	srv2, _ := newThrottleTestServer(t)
	do(srv2, areq{remote: "192.0.2.77:1", bearer: strongTestToken})
	lockDevice(t, srv2, "192.0.2.77:1", "")
}

// newPersistentThrottleServer is a throttle test server that keeps its
// signed-in list in file, on the shared fake clock now.
func newPersistentThrottleServer(t *testing.T, file string, now *time.Time) *Server {
	t.Helper()
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: strongTestToken, SignedInDevicesFile: file, MenuData: &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}})
	srv.authThrottle.now = func() time.Time { return *now }
	return srv
}

// holdLoopbackLock is round 2's attacker: at every lock end it re-spends
// the loopback budget from fresh /64s, for rounds locks.
func holdLoopbackLock(t *testing.T, srv *Server, now *time.Time, rounds int, owner func(round int)) {
	t.Helper()
	for r := 0; r < rounds; r++ {
		for i := 0; i < authFailureProxyLimit; i++ {
			do(srv, areq{remote: tsProxy, xff: fmt.Sprintf("2001:db8:%x:%x::1", 100+r, i), bearer: "g"})
		}
		owner(r)
		left := srv.authThrottle.sharedLockedFor()
		if left <= 0 {
			t.Fatalf("round %d: the attacker did not hold the loopback lock", r)
		}
		*now = now.Add(left)
	}
}

// Round 2 review F1 (major), R2-PoC-1: an attacker that keeps the loopback
// lock on for hours must not lock the owner out after a restart: this
// machine always gets in, and a phone that signed in before the restart
// is remembered. A phone the server never saw waits (security first).
func TestThrottle_T30_SustainedLockSparesOwnerAcrossRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "web-signed-in.json")
	now := time.Unix(1_700_000_000, 0)
	before := newPersistentThrottleServer(t, file, &now)
	wantCode(t, do(before, areq{remote: tsProxy, xff: "2001:db8:aa:1::5", bearer: strongTestToken}), http.StatusOK, "phone signs in before the update")
	fi, err := os.Stat(file)
	if err != nil {
		t.Fatalf("signed-in list not written: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("signed-in list mode = %v, want 0600", fi.Mode().Perm())
	}
	if raw, _ := os.ReadFile(file); strings.Contains(string(raw), strongTestToken) {
		t.Fatal("signed-in list contains the token")
	}

	now = now.Add(time.Hour) // restart (update)
	srv := newPersistentThrottleServer(t, file, &now)
	holdLoopbackLock(t, srv, &now, 8, func(r int) {
		wantCode(t, do(srv, areq{remote: "127.0.0.1:50000", cookies: []string{strongTestToken}}), http.StatusOK, fmt.Sprintf("round %d: this machine", r))
		wantCode(t, do(srv, areq{remote: tsProxy, xff: "2001:db8:aa:1::5", bearer: strongTestToken}), http.StatusOK, fmt.Sprintf("round %d: phone signed in before the restart", r))
		wantCode(t, do(srv, areq{remote: tsProxy, xff: "2001:db8:bb:1::5", bearer: strongTestToken}), http.StatusTooManyRequests, fmt.Sprintf("round %d: new phone", r))
	})
}

// Round 2 review F2, R2-PoC-3: a signed-in device that the full table has
// no room for must not keep a right/wrong answer: its first failure
// forgets it, so the overflow lock refuses it in step 1 like any device.
func TestThrottle_T31_SignedInDeviceWithoutEntryIsNotSpared(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	wantCode(t, do(srv, areq{remote: "10.50.0.1:1", bearer: strongTestToken}), http.StatusOK, "device signs in")
	fillTable(srv, 64, authFailureLimit)
	lockOverflow(t, srv)
	var last *httptest.ResponseRecorder
	for i := 0; i < 50; i++ {
		last = do(srv, areq{remote: "10.50.0.1:1", bearer: fmt.Sprintf("g%d", i)})
		wantCode(t, last, http.StatusTooManyRequests, "guess from the signed-in device")
	}
	wantSame(t, do(srv, areq{remote: "10.50.0.1:1", bearer: strongTestToken}), last, "right token after it guessed")
}

// Round 2 review F3, R2-PoC-2: through a forwarder that lets the client
// write X-Forwarded-For, a signed-in device's key gets one guess, not 20,
// during the loopback lock; a key that is not signed in gets none.
func TestThrottle_T32_SpoofedSignedInKeyGetsOneGuess(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.0.77", bearer: strongTestToken}), http.StatusOK, "owner phone signs in")
	spendLoopback(t, srv, 0)
	wantCode(t, do(srv, areq{remote: tsProxy, xff: "100.64.0.77", bearer: "g0"}), http.StatusUnauthorized, "first guess on the spoofed key")
	wrong := do(srv, areq{remote: tsProxy, xff: "100.64.0.77", bearer: "g1"})
	wantCode(t, wrong, http.StatusTooManyRequests, "second guess on the spoofed key")
	wantSame(t, do(srv, areq{remote: tsProxy, xff: "100.64.0.77", bearer: strongTestToken}), wrong, "right token on the spoofed key")
	// Forgetting is persisted too.
	file := filepath.Join(t.TempDir(), "web-signed-in.json")
	now := time.Unix(1_700_000_000, 0)
	p := newPersistentThrottleServer(t, file, &now)
	do(p, areq{remote: tsProxy, xff: "100.64.0.78", bearer: strongTestToken})
	do(p, areq{remote: tsProxy, xff: "100.64.0.78", bearer: "g"})
	if raw, _ := os.ReadFile(file); strings.Contains(string(raw), "100.64.0.78") {
		t.Fatalf("a device that failed is still in the saved list: %s", raw)
	}
}

// Codex round 2 minor: one request repeating the same wrong ?token= many
// times is compared a bounded number of times.
func TestThrottle_T33_RepeatedQueryTokensBoundedCompares(t *testing.T) {
	srv, _ := newThrottleTestServer(t)
	compares := 0
	srv.authThrottle.compared = func() { compares++ }
	same := make([]string, 5000)
	for i := range same {
		same[i] = "same-wrong"
	}
	// Only ?token= values, all the same: one distinct wrong value, so the
	// distinct-failure cap never stops the loop; the compare cap must.
	do(srv, areq{remote: "192.0.2.90:1", queries: same})
	if max := 1 + authFailureMaxCounted; compares > max {
		t.Fatalf("%d compares for one request, want at most %d", compares, max)
	}
}

// Conductor round 3: the owner is told while a shared lock is on: a
// callback (the TUI footer), the /connect page, the log.
func TestThrottle_T34_OwnerToldWhileLocked(t *testing.T) {
	srv, _ := newAssistantThrottleServer(t)
	var notices []string
	srv.SetAuthLockNotice(func(text string) { notices = append(notices, text) })
	connect := func() map[string]any {
		t.Helper()
		rr := do(srv, areq{path: "/api/connect/assistants", remote: "127.0.0.1:50000", bearer: strongTestToken})
		wantCode(t, rr, http.StatusOK, "/api/connect/assistants from this machine")
		var info map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		return info
	}
	if connect()["auth_lock_active"] != false || srv.AuthLockActive() {
		t.Fatal("lock reported before any attack")
	}
	spendLoopback(t, srv, 0)
	if len(notices) != 1 || !strings.Contains(notices[0], "someone is guessing your web token") || !strings.Contains(notices[0], "strong token") {
		t.Fatalf("notices = %q, want one guessing notice", notices)
	}
	if connect()["auth_lock_active"] != true {
		t.Fatal("/connect does not report the lock")
	}
	do(srv, areq{remote: tsProxy, xff: "100.64.0.1", bearer: "g"}) // refused, not a new lock
	if len(notices) != 1 {
		t.Fatalf("notified %d times for one lock", len(notices))
	}
}
