package web

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A remote session removed while the link is up leaves hello.remotes at
// once (it used to stay until the next reconnect's resync): the follow
// takes the remote's macapp.session.closed too.
func TestStateEvents_HelloRemotesDropsRemovedSession(t *testing.T) {
	t.Setenv("CLAUDE_VOICE_STATE_DIR", t.TempDir())
	now := time.Now().UnixMilli()
	r := &scriptedRemote{cursor: 7, sessions: []session.RemoteSessionInfo{
		{ID: "b1", Title: "beta", Status: "running"}, {ID: "b2", Title: "gamma", Status: "idle"}}}
	closed := fmt.Sprintf(`{"cursor":8,"data":{"reason":"removed"},"event_id":"e8","kind":"macapp.session.closed","session_id":"b1","ts":%d}`, now)
	hold := &holdRemote{scriptedRemote: r, line: closed}
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Profile: "_prune_hello"})
	srv.SetRemoteStatusStream([]string{"box"}, func(string) RemoteStatusRunner { return hold })
	srv.startRemoteStatusForward(srv.remoteFwdNames, srv.remoteFwdRunner)
	defer srv.stopRemoteStatusForward()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	defer srv.stopVoiceProducer()
	time.Sleep(800 * time.Millisecond) // the resync and the removal are both seen
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	evs := make(chan stateSSEEvent, 16)
	sseClient(t, ctx, ts.URL+"/events/state", "", evs)
	select {
	case ev := <-evs:
		if ev.event != "hello" {
			t.Fatalf("first event %q", ev.event)
		}
		if strings.Contains(string(ev.data), `"id":"b1"`) || !strings.Contains(string(ev.data), `"id":"b2"`) {
			t.Fatalf("hello.remotes must drop the removed b1 and keep b2: %s", ev.data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no hello")
	}
}

// The follow asks for the remote's removals as well as its statuses.
func TestRemoteStatusForwarder_FollowTakesRemovals(t *testing.T) {
	fake := &failingFollow{}
	f := &remoteStatusForwarder{name: "box", runner: fake, publish: func(string, string, any) {}}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	f.run(ctx)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.follows) == 0 {
		t.Fatal("no follow")
	}
	if s := strings.Join(fake.follows[0], " "); !strings.Contains(s, "macapp.session.closed") {
		t.Errorf("follow args %q do not take the remote's macapp.session.closed", s)
	}
}
