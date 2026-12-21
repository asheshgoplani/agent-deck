package update

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #3729: version discovery (and release fetch for install) must succeed via
// the non-API releases/latest redirect + checksums.txt even when the GitHub
// REST API returns 403 rate limit on a busy shared IP.
func TestCheckForUpdate_VersionDiscoverySucceedsWhenRESTAPIReturns403(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())

	reset := time.Now().Add(45 * time.Minute).Truncate(time.Second)
	var apiHits int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&apiHits, 1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 192.0.2.1"}`))
	}))
	defer apiSrv.Close()
	pointAPIAt(t, apiSrv)

	assetName := fmt.Sprintf("agent-deck_1.17.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	checksumsBody := fmt.Sprintf("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  %s\n", assetName)

	var webSrv *httptest.Server
	var checksumsHits int32
	mux := http.NewServeMux()
	mux.HandleFunc("/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://github.com/"+GitHubRepo+"/releases/tag/v1.17.0", http.StatusFound)
	})
	mux.HandleFunc("/"+GitHubRepo+"/releases/download/v1.17.0/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&checksumsHits, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(checksumsBody))
	})
	webSrv = httptest.NewServer(mux)
	defer webSrv.Close()
	routeReleaseFixtures(t, webSrv, apiSrv)

	info, err := CheckForUpdate("1.16.43", true)
	require.NoError(t, err, "version discovery must succeed when REST API returns 403")
	assert.True(t, info.Available)
	assert.Equal(t, "1.17.0", info.LatestVersion)
	assert.Equal(t, "https://github.com/"+GitHubRepo+"/releases/download/v1.17.0/"+assetName, info.DownloadURL)
	assert.Equal(t, "https://github.com/"+GitHubRepo+"/releases/tag/v1.17.0", info.ReleaseURL)

	// A forced re-check when the redirect tag still matches the cached version
	// hits neither checksums.txt nor the REST API.
	apiBefore := atomic.LoadInt32(&apiHits)
	csBefore := atomic.LoadInt32(&checksumsHits)
	info2, err := CheckForUpdate("1.16.43", true)
	require.NoError(t, err)
	assert.Equal(t, "1.17.0", info2.LatestVersion)
	assert.Equal(t, apiBefore, atomic.LoadInt32(&apiHits), "unchanged redirect tag must not touch REST API")
	assert.Equal(t, csBefore, atomic.LoadInt32(&checksumsHits), "unchanged redirect tag must not re-fetch checksums.txt")

	rel, err := FetchReleaseByTag("1.17.0")
	require.NoError(t, err, "FetchReleaseByTag must also succeed via web checksums.txt when REST API returns 403")
	assert.Equal(t, "v1.17.0", rel.TagName)
	assert.Equal(t, "https://github.com/"+GitHubRepo+"/releases/download/v1.17.0/"+assetName, GetAssetURLForPlatform(rel, runtime.GOOS, runtime.GOARCH))
	assert.Equal(t, "https://github.com/"+GitHubRepo+"/releases/download/v1.17.0/checksums.txt", GetChecksumsURL(rel))

	latestRel, err := FetchLatestRelease()
	require.NoError(t, err, "FetchLatestRelease must also succeed via web discovery when REST API returns 403")
	assert.Equal(t, "v1.17.0", latestRel.TagName)
}

// #3729: even if checksums.txt is unavailable (404) AND the REST API returns
// 403, version discovery from the releases/latest redirect still succeeds.
func TestCheckForUpdate_WebRedirectOnlySucceedsWhenChecksumsAndAPIFail(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())

	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer apiSrv.Close()
	pointAPIAt(t, apiSrv)

	var webSrv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/"+GitHubRepo+"/releases/tag/v1.18.0", http.StatusFound)
	})
	webSrv = httptest.NewServer(mux)
	defer webSrv.Close()
	routeReleaseFixtures(t, webSrv, apiSrv)

	info, err := CheckForUpdate("1.17.0", true)
	require.NoError(t, err)
	assert.False(t, info.Available)
	assert.Equal(t, "1.18.0", info.PublishingVersion)
	assert.Equal(t, "1.18.0", info.LatestVersion)
	assert.Equal(t, "https://github.com/"+GitHubRepo+"/releases/tag/v1.18.0", info.ReleaseURL)
}

// #3729 security: web discovery strictly validates redirect host/scheme/path
// and tag syntax, never follows cross-host redirects, and never leaks auth
// tokens to web endpoints. Exercised through exported CheckForUpdate and
// FetchReleaseByTag so this file also compiles cleanly on unmodified main.
func TestWebDiscovery_SecurityRedirectAndTagValidation(t *testing.T) {
	isolateUpdatePaths(t)
	withUpdateChecksEnabled(t)
	t.Setenv("GITHUB_TOKEN", "tok-must-never-reach-web")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())

	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer apiSrv.Close()
	pointAPIAt(t, apiSrv)

	var evilHits int32
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&evilHits, 1)
		_, _ = w.Write([]byte("deadbeef  agent-deck_9.9.9_linux_amd64.tar.gz\n"))
	}))
	defer evilSrv.Close()

	var currentLoc atomic.Value
	var sawAuth int32
	var webSrv *httptest.Server
	webMux := http.NewServeMux()
	webMux.HandleFunc("/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			atomic.AddInt32(&sawAuth, 1)
		}
		loc, _ := currentLoc.Load().(string)
		w.Header().Set("Location", loc)
		w.WriteHeader(http.StatusFound)
	})
	webMux.HandleFunc("/"+GitHubRepo+"/releases/download/v1.17.0/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			atomic.AddInt32(&sawAuth, 1)
		}
		http.Redirect(w, r, evilSrv.URL+"/checksums.txt", http.StatusFound)
	})
	webSrv = httptest.NewServer(webMux)
	defer webSrv.Close()
	routeReleaseFixtures(t, webSrv, apiSrv)

	unsafeLocations := []struct {
		name string
		loc  string
	}{
		{"empty location", ""},
		{"cross-host redirect", evilSrv.URL + "/" + GitHubRepo + "/releases/tag/v9.9.9"},
		{"evil domain", "https://evil.example/" + GitHubRepo + "/releases/tag/v9.9.9"},
		{"scheme mismatch", "https://127.0.0.1/" + GitHubRepo + "/releases/tag/v9.9.9"},
		{"wrong port", "http://127.0.0.1:1/" + GitHubRepo + "/releases/tag/v9.9.9"},
		{"query injection", "https://github.com/" + GitHubRepo + "/releases/tag/v9.9.9?foo=bar"},
		{"fragment injection", "https://github.com/" + GitHubRepo + "/releases/tag/v9.9.9#frag"},
		{"extra path segment", "https://github.com/" + GitHubRepo + "/releases/tag/v9.9.9/extra"},
		{"path traversal", "https://github.com/" + GitHubRepo + "/releases/tag/v9.9.9/../../evil"},
		{"invalid semver", "https://github.com/" + GitHubRepo + "/releases/tag/not-a-semver"},
		{"double dot tag", "https://github.com/" + GitHubRepo + "/releases/tag/v1..2"},
		{"wrong repository", "https://github.com/other/repo/releases/tag/v9.9.9"},
	}
	for _, tc := range unsafeLocations {
		t.Run(tc.name, func(t *testing.T) {
			isolateUpdatePaths(t)
			currentLoc.Store(tc.loc)
			info, err := CheckForUpdate("1.16.0", true)
			require.Error(t, err, "unsafe redirect Location %q must be rejected (not accepted as v9.9.9)", tc.loc)
			assert.NotEqual(t, "9.9.9", info.LatestVersion)
		})
	}

	// Cross-host redirect on checksums.txt must also be refused without contacting evilSrv.
	_, err := FetchReleaseByTag("1.17.0")
	require.Error(t, err, "cross-host redirect on checksums.txt must fail")
	assert.Equal(t, int32(0), atomic.LoadInt32(&evilHits), "untrusted redirect target must never be contacted")
	assert.Equal(t, int32(0), atomic.LoadInt32(&sawAuth), "GITHUB_TOKEN must never be sent to web endpoints")
}

// #3729: end-to-end check inside internal/update showing that invalidating a
// fresh hourly cache causes the daemon's Installer to see the new release on
// its very next tick and install.
func TestInvalidateCache_NextDaemonTickSeesReleaseAndInstalls(t *testing.T) {
	withUpdateChecksEnabled(t)
	isolateUpdatePaths(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	origInterval := checkInterval
	checkInterval = time.Hour
	t.Cleanup(func() { checkInterval = origInterval })

	rel := platformRelease("v1.2.0")
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		_ = jsonEncode(w, rel)
	})
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		_ = jsonEncode(w, []Release{rel})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	pointAPIAt(t, srv)

	// Seed a fresh hourly cache claiming 1.1.0 is the latest.
	require.NoError(t, saveCache(&UpdateCache{
		CheckedAt:      time.Now(),
		LatestVersion:  "1.1.0",
		CurrentVersion: "1.1.0",
	}))

	ticks := make(chan time.Time)
	handled := make(chan struct{})
	var installs atomic.Int32
	inst := &Installer{
		Exe:            "/tmp/fake-agent-deck",
		RunningVersion: "1.1.0",
		Trigger:        "web",
		Enabled:        func() bool { return true },
		Pending:        func() bool { return false },
		Install: func(context.Context, string, string) (string, error) {
			installs.Add(1)
			return "ok", nil
		},
		ticks:   ticks,
		handled: handled,
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); inst.Run(ctx) }()

	// Tick 1 (before nudge): fresh hourly cache says 1.1.0 -> no install.
	t0 := time.Now()
	ticks <- t0
	<-handled
	assert.Equal(t, int32(0), installs.Load(), "fresh cache must suppress install before nudge")

	// Nudge arrives and invalidates the cached latest.
	InvalidateCache()

	// Tick 2 (1 minute later): cache is gone -> polls live, sees 1.2.0, installs!
	ticks <- t0.Add(RecheckInterval)
	<-handled
	cancel()
	wg.Wait()
	assert.Equal(t, int32(1), installs.Load(), "next daemon tick after InvalidateCache must install")
}

func jsonEncode(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(v)
}
