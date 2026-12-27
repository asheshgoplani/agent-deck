package web

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A second client's REST read can land in between two parts of a restore.
// The existing SSE connection still polls on its own two-second ticker.
func TestReviewStaggeredRestore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := conductorArtifactDir()
	reviewOK(t, os.MkdirAll(dir, 0700))
	counted := &reviewCount{MenuDataLoader: &rotatingMenuDataLoader{snapshots: []*MenuSnapshot{ccTestMenu()}}}
	srv := NewServer(Config{MenuData: counted})
	srv.annotationLoader = nil
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	reader := reviewConnect(t, ts, "command-center")
	read := func() string {
		var snap CommandCenterSnapshot
		reviewOK(t, json.Unmarshal([]byte(reviewRead(t, reader, "command-center")), &snap))
		return snap.Conductors[0].CurrentlyWorkingOn
	}
	if read() == "restored" {
		t.Fatal("already present")
	}
	time.Sleep(500 * time.Millisecond)
	stamp := time.Now().Add(-time.Minute).Truncate(time.Second)
	stage := filepath.Join(filepath.Dir(dir), "staging")
	reviewOK(t, os.Mkdir(stage, 0700))
	reviewOK(t, os.WriteFile(filepath.Join(stage, "status.json"), []byte(`{"headline":"restored"}`), 0600))
	project := filepath.Join(dir, "agent-deck")
	// Find a single real filesystem tick, without faking the stat or clock.
	for i := 0; i < 30; i++ {
		req := httptest.NewRequest("GET", "/api/command-center/status", nil)
		resp := httptest.NewRecorder()
		reviewOK(t, os.Chtimes(dir, stamp, stamp))
		before, err := os.Stat(dir)
		reviewOK(t, err)
		srv.handleCommandCenterStatus(resp, req)
		if resp.Code != 200 {
			t.Fatal(resp.Code)
		}
		reviewOK(t, os.Rename(stage, project))
		reviewOK(t, os.Chtimes(dir, stamp, stamp))
		after, err := os.Stat(dir)
		reviewOK(t, err)
		if os.SameFile(before, after) && before.ModTime().Equal(after.ModTime()) && before.Sys().(*syscall.Stat_t).Ctim == after.Sys().(*syscall.Stat_t).Ctim {
			loads := counted.polls.Load()
			start := time.Now()
			got := read()
			elapsed := time.Since(start)
			delta := counted.polls.Load() - loads
			t.Logf("attempt %d, same directory, mtime and ctime, headline=%q, delivery after %v (%d scheduled loads)", i+1, got, elapsed, delta)
			if delta != 1 || got != "restored" || elapsed > commandCenterPollInterval+250*time.Millisecond {
				t.Error("missed first Command Center poll after restore")
			}
			return
		}
		reviewOK(t, os.Rename(project, stage))
	}
	t.Skip("could not fit restore and REST read into one filesystem tick")
}
