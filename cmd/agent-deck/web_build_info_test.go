package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/web"
)

// The web server reports main.Version (no leading "v") and main.BuildDate,
// not debug.ReadBuildInfo's "(devel)"/pseudo version.
func TestInitWebBuildInfoReportsMainVersion(t *testing.T) {
	oldV, oldD := Version, BuildDate
	t.Cleanup(func() { Version, BuildDate = oldV, oldD; web.SetBuildInfo("", "") })
	Version, BuildDate = "v1.16.41", "2026-11-28T10:00:00Z"
	initWebBuildInfo()

	srv := web.NewServer(web.Config{ListenAddr: "127.0.0.1:0"})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Host = "localhost"
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("healthz: %v: %s", err, rr.Body.String())
	}
	if got["version"] != "1.16.41" {
		t.Fatalf("healthz version = %v, want 1.16.41", got["version"])
	}
}

// Release and make builds stamp the build date next to the version.
func TestReleaseBuildsStampBuildDate(t *testing.T) {
	for _, f := range []string{"../../.goreleaser.yml", "../../Makefile"} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "-X main.BuildDate=") {
			t.Errorf("%s does not set -X main.BuildDate", f)
		}
	}
}
