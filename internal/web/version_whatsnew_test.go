package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// withBuildInfo sets the package build info for one test.
func withBuildInfo(t *testing.T, version, date string) {
	t.Helper()
	SetBuildInfo(version, date)
	t.Cleanup(func() { SetBuildInfo("", "") })
}

func getJSON(t *testing.T, srv *Server, path string, out any) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, path, nil))
	if out != nil && rr.Code == http.StatusOK {
		if err := json.Unmarshal(rr.Body.Bytes(), out); err != nil {
			t.Fatalf("decoding %s: %v: %s", path, err, rr.Body.String())
		}
	}
	return rr
}

func newVersionTestServer(t *testing.T) *Server {
	t.Helper()
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}
	srv.updateInfoLoader = func(string) (*update.UpdateInfo, error) { return nil, nil }
	srv.remoteVersionLoader = func() map[string]session.RemoteVersionState { return nil }
	return srv
}

func TestSettingsReportsReleaseVersionAndBuildDate(t *testing.T) {
	withBuildInfo(t, "v1.16.41", "2026-11-28T09:12:00Z")
	srv := newVersionTestServer(t)
	var got map[string]any
	if rr := getJSON(t, srv, "/api/settings", &got); rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	if got["version"] != "1.16.41" {
		t.Errorf("version = %v, want 1.16.41", got["version"])
	}
	if got["buildDate"] != "2026-11-28" {
		t.Errorf("buildDate = %v, want 2026-11-28", got["buildDate"])
	}
	if got["latestVersion"] != "" || got["updateAvailable"] != false {
		t.Errorf("no cache: latestVersion=%v updateAvailable=%v, want \"\" false", got["latestVersion"], got["updateAvailable"])
	}
}

func TestSettingsLatestVersionFromLocalUpdateCache(t *testing.T) {
	withBuildInfo(t, "1.16.41", "")
	srv := newVersionTestServer(t)
	var asked string
	srv.updateInfoLoader = func(current string) (*update.UpdateInfo, error) {
		asked = current
		return &update.UpdateInfo{CurrentVersion: current, LatestVersion: "1.16.42", Available: true}, nil
	}
	var got SettingsResponse
	getJSON(t, srv, "/api/settings", &got)
	if asked != "1.16.41" {
		t.Errorf("cache asked for %q, want 1.16.41", asked)
	}
	if got.LatestVersion != "1.16.42" || !got.UpdateAvailable {
		t.Errorf("latestVersion=%q updateAvailable=%v, want 1.16.42 true", got.LatestVersion, got.UpdateAvailable)
	}

	srv.updateInfoLoader = func(current string) (*update.UpdateInfo, error) {
		return &update.UpdateInfo{CurrentVersion: current, LatestVersion: "1.16.41"}, nil
	}
	got = SettingsResponse{}
	getJSON(t, srv, "/api/settings", &got)
	if got.LatestVersion != "1.16.41" || got.UpdateAvailable {
		t.Errorf("same version: latestVersion=%q updateAvailable=%v, want 1.16.41 false", got.LatestVersion, got.UpdateAvailable)
	}
}

func TestHealthzVersionUsesReleaseVersion(t *testing.T) {
	withBuildInfo(t, "v1.16.41", "")
	srv := newVersionTestServer(t)
	var got map[string]any
	getJSON(t, srv, "/healthz", &got)
	if got["version"] != "1.16.41" {
		t.Errorf("healthz version = %v, want 1.16.41", got["version"])
	}
}

const whatsNewFixture = `# Changelog

## [Unreleased]

- next

## [1.16.41] - 2026-11-28

### Highlights

- Kimi Code is a built-in tool (thanks @astepanov83), and the web UI has a read-only Chat view next to Terminal (thanks @ckjeter) (see New features).
- ` + "`agent-deck needs-me`" + ` lists **every** session waiting for you, see [docs](https://x.y) (#3170).

### Fixes

- detail (#1)

## [1.16.40] - 2026-11-22

### Fixes

- forty fix (#2, @a)

## [1.16.39] - 2026-11-15

- thirty-nine

## [1.16.38] - 2026-11-07

- thirty-eight

## [1.16.37] - 2026-11-01

- thirty-seven

## [1.16.36] - 2026-10-25

- thirty-six

## [1.16.35] - 2026-10-18

- thirty-five
`

func TestWhatsNewCurrentVersionOnly(t *testing.T) {
	withBuildInfo(t, "1.16.41", "")
	srv := newVersionTestServer(t)
	srv.changelog = func() string { return whatsNewFixture }
	var got WhatsNewResponse
	if rr := getJSON(t, srv, "/api/whats-new", &got); rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	if got.Version != "1.16.41" || len(got.Entries) != 1 {
		t.Fatalf("got %+v, want one 1.16.41 entry", got)
	}
	e := got.Entries[0]
	if e.Version != "1.16.41" || e.Date != "2026-11-28" {
		t.Errorf("entry = %+v", e)
	}
	want := []string{
		"Kimi Code is a built-in tool, and the web UI has a read-only Chat view next to Terminal.",
		"agent-deck needs-me lists every session waiting for you, see docs.",
	}
	if strings.Join(e.Items, "\n") != strings.Join(want, "\n") {
		t.Errorf("items =\n%q\nwant\n%q", e.Items, want)
	}
	for _, it := range e.Items {
		for _, bad := range []string{"**", "`", "](", "@", "#", "(see "} {
			if strings.Contains(it, bad) {
				t.Errorf("item %q still contains %q", it, bad)
			}
		}
	}
}

func TestWhatsNewSinceNewestFirstMaxFive(t *testing.T) {
	withBuildInfo(t, "1.16.41", "")
	srv := newVersionTestServer(t)
	srv.changelog = func() string { return whatsNewFixture }

	var got WhatsNewResponse
	getJSON(t, srv, "/api/whats-new?since=1.16.39", &got)
	var versions []string
	for _, e := range got.Entries {
		versions = append(versions, e.Version)
	}
	if strings.Join(versions, ",") != "1.16.41,1.16.40" {
		t.Errorf("since=1.16.39 versions = %v, want 1.16.41,1.16.40", versions)
	}
	if len(got.Entries) == 2 && strings.Join(got.Entries[1].Items, "|") != "forty fix" {
		t.Errorf("1.16.40 items = %q", got.Entries[1].Items)
	}

	got = WhatsNewResponse{}
	getJSON(t, srv, "/api/whats-new?since=v1.16.30", &got)
	versions = nil
	for _, e := range got.Entries {
		versions = append(versions, e.Version)
	}
	if strings.Join(versions, ",") != "1.16.41,1.16.40,1.16.39,1.16.38,1.16.37" {
		t.Errorf("since=1.16.30 versions = %v, want the newest five", versions)
	}

	got = WhatsNewResponse{}
	getJSON(t, srv, "/api/whats-new?since=1.16.41", &got)
	if got.Entries == nil || len(got.Entries) != 0 {
		t.Errorf("since=current: entries = %#v, want []", got.Entries)
	}
}

func TestWhatsNewUnknownVersionIsEmpty(t *testing.T) {
	for _, v := range []string{"dev", "9.9.9"} {
		withBuildInfo(t, v, "")
		srv := newVersionTestServer(t)
		srv.changelog = func() string { return whatsNewFixture }
		rr := getJSON(t, srv, "/api/whats-new", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d", v, rr.Code)
		}
		if !strings.Contains(rr.Body.String(), `"entries":[]`) {
			t.Errorf("%s: body %s, want entries []", v, rr.Body.String())
		}
	}
}

func TestWhatsNewUsesEmbeddedChangelogByDefault(t *testing.T) {
	withBuildInfo(t, "1.16.41", "")
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	var got WhatsNewResponse
	getJSON(t, srv, "/api/whats-new?since=1.16.40", &got)
	if len(got.Entries) == 0 || got.Entries[0].Version != "1.16.41" || len(got.Entries[0].Items) == 0 {
		t.Fatalf("embedded changelog gave %+v", got)
	}
}

func TestWhatsNewRequiresAuthorization(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: "secret"})
	rr := getJSON(t, srv, "/api/whats-new", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rr.Code)
	}
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodPost, "/api/whats-new", nil))
	if rr.Code < 400 {
		t.Fatalf("POST status = %d", rr.Code)
	}
}

func TestRemotesCarryCachedVersionAndOutdated(t *testing.T) {
	withBuildInfo(t, "1.16.41", "")
	checked := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	srv := NewServer(Config{RemoteFleet: &fakeRemoteFleetLoader{snapshot: session.RemoteFleetSnapshot{
		Remotes: []session.RemoteFleetRemote{{Name: "old"}, {Name: "same"}, {Name: "unknown"}, {Name: "devbox"}},
	}}})
	calls := 0
	srv.remoteVersionLoader = func() map[string]session.RemoteVersionState {
		calls++
		return map[string]session.RemoteVersionState{
			"old":    {Version: "1.16.39", Found: true, CheckedAt: checked},
			"same":   {Version: "1.16.41", Found: true, CheckedAt: checked},
			"devbox": {Version: "development build", Found: true, CheckedAt: checked},
		}
	}
	rr := getJSON(t, srv, "/api/remotes", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	if calls != 1 {
		t.Errorf("version loader called %d times, want 1", calls)
	}
	var body struct {
		Remotes []map[string]any `json:"remotes"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	byName := map[string]map[string]any{}
	for _, r := range body.Remotes {
		byName[r["name"].(string)] = r
	}
	if r := byName["old"]; r["version"] != "1.16.39" || r["outdated"] != true || r["versionCheckedAt"] != "2026-11-29T08:00:00Z" {
		t.Errorf("old = %v", r)
	}
	if r := byName["same"]; r["version"] != "1.16.41" || r["outdated"] != false {
		t.Errorf("same = %v", r)
	}
	if r := byName["unknown"]; r["version"] != "" || r["outdated"] != false {
		t.Errorf("unknown = %v", r)
	}
	if _, ok := byName["unknown"]["versionCheckedAt"]; ok {
		t.Errorf("unknown carries versionCheckedAt: %v", byName["unknown"])
	}
	if r := byName["devbox"]; r["outdated"] != false {
		t.Errorf("devbox (unparseable version) marked outdated: %v", r)
	}
}

// TestPseudoVersionsAreNotReleases: a local build reports a Go pseudo
// version ("1.16.42-0.20261129094136-b0321b21547d+dirty"). It is a dev
// build: never "update available", and never a comparable version for
// /api/whats-new or the cache's latestVersion (review: Codex r1).
func TestPseudoVersionsAreNotReleases(t *testing.T) {
	for _, v := range []string{
		"1.16.42-0.20261129094136-b0321b21547d+dirty",
		"v1.16.42-0.20261129094136-b0321b21547d",
		"0.0.0-20261129094136-abcdef123456",
		"1.16.41+dirty",
		"1.16.41-5-gabc1234-dirty",
		"v1.16.41-12-g0123abcd",
	} {
		if isComparableVersion(v) {
			t.Errorf("isComparableVersion(%q) = true, want false (pseudo/dirty build)", v)
		}
	}
	for _, v := range []string{"1.16.41", "v1.16.41", "1.17.0-rc1"} {
		if !isComparableVersion(v) {
			t.Errorf("isComparableVersion(%q) = false, want true", v)
		}
	}

	withBuildInfo(t, "1.16.42-0.20261129094136-b0321b21547d+dirty", "")
	srv := newVersionTestServer(t)
	srv.updateInfoLoader = func(current string) (*update.UpdateInfo, error) {
		return &update.UpdateInfo{CurrentVersion: current, LatestVersion: "1.16.42", Available: true}, nil
	}
	var got SettingsResponse
	getJSON(t, srv, "/api/settings", &got)
	if got.UpdateAvailable {
		t.Errorf("a pseudo-version build says updateAvailable (latest %q)", got.LatestVersion)
	}
}
