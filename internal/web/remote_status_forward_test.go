package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/asheshgoplani/agent-deck/internal/events"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// fakeRemoteFollow plays one scripted connection per call and records the
// --since it was asked for.
type fakeRemoteFollow struct {
	mu      sync.Mutex
	calls   [][]string
	started chan struct{}
	script  [][]string // lines per connection
}

func (f *fakeRemoteFollow) FetchSessions(context.Context) ([]session.RemoteSessionInfo, *session.ListStats, error) {
	return nil, nil, nil
}

func (f *fakeRemoteFollow) RunReadIO(ctx context.Context, stdin io.Reader, stdout, _ io.Writer, _ []byte, follow bool, args ...string) error {
	if len(args) >= 2 && args[0] == "events" && args[1] == "stats" {
		// The remote's history ends at cursor 1; once a connection has
		// played, its cursor is the newest frame that connection sent.
		f.mu.Lock()
		c := 1
		for _, l := range f.script[:min(len(f.calls), len(f.script))] {
			for _, line := range l {
				if fr, err := events.ParseFrameLine([]byte(line)); err == nil && int(fr.Cursor) > c {
					c = int(fr.Cursor)
				}
			}
		}
		f.mu.Unlock()
		_, err := fmt.Fprintf(stdout, `{"cursor":%d}`+"\n", c)
		return err
	}
	f.mu.Lock()
	n := len(f.calls)
	f.calls = append(f.calls, append([]string(nil), args...))
	var lines []string
	if n < len(f.script) {
		lines = f.script[n]
	}
	f.mu.Unlock()
	if !follow {
		return fmt.Errorf("not a follow")
	}
	if stdin == nil {
		return fmt.Errorf("follow without an open stdin ends at once on the remote")
	}
	for _, l := range lines {
		if _, err := io.WriteString(stdout, l+"\n"); err != nil {
			return err
		}
	}
	if n >= len(f.script) {
		if f.started != nil {
			f.started <- struct{}{}
		}
		<-ctx.Done() // the last connection stays up
	}
	return fmt.Errorf("connection dropped")
}

func statusLine(cursor int, ts int64, sid, to, host string) string {
	data := fmt.Sprintf(`{"from":"idle","to":%q,"changed_at":"x","host":%q}`, to, host)
	return fmt.Sprintf(`{"cursor":%d,"data":%s,"event_id":"e%d","kind":"session.status","session_id":%q,"ts":%d}`, cursor, data, cursor, sid, ts)
}

// A remote's session.status frames are republished with host = the
// remote's name; its history before the start, frames that already carry a
// host (a forward) and other kinds are not; a dropped connection resumes
// from the last cursor, so nothing is doubled.
func TestRemoteStatusForwarder_RepublishesWithHost(t *testing.T) {
	start := time.Now().UnixMilli()
	fake := &fakeRemoteFollow{script: [][]string{
		{
			statusLine(1, start-60_000, "old", "running", ""), // history
			statusLine(2, start+10, "b1", "running", ""),
			statusLine(3, start+20, "b2", "waiting", "elsewhere"), // a forward on the remote: no loop
			`{"cursor":4,"data":{"phase":"listening"},"event_id":"e4","kind":"voice.state","session_id":"","ts":` + fmt.Sprint(start+30) + `}`,
		},
		{
			statusLine(2, start+10, "b1", "running", ""), // replay after the drop: skipped
			statusLine(5, start+40, "b1", "waiting", ""),
		},
	}}
	var mu sync.Mutex
	var got []string
	f := &remoteStatusForwarder{name: "box", runner: fake,
		publish: func(kind, sid string, data any) {
			if kind != "session.status" {
				return // session.link frames: TestRemoteStatusForwarder_LinkFramesResync
			}
			raw, _ := json.Marshal(data)
			mu.Lock()
			got = append(got, kind+" "+sid+" "+string(raw))
			mu.Unlock()
		}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.run(ctx); close(done) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("published %d frames, want 2:\n%s", len(got), strings.Join(got, "\n"))
	}
	for i, want := range []string{`session.status b1 `, `session.status b1 `} {
		if !strings.HasPrefix(got[i], want) || !strings.Contains(got[i], `"host":"box"`) || !strings.Contains(got[i], `"remote_cursor":`) {
			t.Errorf("frame %d = %s", i, got[i])
		}
	}
	if !strings.Contains(got[0], `"to":"running"`) || !strings.Contains(got[1], `"to":"waiting"`) {
		t.Errorf("order: %v", got)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.calls) < 2 {
		t.Fatalf("no reconnect: %v", fake.calls)
	}
	if s := strings.Join(fake.calls[1], " "); !strings.Contains(s, "--since 4") || !strings.Contains(s, "--kind session.status") {
		t.Errorf("reconnect args %q, want --since 4 (last cursor seen) and --kind session.status", s)
	}
}

func TestRemoteStatusForwarder_SkipsPausedHost(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	var cfg session.UserConfig
	if _, err := toml.Decode("[remotes.box]\nhost = \"box.example\"\npaused = true\n", &cfg); err != nil {
		t.Fatal(err)
	}
	if err := session.SaveUserConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRemoteFollow{}
	f := &remoteStatusForwarder{name: "box", runner: fake, publish: func(string, string, any) {}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	f.run(ctx)
	if len(fake.calls) != 0 {
		t.Fatalf("started %d follows while paused", len(fake.calls))
	}
}

func TestRemoteStatusForwarder_PauseActiveFollow(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	setPause := func(paused bool) {
		t.Helper()
		var cfg session.UserConfig
		if _, err := toml.Decode(fmt.Sprintf("[remotes.box]\nhost = \"box.example\"\npaused = %t\n", paused), &cfg); err != nil {
			t.Fatal(err)
		}
		if err := session.SaveUserConfig(&cfg); err != nil {
			t.Fatal(err)
		}
	}
	setPause(false)
	fake := &fakeRemoteFollow{started: make(chan struct{}, 2)}
	links := make(chan bool, 4)
	f := &remoteStatusForwarder{name: "box", runner: fake, publish: func(kind, _ string, data any) {
		if kind == KindSessionLink {
			links <- data.(SessionLinkEvent).Up
		}
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { f.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	wantLink := func(up bool) {
		t.Helper()
		select {
		case got := <-links:
			if got != up {
				t.Fatalf("link up = %t, want %t", got, up)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("no link up=%t event for active mirror", up)
		}
	}
	wantLink(true)
	select {
	case <-fake.started:
	case <-time.After(4 * time.Second):
		t.Fatal("follow never started")
	}
	setPause(true)
	wantLink(false)
	select {
	case <-fake.started:
		t.Fatal("follow restarted while paused")
	case <-time.After(1200 * time.Millisecond):
	}
	setPause(false)
	wantLink(true)
	select {
	case <-fake.started:
	case <-time.After(4 * time.Second):
		t.Fatal("follow never resumed")
	}
}
