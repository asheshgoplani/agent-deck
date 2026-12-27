package web

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func reviewOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func reviewConnect(t *testing.T, ts *httptest.Server, path string) *bufio.Reader {
	t.Helper()
	client := &http.Client{Timeout: 45 * time.Second}
	resp, err := client.Get(ts.URL + "/events/" + path)
	reviewOK(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 {
		t.Fatal(path, resp.Status)
	}
	return bufio.NewReader(resp.Body)
}

func reviewRead(t *testing.T, r *bufio.Reader, want string) string {
	t.Helper()
	e, p, err := readSSEEvent(r)
	reviewOK(t, err)
	if e != want {
		t.Fatalf("expected %s, got %s", want, e)
	}
	return p
}

type reviewCount struct {
	MenuDataLoader
	polls atomic.Int32
}

func (c *reviewCount) LoadMenuSnapshot() (*MenuSnapshot, error) {
	c.polls.Add(1)
	return c.MenuDataLoader.LoadMenuSnapshot()
}

// Keep one SSE connection open through each mutation. Count menu loads so
// even a small scheduling delay cannot hide a missed poll.
func TestReviewMenuFreshness(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const profile = "fresh3708"
	hooks := session.GetHooksDir()
	reviewOK(t, os.MkdirAll(hooks, 0700))
	old := time.Now().Add(-time.Minute)
	reviewOK(t, os.Chtimes(hooks, old, old))
	db, err := session.NewStorageWithProfile(profile)
	reviewOK(t, err)
	t.Cleanup(func() { db.Close() })
	path := t.TempDir()
	inst := session.NewInstanceWithGroupAndTool("probe", path, "team", "claude")
	inst.Status = session.StatusError
	rows := []*session.Instance{inst}
	reviewPanes(t, rows)
	svc := NewSessionDataService(profile)
	counted := &reviewCount{MenuDataLoader: NewMemoryMenuData(svc)}
	polls := &counted.polls
	srv := NewServer(Config{Profile: profile, MenuData: counted})
	srv.annotationLoader = nil
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	reader := reviewConnect(t, ts, "menu")
	read := func(t *testing.T) MenuSnapshot {
		var snap MenuSnapshot
		reviewOK(t, json.Unmarshal([]byte(reviewRead(t, reader, "menu")), &snap))
		return snap
	}
	if read(t).TotalSessions != 0 {
		t.Fatal("expected empty initial menu")
	}
	tree := session.NewGroupTree(rows)
	save := func() error { return db.SaveWithGroups(rows, tree) }
	step := func(name string, mutate func() error, verify func(MenuSnapshot, *MenuSession) bool) {
		if !t.Run(name, func(t *testing.T) {
			start := time.Now()
			n := polls.Load()
			reviewOK(t, mutate())
			snap := read(t)
			elapsed := time.Since(start)
			var row *MenuSession
			for _, item := range snap.Items {
				if item.Session != nil && item.Session.ID == inst.ID {
					row = item.Session
				}
			}
			delta := polls.Load() - n
			t.Logf("received in %v after %d menu loads", elapsed, delta)
			if delta != 1 || elapsed > menuEventsPollInterval+250*time.Millisecond || !verify(snap, row) {
				t.Fatalf("unexpected snapshot: %+v row=%+v", snap, row)
			}
		}) {
			t.FailNow()
		}
	}
	step("add_session", save, func(s MenuSnapshot, r *MenuSession) bool {
		return s.TotalSessions == 1 && r != nil && r.ProjectPath == path && r.GroupPath == "team"
	})
	step("rename_group", func() error {
		if e := tree.RenameGroup("team", "studio"); e != nil {
			return e
		}
		return save()
	}, func(s MenuSnapshot, r *MenuSession) bool {
		found := false
		for _, i := range s.Items {
			if i.Group != nil {
				if i.Group.Path == "team" {
					return false
				}
				if i.Group.Path == "studio" && i.Group.Name == "studio" {
					found = true
				}
			}
		}
		return found && r != nil && r.GroupPath == "studio"
	})
	next := t.TempDir()
	target, event := session.StatusWaiting, "Stop"
	step("change_repo_path", func() error { inst.ProjectPath = next; return save() }, func(s MenuSnapshot, r *MenuSession) bool {
		if r != nil && r.Status == session.StatusWaiting {
			target, event = session.StatusRunning, "UserPromptSubmit"
		}
		return r != nil && r.ProjectPath == next && r.Status != session.StatusStopped
	})
	step("add_hook_file", func() error {
		return os.WriteFile(filepath.Join(hooks, inst.ID+".json"), []byte(fmt.Sprintf(`{"status":"%s","event":"%s","ts":%d}`, target, event, time.Now().Unix())), 0600)
	}, func(s MenuSnapshot, r *MenuSession) bool { return r != nil && r.Status == target })
	step("remove_session", func() error { return db.DeleteInstance(inst.ID) }, func(s MenuSnapshot, r *MenuSession) bool { return s.TotalSessions == 0 && r == nil })
}

func TestReviewWatcherJoin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	entered, release, done := make(chan struct{}, 1), make(chan struct{}), make(chan struct{}, 1)
	w, err := session.NewStatusFileWatcher(func() { entered <- struct{}{}; <-release; done <- struct{}{} })
	reviewOK(t, err)
	go w.Start()
	time.Sleep(500 * time.Millisecond)
	reviewOK(t, os.WriteFile(filepath.Join(session.GetHooksDir(), "probe.json"), []byte(`{"status":"waiting","event":"Stop"}`), 0600))
	select {
	case <-entered:
	case <-time.After(4 * time.Second):
		close(release)
		w.Stop()
		t.Fatal("no watcher callback")
	}
	stopped := make(chan struct{})
	go func() { w.Stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Error("Stop returned with the debounce callback still blocked")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	<-done
	<-stopped
}
