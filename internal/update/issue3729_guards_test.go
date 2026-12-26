package update

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Route canonical HTTPS URLs to in-process fixtures. Keep Host, URL and
// redirect handling intact, including in the cloned resumable transport.
func routeReleaseFixtures(t *testing.T, web, api *httptest.Server) {
	t.Helper()
	prev, base := http.DefaultTransport, apiBaseURL
	apiBaseURL = "https://api.github.com"
	tr := &http.Transport{DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		dst := web
		if addr == "api.github.com:443" {
			dst = api
		}
		if dst == nil {
			return nil, fmt.Errorf("unexpected request to %s", addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, dst.Listener.Addr().String())
	}}
	tr.DialContext = tr.DialTLSContext
	http.DefaultTransport = tr
	t.Cleanup(func() { tr.CloseIdleConnections(); http.DefaultTransport, apiBaseURL = prev, base })
}

const fixtureRelease = "https://github.com/" + GitHubRepo + "/releases/download/v1.2.3/"

func TestReleaseDiscoveryIgnoresWebOverride(t *testing.T) {
	for _, base := range []string{"http://github.com", "https://elsewhere.invalid", "https://github.com/other/repo"} {
		t.Run(base, func(t *testing.T) {
			withUpdateChecksEnabled(t)
			isolateUpdatePaths(t)
			t.Setenv("AGENTDECK_GITHUB_WEB_BASE_URL", base)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "latest") {
					http.Redirect(w, r, "/"+GitHubRepo+"/releases/tag/v1.2.3", 302)
					return
				}
				w.WriteHeader(404)
			}))
			defer srv.Close()
			routeReleaseFixtures(t, srv, nil)
			info, err := CheckForUpdate("1.2.3", true)
			require.NoError(t, err)
			require.Equal(t, "https://github.com/"+GitHubRepo+"/releases/tag/v1.2.3", info.ReleaseURL)
		})
	}
}

func TestReleaseDownloadRedirects(t *testing.T) {
	for _, name := range []string{"checksums.txt", "agent-deck_1.2.3_linux_amd64.tar.gz"} {
		for _, dest := range []string{"https://github.com/other/repo/releases/download/v1.2.3/", "https://other.invalid/", "https://raw.githubusercontent.com/", "https://release-assets.githubusercontent.com/"} {
			t.Run(name+"/"+dest, func(t *testing.T) {
				var hits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Host == "github.com" && strings.HasPrefix(r.URL.Path, "/"+GitHubRepo+"/") {
						http.Redirect(w, r, dest+name+"?sig=test", 302)
						return
					}
					hits.Add(1)
					if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
						t.Error("credential on redirect")
					}
					fmt.Fprint(w, "data")
				}))
				defer srv.Close()
				routeReleaseFixtures(t, srv, nil)
				data, err := downloadBytes(context.Background(), fixtureRelease+name, fastTuning(), nil)
				if strings.Contains(dest, "release-assets.") {
					require.NoError(t, err)
					require.Equal(t, "data", string(data))
					return
				}
				require.Zero(t, hits.Load(), "disallowed target contacted")
				require.Error(t, err)
			})
		}
	}
}

func TestReleaseDiscoveryHold(t *testing.T) {
	for _, mode := range []string{"missing", "outage", "listing", "nonempty", "invalidate", "detail"} {
		t.Run(mode, func(t *testing.T) {
			withUpdateChecksEnabled(t)
			isolateUpdatePaths(t)
			t.Setenv("PATH", t.TempDir())
			t.Setenv("GITHUB_TOKEN", "")
			t.Setenv("GH_TOKEN", "")
			clock := useVirtualClock(t, time.Now())
			reset := clock.Now().Add(45 * time.Minute)
			var hits int32
			api := rateLimitedServer(t, reset, &hits, nil)
			web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode != "outage" && strings.HasSuffix(r.URL.Path, "/latest") {
					http.Redirect(w, r, "/"+GitHubRepo+"/releases/tag/v1.2.3", 302)
					return
				}
				if mode == "listing" || mode == "nonempty" {
					fmt.Fprintf(w, "%064d  agent-deck_1.2.3_%s_%s.tar.gz\n", 1, runtime.GOOS, runtime.GOARCH)
					return
				}
				w.WriteHeader(404)
			}))
			defer web.Close()
			routeReleaseFixtures(t, web, api)
			if mode == "nonempty" || mode == "invalidate" || mode == "detail" {
				require.NoError(t, saveCache(&UpdateCache{LatestVersion: "1.2.0", CurrentVersion: "1.2.0", CheckedAt: clock.Now(), RecheckAt: reset}))
				switch mode {
				case "nonempty":
					info, err := CheckForUpdate("1.2.0", false)
					require.NoError(t, err)
					require.Equal(t, "1.2.3", info.LatestVersion)
				case "invalidate":
					InvalidateCache()
					_, _ = CheckForUpdate("1.2.0", true)
				case "detail":
					_, _ = FetchReleaseByTag("v1.2.3")
					_, _ = FetchLatestRelease()
				}
				require.Zero(t, atomic.LoadInt32(&hits))
			} else {
				for range 5 {
					info, err := CheckForUpdate("1.2.0", false)
					if mode == "missing" {
						require.NoError(t, err)
						require.Equal(t, "1.2.3", info.LatestVersion)
					}
					if mode == "listing" {
						require.NoError(t, err)
						require.True(t, info.Available)
					}
					_ = clock.Sleep(context.Background(), time.Minute)
				}
				require.Equal(t, int32(1), atomic.LoadInt32(&hits), "API requests across five checks")
			}
			cache, err := loadCache()
			require.NoError(t, err)
			require.False(t, cache.RecheckAt.Before(reset))
		})
	}
}

func TestReleaseDiscoveryRejectsOtherRepoChecksum(t *testing.T) {
	isolateUpdatePaths(t)
	var other atomic.Int32
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/"+GitHubRepo+"/") {
			http.Redirect(w, r, "/other/repo/releases/download/v1.2.3/checksums.txt", 302)
			return
		}
		other.Add(1)
		fmt.Fprint(w, "deadbeef  asset.tar.gz\n")
	}))
	defer web.Close()
	routeReleaseFixtures(t, web, nil)
	_, err := FetchReleaseByTag("1.2.3")
	require.Zero(t, other.Load())
	require.Error(t, err)
}

// Keep the resumable client and verifier on their real URL and redirect paths.
func releaseFixtureServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.StripPrefix("/"+GitHubRepo+"/releases/download/v1.2.3", handler))
	routeReleaseFixtures(t, srv, nil)
	return srv
}

func TestReleaseDownloadRejectsUntrustedInitialURL(t *testing.T) {
	for _, raw := range []string{"http://github.com/" + GitHubRepo + "/releases/download/v1.2.3/x", "https://elsewhere.invalid/x", "https://github.com/other/repo/releases/download/v1.2.3/x", "https://release-assets.githubusercontent.com/x"} {
		t.Run(raw, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "unexpected") }))
			defer srv.Close()
			routeReleaseFixtures(t, srv, nil)
			_, err := downloadBytes(context.Background(), raw, fastTuning(), nil)
			require.Error(t, err)
		})
	}
}

func TestReleaseDiscoveryDetailRefusalAlsoHolds(t *testing.T) {
	for _, first := range []string{"latest", "tag"} {
		t.Run(first, func(t *testing.T) {
			isolateUpdatePaths(t)
			t.Setenv("PATH", t.TempDir())
			var hits int32
			reset := time.Now().Add(45 * time.Minute)
			api := rateLimitedServer(t, reset, &hits, nil)
			pointAPIAt(t, api)
			if first == "latest" {
				_, _ = FetchLatestRelease()
			} else {
				_, _ = FetchReleaseByTag("v1.2.3")
			}
			_, _ = FetchReleaseByTag("v1.2.3")
			_, _ = FetchLatestRelease()
			require.Equal(t, int32(1), atomic.LoadInt32(&hits))
		})
	}
}

func TestReleaseDownloadRedirectStripsSensitiveHeaders(t *testing.T) {
	first, err := http.NewRequest(http.MethodGet, fixtureRelease+"checksums.txt", nil)
	require.NoError(t, err)
	next, err := http.NewRequest(http.MethodGet, "https://release-assets.githubusercontent.com/download?sig=example", nil)
	require.NoError(t, err)
	for _, key := range []string{"Authorization", "Cookie", "Referer", "Proxy-Authorization"} {
		next.Header.Set(key, "example")
	}
	client := newDownloadClient(fastTuning())
	defer client.CloseIdleConnections()
	require.NotNil(t, client.CheckRedirect)
	require.NoError(t, client.CheckRedirect(next, []*http.Request{first}))
	require.Empty(t, next.Header)
}

func TestReleaseDiscoveryRetriesIncompleteAPIAssets(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/latest") {
			http.Redirect(w, r, "/"+GitHubRepo+"/releases/tag/v1.2.3", 302)
			return
		}
		w.WriteHeader(404)
	}))
	defer web.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/latest") {
			fmt.Fprint(w, `{"tag_name":"v1.2.3"}`)
			return
		}
		fmt.Fprint(w, `[]`)
	}))
	defer api.Close()
	routeReleaseFixtures(t, web, api)
	info, err := CheckForUpdate("1.2.0", true)
	require.NoError(t, err)
	require.False(t, info.Available)
	require.Equal(t, "1.2.3", info.PublishingVersion)
}

func TestReleaseDiscoveryNudgeReservesResetAttempt(t *testing.T) {
	isolateUpdatePaths(t)
	clock := useVirtualClock(t, time.Now())
	reset := clock.Now().Add(45 * time.Minute)
	require.NoError(t, saveCache(&UpdateCache{RecheckAt: reset}))
	got, attempts, err := CheckWithRetry(context.Background(), func() (*UpdateInfo, error) {
		if clock.Now().Before(reset) {
			return &UpdateInfo{PublishingVersion: "1.2.3"}, nil
		}
		return &UpdateInfo{LatestVersion: "1.2.3", Available: true}, nil
	}, RetryOptions{Sleep: clock.Sleep, Now: clock.Now})
	require.NoError(t, err)
	require.True(t, got.Available)
	require.LessOrEqual(t, attempts, 8)
	require.Less(t, clock.Now().Sub(reset), time.Minute)
}

func TestInlineWaitHoldsConcurrentChecker(t *testing.T) {
	for _, retryAfter := range []string{"1", ""} {
		t.Run("retry-after="+retryAfter, func(t *testing.T) {
			isolateUpdatePaths(t)
			clock := useVirtualClock(t, time.Now())
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) == 1 {
					if retryAfter != "" {
						w.Header().Set("Retry-After", retryAfter)
					}
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				fmt.Fprint(w, `{"tag_name":"v1.2.3"}`)
			}))
			defer srv.Close()
			pointAPIAt(t, srv)
			waiting, resume := make(chan time.Duration), make(chan struct{})
			rateLimitSleep = func(ctx context.Context, d time.Duration) error {
				waiting <- d
				<-resume
				return clock.Sleep(ctx, d)
			}
			done := make(chan error, 1)
			go func() { _, err := fetchLatestRelease(); done <- err }()
			select {
			case wait := <-waiting:
				cache, err := loadCache()
				if err != nil || cache.RecheckAt.Before(clock.Now().Add(wait)) {
					t.Errorf("no shared hold for %s wait: cache=%+v err=%v", wait, cache, err)
				}
				_, err = fetchLatestRelease()
				if _, held := AsRateLimit(err); !held || hits.Load() != 1 {
					t.Errorf("second checker during wait: hits=%d error=%v", hits.Load(), err)
				}
				close(resume)
				require.NoError(t, <-done)
				require.Equal(t, int32(2), hits.Load())
			case err := <-done:
				t.Fatalf("no inline retry: %v", err)
			}
		})
	}
}
