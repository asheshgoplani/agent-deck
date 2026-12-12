package web

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

type fakeRemoteFleetLoader struct {
	snapshot session.RemoteFleetSnapshot
	started  chan context.Context
}

func (f *fakeRemoteFleetLoader) Start(ctx context.Context) {
	if f.started != nil {
		f.started <- ctx
	}
}

func (f *fakeRemoteFleetLoader) Snapshot() session.RemoteFleetSnapshot { return f.snapshot }

func TestRemotesAPIListsConfiguredFleet(t *testing.T) {
	srv := NewServer(Config{RemoteFleet: &fakeRemoteFleetLoader{snapshot: session.RemoteFleetSnapshot{
		Remotes: []session.RemoteFleetRemote{{Name: "build", Online: true, Sessions: []session.RemoteSessionInfo{{ID: "session-1", Title: "Build"}}}},
		Counts:  session.RemoteFleetCounts{RemotesOnline: 1, Sessions: 1},
	}}})
	req := newLocalRequest(http.MethodGet, "/api/remotes", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var snapshot session.RemoteFleetSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(snapshot.Remotes) != 1 || snapshot.Remotes[0].Name != "build" || snapshot.Counts.Sessions != 1 {
		t.Fatalf("snapshot = %#v", snapshot)
	}
}

func TestRemotesAPIRequiresAuthorization(t *testing.T) {
	srv := NewServer(Config{Token: "secret", RemoteFleet: &fakeRemoteFleetLoader{}})
	req := newLocalRequest(http.MethodGet, "/api/remotes", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestRemotesAPIOnlyReadsSnapshot(t *testing.T) {
	loader := &fakeRemoteFleetLoader{snapshot: session.RemoteFleetSnapshot{}}
	srv := NewServer(Config{RemoteFleet: loader})
	for range 12 {
		req := newLocalRequest(http.MethodGet, "/api/remotes", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	}
	// The loader has no request-aware method: this test protects the security
	// boundary that authenticated requests cannot initiate background work.
}

func TestServerStartCancelsRemoteFleetWhenListenFails(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer listener.Close()

	started := make(chan context.Context, 1)
	loader := &fakeRemoteFleetLoader{started: started}
	srv := NewServer(Config{ListenAddr: listener.Addr().String(), RemoteFleet: loader})
	if err := srv.Start(); err == nil {
		t.Fatal("Start succeeded with occupied listen address")
	}

	select {
	case scannerCtx := <-started:
		select {
		case <-scannerCtx.Done():
		case <-time.After(time.Second):
			t.Fatal("remote fleet context was not canceled after listen failure")
		}
	case <-time.After(time.Second):
		t.Fatal("remote fleet did not start")
	}
}

func TestRemotesAPILabelsSandboxRemotes(t *testing.T) {
	prev := loadRemoteLabels
	loadRemoteLabels = func() map[string]remoteLabels {
		return remoteLabelsFromConfig(&session.UserConfig{Remotes: map[string]session.RemoteConfig{
			"build": {Host: "b"},
			"sb1":   {Host: "agentdeck-sb-sb1", Provider: "docker", SandboxID: "c0ffee"},
		}})
	}
	t.Cleanup(func() { loadRemoteLabels = prev })
	srv := NewServer(Config{RemoteFleet: &fakeRemoteFleetLoader{snapshot: session.RemoteFleetSnapshot{
		Remotes: []session.RemoteFleetRemote{{Name: "build", Online: true}, {Name: "sb1", Online: true}},
	}}})
	req := newLocalRequest(http.MethodGet, "/api/remotes", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Remotes []struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"remotes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	want := map[string]string{"build": "", "sb1": "sandbox (provider docker)"}
	if len(body.Remotes) != 2 {
		t.Fatalf("remotes = %+v", body.Remotes)
	}
	for _, r := range body.Remotes {
		if r.Kind != want[r.Name] {
			t.Fatalf("remote %q kind = %q, want %q", r.Name, r.Kind, want[r.Name])
		}
	}
}

// ASK-172: the fleet view names whose sandbox it is.
func TestRemotesAPIShowsSandboxOwner(t *testing.T) {
	prev := loadRemoteLabels
	loadRemoteLabels = func() map[string]remoteLabels {
		return remoteLabelsFromConfig(&session.UserConfig{Remotes: map[string]session.RemoteConfig{
			"build": {Host: "b"},
			"sb1":   {Host: "agentdeck-sb-sb1", Provider: "docker", SandboxID: "c0ffee", Owner: "alice"},
		}})
	}
	t.Cleanup(func() { loadRemoteLabels = prev })
	srv := NewServer(Config{RemoteFleet: &fakeRemoteFleetLoader{snapshot: session.RemoteFleetSnapshot{
		Remotes: []session.RemoteFleetRemote{{Name: "build", Online: true}, {Name: "sb1", Online: true}},
	}}})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, newLocalRequest(http.MethodGet, "/api/remotes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Remotes []map[string]any `json:"remotes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	for _, r := range body.Remotes {
		owner, has := r["owner"]
		switch r["name"] {
		case "sb1":
			if owner != "alice" {
				t.Fatalf("sb1 owner = %v, want alice", owner)
			}
		case "build":
			if has {
				t.Fatalf("plain remote got an owner: %v", owner)
			}
		}
	}
}

// Review of #3019: the owner comes from config.toml; /api/remotes hands
// clients only its printable characters.
func TestRemotesAPIOwnerDropsControlChars(t *testing.T) {
	labels := remoteLabelsFromConfig(&session.UserConfig{Remotes: map[string]session.RemoteConfig{
		"sb1": {Host: "agentdeck-sb-sb1", Provider: "docker", SandboxID: "c0ffee", Owner: "ali\x1b]0;x\x07ce\n"},
	}})
	if got := labels["sb1"].Owner; got != "ali]0;xce" {
		t.Fatalf("sb1 owner = %q, want the printable %q", got, "ali]0;xce")
	}
}

func TestRemotesAPISortsWithinGroups(t *testing.T) {
	oldMode, oldLabels := session.CurrentGroupSortMode(), loadRemoteLabels
	t.Cleanup(func() {
		session.SetGroupSortMode(oldMode)
		loadRemoteLabels = oldLabels
	})
	loadRemoteLabels = func() map[string]remoteLabels { return nil }
	rows := []session.RemoteSessionInfo{
		{ID: "z", Group: "work", Title: "Zulu", Status: "running", CreatedAt: "2026-01-01T00:00:00Z"},
		{ID: "other", Group: "home", Title: "Beta", Status: "error"},
		{ID: "a", Group: "work", Title: "Alpha", Status: "waiting", CreatedAt: "2026-01-02T00:00:00Z"},
	}
	srv := NewServer(Config{RemoteFleet: &fakeRemoteFleetLoader{snapshot: session.RemoteFleetSnapshot{
		Remotes: []session.RemoteFleetRemote{{Name: "build", Online: true, Sessions: rows}},
	}}})
	for _, mode := range []string{session.GroupSortAttention, session.GroupSortAlphabetical, session.GroupSortStarted, session.GroupSortActionable, session.GroupSortCreation} {
		t.Run(mode, func(t *testing.T) {
			session.SetGroupSortMode(mode)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, newLocalRequest(http.MethodGet, "/api/remotes", nil))
			var snap session.RemoteFleetSnapshot
			if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil || len(snap.Remotes) != 1 {
				t.Fatalf("invalid fleet response: %s", rec.Body.String())
			}
			first, last := "a", "z"
			if mode == session.GroupSortCreation {
				first, last = last, first
			}
			got := snap.Remotes[0].Sessions
			if len(got) != 3 || got[0].ID != first || got[1].ID != "other" || got[2].ID != last {
				t.Errorf("want %s, other, %s; got %s", first, last, rec.Body.String())
			}
			if rows[0].ID != "z" || rows[2].ID != "a" {
				t.Fatal("sorting mutated the fleet snapshot")
			}
		})
	}
}
