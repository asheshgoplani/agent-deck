// Package ratelimitproof drives the update check end to end, as a separate
// agent-deck process does, against a fake GitHub that rate-limits.
//
// v1.16.43: deckbox's release nudge was refused by the spent anonymous
// GitHub budget (60 requests an hour, shared by every process on the
// address), nothing retried it, and the hourly update cache kept saying
// the old version: the host flipped 28 minutes late, and only because a
// second nudge came. These tests go through the update package's exported
// entry points only, in a child process whose AGENTDECK_GITHUB_API_BASE_URL
// names the fake server, so each one runs (and fails) on the code before
// the fix too.
package ratelimitproof

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

const childScenarioEnv = "AGENTDECK_RATELIMITPROOF_SCENARIO"

// runChildScenario runs one step in the child and prints its outcome as
// one JSON line. Scenarios: "latest" (FetchLatestRelease) and
// "check:<version>:<force>" (CheckForUpdate).
func runChildScenario(scenario string) int {
	// This transport exists only in the proof binary. Production always
	// uses TLS for an HTTPS API base.
	u, _ := url.Parse(os.Getenv("AGENTDECK_GITHUB_API_BASE_URL"))
	http.DefaultTransport = &http.Transport{DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if u == nil || !net.ParseIP(u.Hostname()).IsLoopback() || addr != u.Host {
			return nil, fmt.Errorf("unexpected fixture address")
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	type result struct {
		OK        bool   `json:"ok"`
		Err       string `json:"err,omitempty"`
		Tag       string `json:"tag,omitempty"`
		Available bool   `json:"available"`
		Latest    string `json:"latest,omitempty"`
		Behind    int    `json:"behind"`
	}
	var res result
	switch {
	case scenario == "latest":
		rel, err := update.FetchLatestRelease()
		if err != nil {
			res.Err = err.Error()
		} else {
			res.OK, res.Tag = true, rel.TagName
		}
	case strings.HasPrefix(scenario, "check:"):
		parts := strings.Split(scenario, ":")
		if len(parts) != 3 {
			fmt.Fprintln(os.Stderr, "bad scenario", scenario)
			return 2
		}
		info, err := update.CheckForUpdate(parts[1], parts[2] == "force")
		if err != nil {
			res.Err = err.Error()
		} else {
			res.OK = true
		}
		if info != nil {
			res.Available, res.Latest, res.Behind = info.Available, info.LatestVersion, info.ReleasesBehind
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown scenario", scenario)
		return 2
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

type childResult struct {
	OK        bool   `json:"ok"`
	Err       string `json:"err"`
	Tag       string `json:"tag"`
	Available bool   `json:"available"`
	Latest    string `json:"latest"`
	Behind    int    `json:"behind"`
}

// proofEnv is one simulated host: a temp HOME and cache shared by every
// child step, pointed at srv, with no gh on PATH and no token unless set.
type proofEnv struct {
	t     *testing.T
	root  string
	srv   *httptest.Server
	token string
}

func newProofEnv(t *testing.T, srv *httptest.Server) *proofEnv {
	t.Helper()
	return &proofEnv{t: t, root: t.TempDir(), srv: srv}
}

func (p *proofEnv) cacheFile() string {
	return filepath.Join(p.root, "cache", "agent-deck", update.CacheFileName)
}

func (p *proofEnv) seedCache(c update.UpdateCache) {
	p.t.Helper()
	data, err := json.Marshal(c)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p.cacheFile()), 0o700); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(p.cacheFile(), data, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *proofEnv) run(scenario string) childResult {
	p.t.Helper()
	return p.runWithBase(scenario, strings.Replace(p.srv.URL, "http://", "https://", 1))
}

func (p *proofEnv) runWithBase(scenario, base string) childResult {
	p.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		p.t.Fatal(err)
	}
	// #nosec G204 -- this test binary re-run with a fixed scenario.
	cmd := exec.Command(exe, "-test.run=^$")
	cmd.Env = []string{
		childScenarioEnv + "=" + scenario,
		"HOME=" + filepath.Join(p.root, "home"),
		"XDG_CACHE_HOME=" + filepath.Join(p.root, "cache"),
		"XDG_CONFIG_HOME=" + filepath.Join(p.root, "config"),
		"XDG_DATA_HOME=" + filepath.Join(p.root, "data"),
		"XDG_STATE_HOME=" + filepath.Join(p.root, "state"),
		"PATH=" + filepath.Join(p.root, "no-gh"),
		"AGENTDECK_GITHUB_API_BASE_URL=" + base,
		"AGENTDECK_PROFILE=_test",
	}
	if p.token != "" {
		cmd.Env = append(cmd.Env, "GITHUB_TOKEN="+p.token)
	}
	out, err := cmd.Output()
	if err != nil {
		p.t.Fatalf("child %q: %v\n%s", scenario, err, out)
	}
	var res childResult
	line := strings.TrimSpace(string(out))
	if i := strings.LastIndex(line, "\n"); i >= 0 {
		line = line[i+1:]
	}
	if err := json.Unmarshal([]byte(line), &res); err != nil {
		p.t.Fatalf("child %q output %q: %v", scenario, out, err)
	}
	return res
}

func platformRelease(tag string) map[string]any {
	v := strings.TrimPrefix(tag, "v")
	name := fmt.Sprintf("agent-deck_%s_%s_%s.tar.gz", v, runtime.GOOS, runtime.GOARCH)
	return map[string]any{
		"tag_name": tag,
		"html_url": "https://example.invalid/releases/" + tag,
		"assets":   []map[string]any{{"name": name, "browser_download_url": "https://example.invalid/" + name}},
	}
}

// Item 1: GitHub answers 429 with Retry-After, then 200. The check must
// retry after the wait and succeed; before the fix the 429 was the answer.
func TestUpdateCheck_RateLimitedThenOK_Retries(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(platformRelease("v9.9.9"))
	}))
	defer srv.Close()
	res := newProofEnv(t, srv).run("latest")
	if !res.OK || res.Tag != "v9.9.9" {
		t.Fatalf("a rate-limited (429, Retry-After: 1) request must be retried after the wait; got ok=%v err=%q", res.OK, res.Err)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("requests = %d, want 2 (refused, then retried)", got)
	}
}

// Item 2: after an upgrade the release is unchanged (304) and
// ReleasesBehind is recounted; the /releases listing must be revalidated
// with its ETag (304, free) rather than fetched and billed in full again.
func TestUpdateCheck_ReleasesListingRevalidatesWithETag(t *testing.T) {
	var listFull, listNotModified int32
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+update.GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"latest-1"`)
		if r.Header.Get("If-None-Match") == `"latest-1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_ = json.NewEncoder(w).Encode(platformRelease("v1.3.0"))
	})
	mux.HandleFunc("/repos/"+update.GitHubRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"list-1"`)
		if r.Header.Get("If-None-Match") == `"list-1"` {
			atomic.AddInt32(&listNotModified, 1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		atomic.AddInt32(&listFull, 1)
		_ = json.NewEncoder(w).Encode([]any{platformRelease("v1.3.0"), platformRelease("v1.2.0"), platformRelease("v1.1.0")})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	env := newProofEnv(t, srv)

	if res := env.run("check:1.0.0:force"); !res.OK || res.Behind != 3 {
		t.Fatalf("first check: ok=%v err=%q behind=%d, want ok and 3 behind", res.OK, res.Err, res.Behind)
	}
	res := env.run("check:1.1.0:force")
	if !res.OK || res.Behind != 2 {
		t.Fatalf("check after upgrade: ok=%v err=%q behind=%d, want ok and 2 behind", res.OK, res.Err, res.Behind)
	}
	if full, nm := atomic.LoadInt32(&listFull), atomic.LoadInt32(&listNotModified); full != 1 || nm != 1 {
		t.Fatalf("listing fetched in full %d times and revalidated %d times; want 1 and 1 (an unchanged listing must answer 304)", full, nm)
	}
}

// Item 3 (security): AGENTDECK_GITHUB_API_BASE_URL points the check at
// another server; the user's GitHub token must never go there, only to
// https://api.github.com.
func TestUpdateCheck_TokenNeverSentToAnotherHost(t *testing.T) {
	var sawAuth int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			atomic.AddInt32(&sawAuth, 1)
		}
		if strings.HasSuffix(r.URL.Path, "/releases") {
			_ = json.NewEncoder(w).Encode([]any{platformRelease("v1.0.0")})
			return
		}
		_ = json.NewEncoder(w).Encode(platformRelease("v1.0.0"))
	}))
	defer srv.Close()
	env := newProofEnv(t, srv)
	env.token = "tok-proof-must-not-leak"
	if res := env.run("check:0.9.0:force"); !res.OK {
		t.Fatalf("check failed: %s", res.Err)
	}
	if n := atomic.LoadInt32(&sawAuth); n != 0 {
		t.Fatalf("%d request(s) carried the GitHub token to a host that is not api.github.com", n)
	}
}

// Item 4 (the daemon's path): the nudge's check is refused with a reset a
// few seconds away while the hourly cache (12 minutes old) says the old
// version. The first ordinary check after the reset (the notify daemon's
// per-minute installer reads the cache this way) must poll and find the
// release, not serve the stale cache until the hour runs out. The child
// never calls update.SetCheckIntervalDuration, so the package default
// (update.DefaultCheckInterval, one hour) applies, as it did on the host.
func TestUpdateCheck_RateLimitedNudge_NextCheckAfterResetPolls(t *testing.T) {
	// The reset is far enough ahead (8-9s) that the first child's request,
	// even after a slow start, sees a wait longer than the 3s the check
	// waits out in place, and is refused.
	reset := time.Now().Add(8 * time.Second).Truncate(time.Second).Add(time.Second)
	limited := func(w http.ResponseWriter) bool {
		if time.Now().Before(reset) {
			w.Header().Set("X-RateLimit-Limit", "60")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 192.0.2.7."}`))
			return true
		}
		return false
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+update.GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		if !limited(w) {
			_ = json.NewEncoder(w).Encode(platformRelease("v1.1.0"))
		}
	})
	mux.HandleFunc("/repos/"+update.GitHubRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		if !limited(w) {
			_ = json.NewEncoder(w).Encode([]any{platformRelease("v1.1.0")})
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if update.DefaultCheckInterval < time.Hour {
		t.Fatalf("this proof assumes an hourly default check interval, got %s", update.DefaultCheckInterval)
	}
	env := newProofEnv(t, srv)
	env.seedCache(update.UpdateCache{CheckedAt: time.Now().Add(-12 * time.Minute), LatestVersion: "1.0.0", CurrentVersion: "1.0.0", ETag: `"v1.0.0"`})

	if res := env.run("check:1.0.0:force"); res.OK || !strings.Contains(res.Err, "rate limit") {
		t.Fatalf("the nudge's check must be refused for the rate limit; got ok=%v err=%q", res.OK, res.Err)
	}
	time.Sleep(time.Until(reset) + 2500*time.Millisecond)
	res := env.run("check:1.0.0:cached")
	if !res.OK || !res.Available || res.Latest != "1.1.0" {
		t.Fatalf("first check after the rate-limit reset served the stale hourly cache: ok=%v available=%v latest=%q err=%q", res.OK, res.Available, res.Latest, res.Err)
	}
}

func TestAPIBaseRequiresHTTPS(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"tag_name":"v1.2.3"}`)
	}))
	defer srv.Close()
	env := newProofEnv(t, srv)
	base := strings.Replace(srv.URL, "http://", "https://", 1)
	for _, invalid := range []string{srv.URL, "://bad", "https:///empty", "https://:443", "https://bad host", "https://example.invalid:99999", "https://user@" + strings.TrimPrefix(base, "https://"), base + "?x=1", base + "#fragment"} {
		res := env.runWithBase("latest", invalid)
		if res.OK || !strings.Contains(res.Err, "AGENTDECK_GITHUB_API_BASE_URL") {
			t.Errorf("base %q was not rejected as invalid: %+v", invalid, res)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("invalid bases sent %d requests", hits.Load())
	}
	if res := env.runWithBase("latest", base+"/api/"); !res.OK || res.Tag != "v1.2.3" {
		t.Fatalf("valid HTTPS fixture failed: %+v", res)
	}
}
