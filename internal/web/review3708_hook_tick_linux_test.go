package web

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Exercise the menu overlay with no watcher, as when watcher setup fails.
// An API read during a restore should not postpone a different client's tick.
func TestReviewStaggeredHookRestore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := session.GetHooksDir()
	reviewOK(t, os.MkdirAll(dir, 0700))
	snap := &MenuSnapshot{Profile: "restore", TotalSessions: 1, Items: []MenuItem{{Type: MenuItemTypeSession, Session: &MenuSession{ID: "second", Title: "second", Tool: "claude", Status: session.StatusError}}}}
	counted := &reviewCount{MenuDataLoader: NewMemoryMenuData(&rotatingMenuDataLoader{snapshots: []*MenuSnapshot{snap}})}
	srv := NewServer(Config{Profile: "restore", MenuData: counted})
	srv.annotationLoader = nil
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	reader := reviewConnect(t, ts, "menu")
	read := func() session.Status {
		var payload MenuSnapshot
		reviewOK(t, json.Unmarshal([]byte(reviewRead(t, reader, "menu")), &payload))
		return payload.Items[0].Session.Status
	}
	if read() != session.StatusError {
		t.Fatal("unexpected initial menu")
	}
	time.Sleep(500 * time.Millisecond)
	stamp := time.Now().Add(-time.Minute).Truncate(time.Second)
	stage := filepath.Join(filepath.Dir(dir), "staging.json")
	reviewOK(t, os.WriteFile(stage, []byte(`{"status":"waiting","event":"Stop"}`), 0600))
	dest := filepath.Join(dir, "second.json")
	req := httptest.NewRequest("GET", "/api/menu", nil)
	resp := httptest.NewRecorder()
	reviewOK(t, os.Chtimes(dir, stamp, stamp))
	before, err := os.Stat(dir)
	reviewOK(t, err)
	srv.handleMenu(resp, req)
	if resp.Code != 200 {
		t.Fatal(resp.Code)
	}
	reviewOK(t, os.Rename(stage, dest))
	reviewOK(t, os.Chtimes(dir, stamp, stamp))
	after, err := os.Stat(dir)
	reviewOK(t, err)
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("restore changed directory identity or mtime")
	}
	loads := counted.polls.Load()
	start := time.Now()
	got := read()
	elapsed := time.Since(start)
	delta := counted.polls.Load() - loads
	t.Logf("same directory and mtime, status=%s, delivery after %v (%d scheduled loads)", got, elapsed, delta)
	if delta != 1 || got != session.StatusWaiting || elapsed > menuEventsPollInterval+250*time.Millisecond {
		t.Error("missed first menu poll after restore")
	}
}
