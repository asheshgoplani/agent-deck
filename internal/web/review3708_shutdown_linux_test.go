package web

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/fswatch"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Trigger an actual hook, stop the server inside the native watcher's
// debounce window, and check for work performed after shutdown returns.
func TestReviewPendingShutdown(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	defer fswatch.SetForcePollingForTest(false)()
	srv := NewServer(Config{Profile: "shutdown3708"})
	w, err := session.NewStatusFileWatcher(srv.notifyMenuChanged)
	reviewOK(t, err)
	srv.hookWatcher = w
	go w.Start()
	t.Cleanup(w.Stop)
	dir := t.TempDir()
	old := time.Now().Add(-time.Minute)
	reviewOK(t, os.Chtimes(dir, old, old))
	// Allow registration, and let the measured directory timestamps settle.
	time.Sleep(500 * time.Millisecond)
	loadConductorStatusFeeds(dir)
	count := countDirectoryOpens(t, dir)
	loadConductorStatusFeeds(dir)
	warm := count()
	sub := srv.subscribeMenuChanges()
	defer srv.unsubscribeMenuChanges(sub)
	start := time.Now()
	reviewOK(t, os.WriteFile(filepath.Join(session.GetHooksDir(), "late.json"), []byte(`{"status":"waiting","event":"Stop"}`), 0600))
	time.Sleep(35 * time.Millisecond)
	reviewOK(t, srv.Shutdown(context.Background()))
	t.Logf("shutdown returned after %v", time.Since(start))
	select {
	case <-sub:
		t.Log("notification before shutdown returned")
		return
	default:
	}
	select {
	case <-sub:
		loadConductorStatusFeeds(dir)
		t.Errorf("menu change delivered %v after write, after Shutdown returned. Stable conductor opens on warm read=%d, after late callback=%d", time.Since(start), warm, count())
	case <-time.After(400 * time.Millisecond):
	}
}
