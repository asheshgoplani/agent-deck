package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Rate-limit handling (v1.16.43 follow-up: deckbox's release nudge was
// refused by the spent anonymous budget, was not retried, and the host
// flipped 28 minutes late, only because a second nudge came).

// pointAPIAt points the update checks at srv for the test.
func pointAPIAt(t *testing.T, srv *httptest.Server) {
	t.Helper()
	orig := apiBaseURL
	apiBaseURL = srv.URL
	t.Cleanup(func() { apiBaseURL = orig })
}

// virtualClock is a test clock shared by timeNow, rateLimitSleep and
// CheckWithRetry, so waits of minutes run instantly.
type virtualClock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func (c *virtualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *virtualClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slept = append(c.slept, d)
	if d > 0 {
		c.now = c.now.Add(d)
	}
	return ctx.Err()
}

func (c *virtualClock) Slept() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.slept...)
}

// useVirtualClock installs a virtual clock starting at start (whole seconds,
// as X-RateLimit-Reset is).
func useVirtualClock(t *testing.T, start time.Time) *virtualClock {
	t.Helper()
	c := &virtualClock{now: start.Truncate(time.Second)}
	origNow, origSleep := timeNow, rateLimitSleep
	timeNow, rateLimitSleep = c.Now, c.Sleep
	t.Cleanup(func() { timeNow, rateLimitSleep = origNow, origSleep })
	return c
}

func platformRelease(tag string) Release {
	v := strings.TrimPrefix(tag, "v")
	name := fmt.Sprintf("agent-deck_%s_%s_%s.tar.gz", v, runtime.GOOS, runtime.GOARCH)
	return Release{
		TagName: tag,
		HTMLURL: "https://example.invalid/releases/" + tag,
		Assets: []Asset{
			{Name: name, BrowserDownloadURL: "https://example.invalid/" + name},
			{Name: "checksums.txt", BrowserDownloadURL: "https://example.invalid/checksums.txt"},
		},
	}
}

// Item 1: a 429 or a 403 carrying rate-limit headers with a short wait is
// retried in place and the check succeeds. Before the fix the first
// refusal was the answer.
func TestRateLimit_ShortWaitIsRetriedInPlace(t *testing.T) {
	cases := []struct {
		name    string
		refuse  func(w http.ResponseWriter)
		wantErr bool
	}{
		{"429 Retry-After", func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		}, false},
		{"403 secondary limit Retry-After", func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit"}`))
		}, false},
		{"403 primary limit resetting now", func(w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(2*time.Second).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateUpdatePaths(t)
			useVirtualClock(t, time.Now())
			t.Setenv("GITHUB_TOKEN", "")
			t.Setenv("GH_TOKEN", "")
			t.Setenv("PATH", t.TempDir())
			var hits int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if atomic.AddInt32(&hits, 1) == 1 {
					tc.refuse(w)
					return
				}
				_ = json.NewEncoder(w).Encode(Release{TagName: "v9.9.9"})
			}))
			defer srv.Close()
			pointAPIAt(t, srv)

			rel, err := fetchLatestRelease()
			require.NoError(t, err, "a short rate-limit wait must be retried, not returned")
			assert.Equal(t, "v9.9.9", rel.TagName)
			assert.Equal(t, int32(2), atomic.LoadInt32(&hits))
		})
	}
}

// Item 1: the in-place wait honors Retry-After / X-RateLimit-Reset and is
// bounded: a long reset is not waited out in place (interactive callers
// run the check in the foreground) but returned with its reset time.
func TestRateLimit_InPlaceWaitHonorsHeadersAndIsBounded(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	clock := useVirtualClock(t, time.Now())

	t.Run("Retry-After 2 waits about 2s", func(t *testing.T) {
		isolateUpdatePaths(t)
		var hits int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if atomic.AddInt32(&hits, 1) == 1 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_ = json.NewEncoder(w).Encode(Release{TagName: "v1.0.0"})
		}))
		defer srv.Close()
		pointAPIAt(t, srv)
		before := len(clock.Slept())
		_, err := fetchLatestRelease()
		require.NoError(t, err)
		slept := clock.Slept()[before:]
		require.Len(t, slept, 1)
		assert.GreaterOrEqual(t, slept[0], 2*time.Second)
		assert.LessOrEqual(t, slept[0], 3*time.Second)
	})

	t.Run("reset 40 minutes away is returned, not waited", func(t *testing.T) {
		isolateUpdatePaths(t)
		reset := clock.Now().Add(40 * time.Minute).Truncate(time.Second)
		var hits int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 192.0.2.1"}`))
		}))
		defer srv.Close()
		pointAPIAt(t, srv)
		before := len(clock.Slept())
		_, err := fetchLatestRelease()
		require.Error(t, err)
		rl, ok := AsRateLimit(err)
		require.True(t, ok, "want a *RateLimitError, got %v", err)
		assert.True(t, rl.ResetAt.Equal(reset), "ResetAt %v, want %v", rl.ResetAt, reset)
		assert.Contains(t, err.Error(), "rate limit")
		assert.Contains(t, err.Error(), "GITHUB_TOKEN")
		assert.Equal(t, int32(1), atomic.LoadInt32(&hits))
		assert.Empty(t, clock.Slept()[before:])
	})

	t.Run("unknown reset retries with bounded backoff", func(t *testing.T) {
		isolateUpdatePaths(t)
		var hits int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()
		pointAPIAt(t, srv)
		before := len(clock.Slept())
		_, err := fetchLatestRelease()
		_, ok := AsRateLimit(err)
		require.True(t, ok, "want a *RateLimitError, got %v", err)
		assert.Equal(t, int32(1+inlineRateLimitRetries), atomic.LoadInt32(&hits))
		assert.Equal(t, []time.Duration{time.Second, 2 * time.Second}, clock.Slept()[before:])
	})

	t.Run("a plain authenticated 403 is not a rate limit", func(t *testing.T) {
		isolateUpdatePaths(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
		}))
		defer srv.Close()
		pointAPIAt(t, srv)
		allowTokenFor(t, srv)
		t.Setenv("GITHUB_TOKEN", "tok-plain-403")
		_, err := fetchLatestRelease()
		require.Error(t, err)
		_, ok := AsRateLimit(err)
		assert.False(t, ok, "plain authed 403 must not be a rate limit: %v", err)
	})
}

// Item 2: recounting after an upgrade revalidates the /releases listing
// with its ETag. Before the fix the listing was fetched in full (and
// billed) every time, even when /releases/latest answered 304.
func TestCheckForUpdate_ReleasesListingIsConditional(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())

	const latestETag, listETag = `"latest-1"`, `"list-1"`
	latest := Release{TagName: "v1.3.0", HTMLURL: "https://example.invalid/v1.3.0"}
	list := []Release{{TagName: "v1.3.0"}, {TagName: "v1.2.0"}, {TagName: "v1.1.0"}}
	var listFull, listNotModified int32
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", latestETag)
		if r.Header.Get("If-None-Match") == latestETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_ = json.NewEncoder(w).Encode(latest)
	})
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", listETag)
		if r.Header.Get("If-None-Match") == listETag {
			atomic.AddInt32(&listNotModified, 1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		atomic.AddInt32(&listFull, 1)
		_ = json.NewEncoder(w).Encode(list)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	pointAPIAt(t, srv)

	first, err := CheckForUpdate("1.0.0", true)
	require.NoError(t, err)
	assert.Equal(t, 3, first.ReleasesBehind)
	require.Equal(t, int32(1), atomic.LoadInt32(&listFull))

	// The user upgrades to 1.1.0: the release is unchanged (304) and the
	// count is redone, from a revalidated (304) listing.
	second, err := CheckForUpdate("1.1.0", false)
	require.NoError(t, err)
	assert.Equal(t, 2, second.ReleasesBehind)
	assert.Equal(t, int32(1), atomic.LoadInt32(&listFull), "the unchanged listing must not be fetched in full again")
	assert.Equal(t, int32(1), atomic.LoadInt32(&listNotModified), "the listing must be revalidated with If-None-Match")
}

// allowTokenFor lets the test's fake server receive the token, as
// tokenAllowedFor otherwise allows only https://api.github.com.
func allowTokenFor(t *testing.T, srv *httptest.Server) {
	t.Helper()
	orig := tokenAllowedFor
	host := strings.TrimPrefix(srv.URL, "http://")
	tokenAllowedFor = func(u *url.URL) bool { return u.Host == host || orig(u) }
	t.Cleanup(func() { tokenAllowedFor = orig })
}

// Item 3 (security): the token only ever goes to https://api.github.com.
// AGENTDECK_GITHUB_API_BASE_URL (or a test) can point the check at another
// server, which must get an anonymous request. Before the fix the token
// went to whatever apiBaseURL named.
func TestGitHubToken_NeverSentToAnotherHost(t *testing.T) {
	const token = "tok-must-not-leak-3c1e"
	t.Setenv("GITHUB_TOKEN", token)
	var gotAuth atomic.Value
	gotAuth.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "" {
			gotAuth.Store(a)
		}
		if strings.HasSuffix(r.URL.Path, "/releases") {
			_ = json.NewEncoder(w).Encode([]Release{{TagName: "v1.0.0"}})
			return
		}
		_ = json.NewEncoder(w).Encode(Release{TagName: "v1.0.0"})
	}))
	defer srv.Close()
	pointAPIAt(t, srv)

	_, err := fetchLatestRelease()
	require.NoError(t, err)
	_, err = FetchReleaseByTag("1.0.0")
	require.NoError(t, err)
	_, err = fetchRecentReleases(5)
	require.NoError(t, err)
	assert.Equal(t, "", gotAuth.Load(), "a token must never be sent to a host other than api.github.com")

	for _, raw := range []string{"https://api.github.com/repos/x", "https://API.github.com:443/x"} {
		u, _ := url.Parse(raw)
		assert.True(t, tokenAllowedFor(u), raw)
	}
	for _, raw := range []string{"http://api.github.com/x", "https://api.github.com.evil.invalid/x", "https://github.com/x", "https://api.github.com:8443/x", srv.URL} {
		u, _ := url.Parse(raw)
		assert.False(t, tokenAllowedFor(u), raw)
	}
}

// Item 3: a background service with no GITHUB_TOKEN, GH_TOKEN or gh login
// uses a token the user already stored (the CLI wires the agent-deck
// secret store in as the fallback); with none it stays anonymous.
func TestGitHubToken_FallbackSourceIsUsedLast(t *testing.T) {
	isolateUpdatePaths(t)
	clock := useVirtualClock(t, time.Now())
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir()) // no gh
	const token = "tok-from-secret-store"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(Release{TagName: "v2.0.0"})
	}))
	defer srv.Close()
	pointAPIAt(t, srv)
	allowTokenFor(t, srv)

	_, err := fetchLatestRelease()
	require.Error(t, err, "no token source: anonymous and refused")
	_ = clock.Sleep(context.Background(), time.Hour+time.Minute)

	calls := 0
	SetGitHubTokenFallback(func() string { calls++; return token })
	t.Cleanup(func() { SetGitHubTokenFallback(nil) })
	rel, err := fetchLatestRelease()
	require.NoError(t, err)
	assert.Equal(t, "v2.0.0", rel.TagName)
	assert.Equal(t, 1, calls)

	// An env token wins, and the fallback is not consulted.
	t.Setenv("GITHUB_TOKEN", token)
	calls = 0
	_, err = fetchLatestRelease()
	require.NoError(t, err)
	assert.Equal(t, 0, calls)
}

// Item 4 (daemon path): a poll refused with a reset an hour-cache away
// marks the cache, so the next ordinary check after the reset polls
// instead of serving the stale cache until the interval runs out, and no
// check spends a call before the reset.
func TestCheckForUpdate_RateLimitedPollRechecksRightAfterReset(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	origInterval := checkInterval
	checkInterval = time.Hour // deckbox's hourly cache
	t.Cleanup(func() { checkInterval = origInterval })
	clock := useVirtualClock(t, time.Now())

	reset := clock.Now().Add(10 * time.Minute)
	var hits int32
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if clock.Now().Before(reset) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			return
		}
		w.Header().Set("ETag", `"new"`)
		_ = json.NewEncoder(w).Encode(platformRelease("v1.1.0"))
	})
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]Release{platformRelease("v1.1.0")})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	pointAPIAt(t, srv)

	// The hourly cache, written 12 minutes before the release, says 1.0.0.
	require.NoError(t, saveCache(&UpdateCache{CheckedAt: time.Now().Add(-12 * time.Minute), LatestVersion: "1.0.0", CurrentVersion: "1.0.0", ETag: `"old"`}))

	// The nudge's forced check is refused.
	_, err := CheckForUpdate("1.0.0", true)
	_, ok := AsRateLimit(err)
	require.True(t, ok, "want a rate-limit error, got %v", err)
	require.Equal(t, int32(1), atomic.LoadInt32(&hits))

	// Before the reset an ordinary check does not spend a call.
	clock.Sleep(context.Background(), 5*time.Minute)
	info, err := CheckForUpdate("1.0.0", false)
	require.NoError(t, err)
	assert.False(t, info.Available)
	assert.Equal(t, int32(1), atomic.LoadInt32(&hits), "no poll before the reset")

	// Right after the reset the next ordinary check (the daemon's
	// per-minute installer) polls and finds the release, although the
	// hourly cache is only 17 minutes old.
	clock.Sleep(context.Background(), 5*time.Minute+rateLimitResetSlack+time.Second)
	info, err = CheckForUpdate("1.0.0", false)
	require.NoError(t, err)
	assert.True(t, info.Available, "the first check after the reset must poll")
	assert.Equal(t, "1.1.0", info.LatestVersion)
	cache, err := loadCache()
	require.NoError(t, err)
	assert.True(t, cache.RecheckAt.IsZero(), "a successful poll clears RecheckAt")
}

// Item 4 (nudge path): CheckWithRetry schedules the next check after the
// reset (or a backoff) and stops on success, at the budget, or at the
// attempt cap.
func TestCheckWithRetry_SchedulesRetryAfterFailure(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)

	t.Run("rate limit waits for the reset, then succeeds", func(t *testing.T) {
		clock := &virtualClock{now: start}
		reset := start.Add(9 * time.Minute)
		calls := 0
		info, attempts, err := CheckWithRetry(context.Background(), func() (*UpdateInfo, error) {
			calls++
			if clock.Now().Before(reset) {
				return nil, &RateLimitError{Status: 403, ResetAt: reset}
			}
			return &UpdateInfo{Available: true, LatestVersion: "1.1.0"}, nil
		}, RetryOptions{Sleep: clock.Sleep, Now: clock.Now})
		require.NoError(t, err)
		assert.True(t, info.Available)
		assert.Equal(t, 2, attempts)
		slept := clock.Slept()
		require.Len(t, slept, 1)
		assert.GreaterOrEqual(t, slept[0], 9*time.Minute+rateLimitResetSlack)
		assert.Less(t, slept[0], 9*time.Minute+rateLimitResetSlack+30*time.Second)
	})

	t.Run("other errors back off", func(t *testing.T) {
		clock := &virtualClock{now: start}
		calls := 0
		_, attempts, err := CheckWithRetry(context.Background(), func() (*UpdateInfo, error) {
			calls++
			if calls < 3 {
				return nil, errors.New("dial tcp: connection refused")
			}
			return &UpdateInfo{}, nil
		}, RetryOptions{Sleep: clock.Sleep, Now: clock.Now})
		require.NoError(t, err)
		assert.Equal(t, 3, attempts)
		assert.Equal(t, []time.Duration{30 * time.Second, time.Minute}, clock.Slept())
	})

	t.Run("bounded by budget", func(t *testing.T) {
		clock := &virtualClock{now: start}
		_, attempts, err := CheckWithRetry(context.Background(), func() (*UpdateInfo, error) {
			return nil, &RateLimitError{Status: 403, ResetAt: clock.Now().Add(50 * time.Minute)}
		}, RetryOptions{Sleep: clock.Sleep, Now: clock.Now, Budget: 70 * time.Minute})
		require.Error(t, err)
		assert.Equal(t, 2, attempts, "the second 50m wait would pass the 70m budget")
	})

	t.Run("bounded by attempts", func(t *testing.T) {
		clock := &virtualClock{now: start}
		_, attempts, err := CheckWithRetry(context.Background(), func() (*UpdateInfo, error) {
			return nil, errors.New("boom")
		}, RetryOptions{Sleep: clock.Sleep, Now: clock.Now, MaxAttempts: 3, Budget: 24 * time.Hour})
		require.Error(t, err)
		assert.Equal(t, 3, attempts)
	})

	t.Run("stops when ctx is done", func(t *testing.T) {
		clock := &virtualClock{now: start}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, attempts, err := CheckWithRetry(ctx, func() (*UpdateInfo, error) {
			return nil, errors.New("boom")
		}, RetryOptions{Sleep: clock.Sleep, Now: clock.Now})
		require.Error(t, err)
		assert.Equal(t, 1, attempts)
	})
}

// Stretch: a release appears while this host's address has spent its
// anonymous budget (reset 4 minutes later). A controller's nudge reaches
// the host at once; the check is refused, the nudge retries after the
// reset, and the host sees the installable release within 5 minutes of
// publishing (deckbox took 28m41s on v1.16.43). The whole HTTP path is
// real: fake GitHub server, update cache, rate-limit headers.
func TestIntegration_ReleaseWhileRateLimited_FlipsWithin5Minutes(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	origInterval := checkInterval
	checkInterval = time.Hour
	t.Cleanup(func() { checkInterval = origInterval })
	clock := useVirtualClock(t, time.Now())

	published := clock.Now()
	reset := published.Add(4 * time.Minute)
	var refused, served int32
	limited := func(w http.ResponseWriter) bool {
		if clock.Now().Before(reset) {
			atomic.AddInt32(&refused, 1)
			w.Header().Set("X-RateLimit-Limit", "60")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 192.0.2.7. (But here's the good news: Authenticated requests get a higher rate limit.)"}`))
			return true
		}
		atomic.AddInt32(&served, 1)
		return false
	}
	newRel := platformRelease("v1.16.44")
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		if limited(w) {
			return
		}
		w.Header().Set("ETag", `"v1.16.44"`)
		_ = json.NewEncoder(w).Encode(newRel)
	})
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		if limited(w) {
			return
		}
		_ = json.NewEncoder(w).Encode([]Release{newRel, platformRelease("v1.16.43")})
	})
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases/tags/v1.16.44", func(w http.ResponseWriter, r *http.Request) {
		if limited(w) {
			return
		}
		_ = json.NewEncoder(w).Encode(newRel)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	pointAPIAt(t, srv)

	// The hourly cache from 12 minutes before publishing says 1.16.43.
	require.NoError(t, saveCache(&UpdateCache{CheckedAt: time.Now().Add(-12 * time.Minute), LatestVersion: "1.16.43", CurrentVersion: "1.16.43", ETag: `"v1.16.43"`}))

	// The nudge arrives 40s after publishing and runs its check with retry,
	// exactly as `update --check-now --trigger nudge` does.
	clock.Sleep(context.Background(), 40*time.Second)
	info, attempts, err := CheckWithRetry(context.Background(), func() (*UpdateInfo, error) {
		return CheckForUpdate("1.16.43", true)
	}, RetryOptions{})
	require.NoError(t, err)
	require.True(t, info.Available, "the nudge must find the release")
	assert.Equal(t, "1.16.44", info.LatestVersion)
	assert.NotEmpty(t, info.DownloadURL)
	assert.GreaterOrEqual(t, attempts, 2, "the first check must have been refused")
	assert.Positive(t, atomic.LoadInt32(&refused))

	// The install fetch goes through too, inside the window.
	rel, err := FetchReleaseByTag(info.LatestVersion)
	require.NoError(t, err)
	assert.Equal(t, "v1.16.44", rel.TagName)

	elapsed := clock.Now().Sub(published)
	t.Logf("flip decided %s after publishing (reset at +%s), %d checks, %d refused", elapsed, reset.Sub(published), attempts, atomic.LoadInt32(&refused))
	assert.LessOrEqual(t, elapsed, 5*time.Minute, "the host must flip within 5 minutes of publishing")
}

// rateLimitedServer answers every request with a primary rate limit
// resetting at reset, counting requests.
func rateLimitedServer(t *testing.T, reset time.Time, hits *int32, onHit func()) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		if onHit != nil {
			onHit()
		}
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Review round 1: the reset mark must hold ordinary checks after an
// upgrade (a cache written by another version is otherwise re-polled) and
// on a host with no cache yet, so a per-minute poller does not spend the
// wait on refusals.
func TestCheckForUpdate_RateLimitMarkHoldsAfterUpgradeAndOnFreshHost(t *testing.T) {
	withUpdateChecksEnabled(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	clock := useVirtualClock(t, time.Now())
	reset := clock.Now().Add(20 * time.Minute)

	for _, tc := range []struct {
		name  string
		seed  *UpdateCache
		check string
	}{
		{"cache written by the previous version", &UpdateCache{CheckedAt: time.Now().Add(-2 * time.Hour), LatestVersion: "1.0.0", CurrentVersion: "0.9.0"}, "1.0.0"},
		{"no cache yet", nil, "1.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateUpdatePaths(t)
			var hits int32
			pointAPIAt(t, rateLimitedServer(t, reset, &hits, nil))
			if tc.seed != nil {
				require.NoError(t, saveCache(tc.seed))
			}
			_, err := CheckForUpdate(tc.check, false)
			_, ok := AsRateLimit(err)
			require.True(t, ok, "want a rate-limit error, got %v", err)
			require.Equal(t, int32(1), atomic.LoadInt32(&hits))
			for i := 0; i < 5; i++ {
				clock.Sleep(context.Background(), time.Minute)
				_, err := CheckForUpdate(tc.check, false)
				require.NoError(t, err)
			}
			assert.Equal(t, int32(1), atomic.LoadInt32(&hits), "ordinary checks before the reset must not poll")
		})
	}
}

// Review round 1: marking the cache must not overwrite a newer answer
// another process saved while this poll was out.
func TestCheckForUpdate_RateLimitMarkKeepsNewerCache(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	require.NoError(t, saveCache(&UpdateCache{CheckedAt: time.Now().Add(-time.Hour), LatestVersion: "1.0.0", CurrentVersion: "1.0.0"}))
	var hits int32
	pointAPIAt(t, rateLimitedServer(t, time.Now().Add(30*time.Minute), &hits, func() {
		// Another process polls successfully while this request is out.
		_ = saveCache(&UpdateCache{CheckedAt: time.Now(), LatestVersion: "1.1.0", CurrentVersion: "1.0.0", ETag: `"other"`})
	}))
	_, err := CheckForUpdate("1.0.0", true)
	_, ok := AsRateLimit(err)
	require.True(t, ok, "want a rate-limit error, got %v", err)
	cache, err := loadCache()
	require.NoError(t, err)
	assert.Equal(t, "1.1.0", cache.LatestVersion, "the other process's newer answer must survive")
	assert.Equal(t, `"other"`, cache.ETag)
	assert.True(t, cache.RecheckAt.After(time.Now()), "a new web answer cannot clear an API refusal")
}

// Review round 1 (security): Go keeps Authorization on a redirect to the
// same host name on another port or to a subdomain; the token must still
// only reach an allowed URL.
func TestGitHubToken_DroppedOnRedirectToAnotherServer(t *testing.T) {
	const token = "tok-redirect-check-7d2a"
	t.Setenv("GITHUB_TOKEN", token)
	var leaked int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			atomic.AddInt32(&leaked, 1)
		}
		_ = json.NewEncoder(w).Encode(Release{TagName: "v3.0.0"})
	}))
	defer other.Close()
	var gotToken int32
	allowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+token {
			atomic.AddInt32(&gotToken, 1)
		}
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	defer allowed.Close()
	pointAPIAt(t, allowed)
	allowTokenFor(t, allowed)

	rel, err := fetchLatestRelease()
	require.NoError(t, err)
	assert.Equal(t, "v3.0.0", rel.TagName)
	assert.Equal(t, int32(1), atomic.LoadInt32(&gotToken), "the allowed server gets the token")
	assert.Equal(t, int32(0), atomic.LoadInt32(&leaked), "the redirect target must not get the token")
}

// Review round 1: an anonymous 403 with no rate-limit signal is a plain
// refusal: no retry, but the error still says how to authenticate.
func TestRateLimit_AnonymousPlain403IsNotRetried(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"Repository access blocked"}`))
	}))
	defer srv.Close()
	pointAPIAt(t, srv)
	for _, fetch := range []func() error{
		func() error { _, err := fetchLatestRelease(); return err },
		func() error { _, err := FetchReleaseByTag("1.0.0"); return err },
	} {
		atomic.StoreInt32(&hits, 0)
		err := fetch()
		require.Error(t, err)
		_, ok := AsRateLimit(err)
		assert.False(t, ok, "no rate-limit signal: %v", err)
		assert.Contains(t, err.Error(), "GITHUB_TOKEN")
		assert.Equal(t, int32(1), atomic.LoadInt32(&hits))
	}
}

func TestRateLimitResetAt_HugeRetryAfterIsCapped(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	h := http.Header{}
	h.Set("Retry-After", "99999999999999999")
	got := rateLimitResetAt(h, now)
	assert.True(t, got.After(now), "a huge Retry-After must not wrap into the past: %v", got)
	assert.LessOrEqual(t, got.Sub(now), 24*time.Hour)
}

// Review round 1 (Claude): RecheckAt is capped at an hour ahead, so a
// clock behind GitHub's or a bogus reset cannot hold checks longer.
func TestCheckForUpdate_RecheckAtIsCappedAtAnHour(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	clock := useVirtualClock(t, time.Now())
	var hits int32
	pointAPIAt(t, rateLimitedServer(t, clock.Now().Add(20*time.Hour), &hits, nil))
	require.NoError(t, saveCache(&UpdateCache{CheckedAt: time.Now().Add(-2 * time.Hour), LatestVersion: "1.0.0", CurrentVersion: "1.0.0"}))
	_, err := CheckForUpdate("1.0.0", true)
	_, ok := AsRateLimit(err)
	require.True(t, ok, "want a rate-limit error, got %v", err)
	cache, err := loadCache()
	require.NoError(t, err)
	assert.LessOrEqual(t, cache.RecheckAt.Sub(clock.Now()), time.Hour)
}

// Review round 2 (Claude): a reset already past by this host's clock (a
// clock ahead of GitHub's) backs off instead of retrying every 2s and
// spending the attempts before the real reset.
func TestCheckWithRetry_PastResetBacksOff(t *testing.T) {
	clock := &virtualClock{now: time.Unix(1_800_000_000, 0)}
	calls := 0
	_, _, err := CheckWithRetry(context.Background(), func() (*UpdateInfo, error) {
		calls++
		if calls < 3 {
			return nil, &RateLimitError{Status: 403, ResetAt: clock.Now().Add(-30 * time.Second)}
		}
		return &UpdateInfo{}, nil
	}, RetryOptions{Sleep: clock.Sleep, Now: clock.Now})
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{30 * time.Second, time.Minute}, clock.Slept())
}

// Review round 2 (Codex): the mark is a read-modify-write under the cache
// write lock, so another writer holding the lock is waited for, and its
// newer answer is seen and kept.
func TestCheckForUpdate_RateLimitMarkWaitsForCacheLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the cache lock is a no-op on Windows")
	}
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	require.NoError(t, saveCache(&UpdateCache{CheckedAt: time.Now().Add(-time.Hour), LatestVersion: "1.0.0", CurrentVersion: "1.0.0"}))
	released := make(chan struct{})
	var wroteUnderLock atomic.Bool
	var hits int32
	pointAPIAt(t, rateLimitedServer(t, time.Now().Add(30*time.Minute), &hits, func() {
		// Another writer takes the lock while this request is out and
		// saves a newer answer just after this process would have re-read.
		unlock := lockCacheWrites()
		go func() {
			time.Sleep(200 * time.Millisecond)
			if c, err := loadCache(); err == nil && !c.RecheckAt.IsZero() {
				wroteUnderLock.Store(true) // the mark did not wait for the lock
			}
			_ = saveCacheLocked(&UpdateCache{CheckedAt: time.Now(), LatestVersion: "1.1.0", CurrentVersion: "1.0.0"})
			unlock()
			close(released)
		}()
	}))
	_, err := CheckForUpdate("1.0.0", true)
	_, ok := AsRateLimit(err)
	require.True(t, ok, "want a rate-limit error, got %v", err)
	<-released
	assert.False(t, wroteUnderLock.Load(), "the mark wrote the cache while another writer held the lock")
	cache, err := loadCache()
	require.NoError(t, err)
	assert.Equal(t, "1.1.0", cache.LatestVersion, "the newer answer saved under the lock must survive the mark")
	assert.True(t, cache.RecheckAt.After(time.Now()), "the newer answer and the hold must both survive")
}

// Review round 3 (Codex): readers take no lock, so a cache write must be
// atomic: a concurrent reader sees the old cache or the new one, never a
// torn or empty file.
func TestSaveCache_ConcurrentReaderNeverSeesTornWrite(t *testing.T) {
	isolateUpdatePaths(t)
	big := make([]string, 4000)
	for i := range big {
		big[i] = fmt.Sprintf("v1.%d.0", i)
	}
	require.NoError(t, saveCache(&UpdateCache{LatestVersion: "1.0.0", RecentTags: big}))
	stop := make(chan struct{})
	var torn int32
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := loadCache(); err != nil {
				atomic.AddInt32(&torn, 1)
			}
		}
	}()
	for i := 0; i < 300; i++ {
		require.NoError(t, saveCache(&UpdateCache{LatestVersion: fmt.Sprintf("1.%d.0", i), RecentTags: big}))
	}
	close(stop)
	wg.Wait()
	assert.Equal(t, int32(0), atomic.LoadInt32(&torn), "a reader saw a partial cache file")
}

// Review round 4 (Codex): /releases/latest answers but the /releases
// listing is refused for the rate limit. The saved cache is right about the
// latest release, but its count (and the publish-window fallback) needs the
// listing, so the next ordinary check after the reset polls again instead
// of waiting out the whole interval.
func TestCheckForUpdate_ListingRateLimitedRechecksAfterReset(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	origInterval := checkInterval
	checkInterval = time.Hour
	t.Cleanup(func() { checkInterval = origInterval })
	clock := useVirtualClock(t, time.Now())
	reset := clock.Now().Add(10 * time.Minute)
	var latestHits, listHits int32
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&latestHits, 1)
		w.Header().Set("ETag", `"l"`)
		if r.Header.Get("If-None-Match") == `"l"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_ = json.NewEncoder(w).Encode(platformRelease("v1.3.0"))
	})
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&listHits, 1)
		if clock.Now().Before(reset) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode([]Release{platformRelease("v1.3.0"), platformRelease("v1.2.0")})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	pointAPIAt(t, srv)

	info, err := CheckForUpdate("1.0.0", true)
	require.NoError(t, err)
	assert.Equal(t, "1.3.0", info.LatestVersion)
	assert.Equal(t, 0, info.ReleasesBehind, "the listing was refused")

	clock.Sleep(context.Background(), 5*time.Minute)
	_, err = CheckForUpdate("1.0.0", false)
	require.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&latestHits), "no poll before the reset")

	clock.Sleep(context.Background(), 5*time.Minute+rateLimitResetSlack+time.Second)
	info, err = CheckForUpdate("1.0.0", false)
	require.NoError(t, err)
	assert.Equal(t, int32(2), atomic.LoadInt32(&latestHits), "the first check after the listing's reset must poll")
	assert.Equal(t, 2, info.ReleasesBehind, "and recount from the listing")
}

// Review round 5 (Codex): a release cached mid-publish (no binary for this
// platform yet) while its listing was refused is fetched in full after the
// reset, so the publish-window fallback runs against the listing instead of
// a 304 keeping the release with no download URL.
func TestCheckForUpdate_IncompleteAnswerIsRefetchedNotRevalidated(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	clock := useVirtualClock(t, time.Now())
	reset := clock.Now().Add(10 * time.Minute)
	publishing := Release{TagName: "v1.3.0", HTMLURL: "https://example.invalid/v1.3.0"} // no assets yet
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1.3.0"`)
		if r.Header.Get("If-None-Match") == `"v1.3.0"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_ = json.NewEncoder(w).Encode(publishing)
	})
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		if clock.Now().Before(reset) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode([]Release{publishing, platformRelease("v1.2.0")})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	pointAPIAt(t, srv)

	_, err := CheckForUpdate("1.0.0", true)
	require.NoError(t, err)

	clock.Sleep(context.Background(), 10*time.Minute+rateLimitResetSlack+time.Second)
	info, err := CheckForUpdate("1.0.0", false)
	require.NoError(t, err)
	assert.Equal(t, "1.3.0", info.PublishingVersion, "the publish-window fallback must run after the reset")
	assert.Equal(t, "1.2.0", info.LatestVersion)
	assert.NotEmpty(t, info.DownloadURL, "an installable release must be offered")
}

// PR #3444 follow-up (F1): a far-future X-RateLimit-Reset (e.g. a timestamp
// sent in milliseconds) must not overflow time.Duration when slack is added
// and turn into negative immediate retries.
func TestCheckWithRetry_FarFutureResetDoesNotOverflow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, resetSecs := range []int64{1_000_000_000_000, 9_000_000_000_000_000_000} {
		t.Run(strconv.FormatInt(resetSecs, 10), func(t *testing.T) {
			h := http.Header{}
			h.Set("X-RateLimit-Reset", strconv.FormatInt(resetSecs, 10))
			at := rateLimitResetAt(h, now)
			clock := &virtualClock{now: now}
			calls := 0
			_, attempts, err := CheckWithRetry(context.Background(), func() (*UpdateInfo, error) {
				calls++
				return nil, &RateLimitError{Status: http.StatusForbidden, ResetAt: at}
			}, RetryOptions{Sleep: clock.Sleep, Now: clock.Now})
			require.Error(t, err)
			assert.Equal(t, 1, attempts, "a reset far beyond the budget must give up immediately, not overflow and retry")
			assert.Equal(t, 1, calls)
			assert.Empty(t, clock.Slept(), "no sleep should occur when wait exceeds budget")
		})
	}
}

// PR #3444 follow-up (F2): when the local clock is ahead of GitHub's (ResetAt
// is already in the past), do not retry in place and still set a 1-minute
// cache hold so ordinary checks do not send 3 refused requests every poll.
func TestRateLimit_PastResetHoldsCacheAndSkipsInlineRetry(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	clock := useVirtualClock(t, time.Unix(1_800_000_000, 0))
	now := clock.Now()

	for _, offset := range []time.Duration{-10 * time.Minute, 0} {
		rl := &RateLimitError{Status: http.StatusForbidden, ResetAt: now.Add(offset)}
		_, retry := inlineRateLimitWait(rl, 0, now)
		assert.False(t, retry, "offset %v: past/current reset must not retry in place", offset)

		hold := recheckAtFor(rl).Sub(now)
		assert.GreaterOrEqual(t, hold, time.Minute, "offset %v: past/current reset must hold cache for at least 1m, got %v", offset, hold)
		assert.LessOrEqual(t, hold, maxRecheckHold, "offset %v: hold must stay within maxRecheckHold", offset)
	}

	// End-to-end: one refused poll with a past reset sends 1 request (no
	// inline retries) and holds subsequent ordinary checks.
	var hits int32
	pointAPIAt(t, rateLimitedServer(t, now.Add(-10*time.Minute), &hits, nil))
	_, err := CheckForUpdate("1.0.0", false)
	_, ok := AsRateLimit(err)
	require.True(t, ok, "want a rate-limit error, got %v", err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&hits), "past reset must not trigger inline retries")

	clock.Sleep(context.Background(), 30*time.Second)
	_, err = CheckForUpdate("1.0.0", false)
	require.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&hits), "ordinary check during hold window must not poll")
}

// PR #3444 follow-up (F3): CheckWithRetry adds bounded jitter to rate-limit
// waits so nudged hosts sharing an IP do not all retry at the exact same instant.
func TestCheckWithRetry_RateLimitWaitHasJitter(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	reset := start.Add(9 * time.Minute)
	minWait := 9*time.Minute + rateLimitResetSlack
	maxWait := minWait + 30*time.Second

	seen := make(map[time.Duration]struct{})
	for i := 0; i < 20; i++ {
		clock := &virtualClock{now: start}
		calls := 0
		_, attempts, err := CheckWithRetry(context.Background(), func() (*UpdateInfo, error) {
			calls++
			if calls == 1 {
				return nil, &RateLimitError{Status: http.StatusForbidden, ResetAt: reset}
			}
			return &UpdateInfo{Available: true, LatestVersion: "1.1.0"}, nil
		}, RetryOptions{Sleep: clock.Sleep, Now: clock.Now})
		require.NoError(t, err)
		require.Equal(t, 2, attempts)
		slept := clock.Slept()
		require.Len(t, slept, 1)
		assert.GreaterOrEqual(t, slept[0], minWait, "wait must be at least reset+slack")
		assert.LessOrEqual(t, slept[0], maxWait, "jitter must stay bounded")
		seen[slept[0]] = struct{}{}
	}
	assert.Greater(t, len(seen), 1, "rate-limit retries must include jitter rather than waking every host at the exact same instant")
}
