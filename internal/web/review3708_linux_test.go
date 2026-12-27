package web

import (
	"bufio"
	"encoding/json"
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
