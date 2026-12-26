package web

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/events"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"golang.org/x/sys/unix"
)

// Count directory opens from the real handlers, including the event bus
// reader in another package. Watch closes too so inotify cannot coalesce
// consecutive opens. Ignore opens of files inside the directories.
func countDirectoryOpens(t *testing.T, dir string) func() int {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	if _, err := unix.InotifyAddWatch(fd, dir, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE); err != nil {
		t.Fatal(err)
	}
	return func() int {
		var buf [8192]byte
		total := 0
		for {
			n, err := unix.Read(fd, buf[:])
			if err == unix.EAGAIN {
				return total
			}
			if err != nil {
				t.Fatal(err)
			}
			for off := 0; off < n; {
				mask := binary.NativeEndian.Uint32(buf[off+4:])
				if mask&unix.IN_Q_OVERFLOW != 0 {
					t.Fatal("inotify queue overflow")
				}
				if mask&unix.IN_ISDIR != 0 && mask&unix.IN_OPEN != 0 {
					total++
				}
				off += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(buf[off+12:]))
			}
		}
	}
}

// #3708: a connected, idle browser keeps both streams open. The state
// follower polled every 15ms and both menu passes enumerated all hooks.
func TestIdleWebDirectoryListings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const profile = "idle3708"
	hooks := session.GetHooksDir()
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	const sessions = 48
	var rows []*session.Instance
	for i := range sessions {
		id := fmt.Sprintf("idle-%02d", i)
		rows = append(rows, &session.Instance{ID: id, Title: id, Tool: "claude", Status: session.StatusWaiting, GroupPath: "team"})
		if err := os.WriteFile(filepath.Join(hooks, id+".json"), []byte(`{"status":"waiting","event":"Stop"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// An idle directory is older than even a whole-second filesystem tick.
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(hooks, old, old); err != nil {
		t.Fatal(err)
	}
	busDir, err := events.DirFor(profile)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := events.Open(busDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	svc := NewSessionDataService(profile)
	svc.refreshTmuxCaches = func() {}
	var loads atomic.Int32
	svc.openStorage = func(string) (storageLoader, error) {
		loads.Add(1)
		return &fakeStorage{instances: rows}, nil
	}
	orig := menuEventsPollInterval
	menuEventsPollInterval = 100 * time.Millisecond
	t.Cleanup(func() { menuEventsPollInterval = orig })
	srv := NewServer(Config{Profile: profile, MenuData: svc})
	t.Cleanup(srv.stopVoiceProducer)
	srv.annotationLoader = nil
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := &http.Client{Timeout: 10 * time.Second}
	connect := func(path, want string) (*bufio.Reader, string) {
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %s", path, resp.Status)
		}
		reader := bufio.NewReader(resp.Body)
		event, data, err := readSSEEvent(reader)
		if err != nil || event != want {
			t.Fatalf("%s: %q, %v", path, event, err)
		}
		return reader, data
	}
	_, data := connect("/events/menu", "menu")
	var snap MenuSnapshot
	if err := json.Unmarshal([]byte(data), &snap); err != nil || snap.TotalSessions != sessions {
		t.Fatalf("menu: %d sessions, %v", snap.TotalSessions, err)
	}
	state, _ := connect("/events/state", "hello")
	publish := func() {
		if _, err := writer.Commit("session.status", rows[0].ID, map[string]string{"status": "running"}); err != nil {
			t.Fatal(err)
		}
		if event, _, err := readSSEEvent(state); err != nil || event != "session.status" {
			t.Fatalf("state stream: %q, %v", event, err)
		}
	}
	publish()
	time.Sleep(250 * time.Millisecond) // let the follower catch up
	countBus, countHooks := countDirectoryOpens(t, busDir), countDirectoryOpens(t, hooks)
	const window = time.Second
	start := loads.Load()
	time.Sleep(window)
	polls := loads.Load() - start
	bus, hook := countBus(), countHooks()
	t.Logf("%d sessions in %v: %d menu polls, %d bus and %d hook directory opens", sessions, window, polls, bus, hook)
	if polls < 2 {
		t.Fatal("menu did not poll")
	}
	if bus != 0 || hook != 0 {
		t.Errorf("idle directory opens: bus=%d hooks=%d, want zero", bus, hook)
	}
	publish() // an append after the idle window must still reach the browser
}

// A restore can add entries in place and then reset the directory mtime to
// the same value as the previous archive. No watcher runs in this test.
func TestWebListingsAfterRestore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	hooks, conductors := session.GetHooksDir(), t.TempDir()
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-time.Minute).Truncate(time.Second)
	restore := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(hooks, name+".json"), []byte(`{"status":"waiting","event":"Stop"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		project := filepath.Join(conductors, name)
		if err := os.Mkdir(project, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(project, "status.json"), []byte(`{"headline":"ready"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{hooks, conductors} {
			if err := os.Chtimes(dir, stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
	}
	restore("first")
	if defaultLoadHookStatuses()["first"] == nil || loadConductorStatusFeeds(conductors)["first"] != "ready" {
		t.Fatal("first snapshot missing")
	}
	restore("second")
	time.Sleep(menuEventsPollInterval)
	if got := defaultLoadHookStatuses()["second"]; got == nil || got.Status != "waiting" {
		t.Errorf("restored hook missing on next poll: %+v", got)
	}
	if got := loadConductorStatusFeeds(conductors)["second"]; got != "ready" {
		t.Errorf("restored headline = %q, want ready", got)
	}
}

// Even when stat sees no change, a watcher notification must force both
// listings to be read again before subscribers see the next menu.
func TestMenuChangeInvalidatesDirectoryListings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	hooks, conductors := session.GetHooksDir(), t.TempDir()
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	for _, dir := range []string{hooks, conductors} {
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
	}
	defaultLoadHookStatuses()
	loadConductorStatusFeeds(conductors)
	countHooks, countConductors := countDirectoryOpens(t, hooks), countDirectoryOpens(t, conductors)
	new(Server).notifyMenuChanged()
	defaultLoadHookStatuses()
	loadConductorStatusFeeds(conductors)
	if h, c := countHooks(), countConductors(); h == 0 || c == 0 {
		t.Fatalf("directory opens after notification: hooks=%d conductors=%d", h, c)
	}
}
