package update

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Regression for #1150: `agent-deck update` sent every GitHub releases API
// call anonymously, so once the shared anonymous limit (60/h) was spent it
// failed with a bare "GitHub API returned status 403". Every release fetch
// must authenticate with GITHUB_TOKEN, GH_TOKEN or `gh auth token` when one is
// available, and an anonymous 403 must tell the user how to authenticate.
func TestRegression_Issue1150_ReleaseFetchesAuthenticate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gh shell script requires a POSIX shell")
	}
	const token = "tok-issue1150"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		rel := Release{TagName: "v1.7.4"}
		if strings.HasSuffix(r.URL.Path, "/releases") {
			_ = json.NewEncoder(w).Encode([]Release{rel})
			return
		}
		_ = json.NewEncoder(w).Encode(rel)
	}))
	defer srv.Close()
	origURL := apiBaseURL
	apiBaseURL = srv.URL
	t.Cleanup(func() { apiBaseURL = origURL })
	// The token goes only to api.github.com; opt this fake server in.
	allowTokenFor(t, srv)

	fetches := []struct {
		name  string
		fetch func() error
	}{
		{"recent releases", func() error { _, err := fetchRecentReleases(5); return err }},
		{"latest release", func() error { _, err := fetchLatestRelease(); return err }},
		{"release by tag", func() error { _, err := FetchReleaseByTag("1.7.4"); return err }},
	}
	// Each source sets up the environment the token comes from; "" = none.
	sources := []struct {
		name  string
		setup func(t *testing.T)
		auth  bool
	}{
		{"GITHUB_TOKEN", func(t *testing.T) { t.Setenv("GITHUB_TOKEN", token) }, true},
		{"GH_TOKEN", func(t *testing.T) { t.Setenv("GH_TOKEN", token) }, true},
		{"gh auth token", func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\necho "+token+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
		}, true},
		{"anonymous", func(t *testing.T) {}, false},
	}
	for _, src := range sources {
		for _, f := range fetches {
			t.Run("issue1150 "+src.name+" "+f.name, func(t *testing.T) {
				isolateUpdatePaths(t)
				t.Setenv("GITHUB_TOKEN", "")
				t.Setenv("GH_TOKEN", "")
				t.Setenv("PATH", t.TempDir()) // no gh unless the source installs one
				src.setup(t)
				err := f.fetch()
				if src.auth {
					if err != nil {
						t.Fatalf("fetch with a token from %s failed (request not authenticated?): %v", src.name, err)
					}
					return
				}
				if err == nil {
					t.Fatal("anonymous fetch unexpectedly succeeded against a server that 403s anonymous calls")
				}
				msg := err.Error()
				if !strings.Contains(msg, "rate limit") || !strings.Contains(msg, "GITHUB_TOKEN") {
					t.Errorf("anonymous 403 must explain the rate limit and how to authenticate; got %q", msg)
				}
			})
		}
	}
}
