package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

// TestVersionJSONCarriesCachedLatest: `version --json` names the newest
// release from the local update cache, so the Mac app can mark its own core
// outdated without a network call.
func TestVersionJSONCarriesCachedLatest(t *testing.T) {
	var buf bytes.Buffer
	writeVersionJSONWith(&buf, "1.16.41", func(string) (*update.UpdateInfo, error) {
		return &update.UpdateInfo{CurrentVersion: "1.16.41", LatestVersion: "1.16.42", Available: true}, nil
	})
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, buf.String())
	}
	if got["version"] != "1.16.41" || got["latest"] != "1.16.42" || got["update_available"] != true {
		t.Fatalf("got %v, want version 1.16.41, latest 1.16.42, update_available true", got)
	}
	if _, ok := got["features"]; !ok {
		t.Fatalf("features dropped: %v", got)
	}
}

// TestVersionJSONNoCacheOmitsLatest: no cache (or a skipped check) keeps the
// old shape: no latest, update_available false.
func TestVersionJSONNoCacheOmitsLatest(t *testing.T) {
	var buf bytes.Buffer
	writeVersionJSONWith(&buf, "1.16.41", func(string) (*update.UpdateInfo, error) { return nil, nil })
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if _, ok := got["latest"]; ok {
		t.Fatalf("latest present without a cache: %v", got)
	}
	if got["update_available"] != false {
		t.Fatalf("update_available = %v, want false", got["update_available"])
	}
}

// TestVersionJSONDevBuildNoUpdate: a `make` build named by git describe is
// a local build; version --json never says update_available for it.
func TestVersionJSONDevBuildNoUpdate(t *testing.T) {
	var buf bytes.Buffer
	writeVersionJSONWith(&buf, "1.16.41-5-gabc1234-dirty", func(string) (*update.UpdateInfo, error) {
		return &update.UpdateInfo{LatestVersion: "1.16.41", Available: true}, nil
	})
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if got["update_available"] != false {
		t.Fatalf("update_available = %v for a dev build, want false", got["update_available"])
	}
}
