package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// #3472: POST /api/sessions/{id}/acknowledge is what the web client sends
// when its owner opens a session. It acks through the mutator (the TUI's
// attach write) only for a session shown as waiting, and never for a viewer
// that may only watch.

// ackingMutator is a fakeMutator that also implements sessionAcknowledger.
type ackingMutator struct {
	fakeMutator
	calls   []string
	shownAt []time.Time
	acked   bool
}

func (m *ackingMutator) AcknowledgeSession(id string, shownAt time.Time) (bool, error) {
	m.calls = append(m.calls, id)
	m.shownAt = append(m.shownAt, shownAt)
	return m.acked, nil
}

// acknowledgeReply is the route's JSON body (SessionAcknowledgeResponse),
// decoded by field name so the test also builds where the route is missing.
type acknowledgeReply struct {
	SessionID    string `json:"sessionId"`
	Acknowledged bool   `json:"acknowledged"`
}

func issue3472Server(cfg Config, status session.Status) (*Server, *ackingMutator) {
	cfg.ListenAddr = "127.0.0.1:0"
	srv := NewServer(cfg)
	srv.hookStatusLoader = func() map[string]*session.HookStatus { return nil }
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{
		Profile: "test",
		Items: []MenuItem{{
			Type:    MenuItemTypeSession,
			Session: &MenuSession{ID: "sess-1", Title: "alpha", Status: status},
		}},
	}}
	m := &ackingMutator{acked: true}
	srv.mutator = m
	return srv, m
}

func postAcknowledge(srv *Server, id string, header http.Header) *httptest.ResponseRecorder {
	req := newLocalRequest(http.MethodPost, "/api/sessions/"+id+"/acknowledge", nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

func TestIssue3472_AcknowledgeWaitingSession(t *testing.T) {
	srv, m := issue3472Server(Config{WebMutations: true}, session.StatusWaiting)
	before := time.Now()
	rr := postAcknowledge(srv, "sess-1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	var resp acknowledgeReply
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Acknowledged || resp.SessionID != "sess-1" {
		t.Fatalf("response = %+v, want sess-1 acknowledged", resp)
	}
	if len(m.calls) != 1 || m.calls[0] != "sess-1" {
		t.Fatalf("mutator calls = %v, want [sess-1]", m.calls)
	}
	// The visit time is the moment the status was read, not later.
	if at := m.shownAt[0]; at.Before(before) || at.After(time.Now()) {
		t.Fatalf("shownAt = %v, want within the request (%v..now)", at, before)
	}
}

// The attach rule: a session that is not waiting when shown keeps its state.
func TestIssue3472_AcknowledgeLeavesNonWaitingAlone(t *testing.T) {
	for _, st := range []session.Status{session.StatusRunning, session.StatusIdle, session.StatusStarting, session.StatusError} {
		t.Run(string(st), func(t *testing.T) {
			srv, m := issue3472Server(Config{WebMutations: true}, st)
			rr := postAcknowledge(srv, "sess-1", nil)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
			}
			var resp acknowledgeReply
			_ = json.Unmarshal(rr.Body.Bytes(), &resp)
			if resp.Acknowledged {
				t.Fatalf("a %s session was acknowledged", st)
			}
			if len(m.calls) != 0 {
				t.Fatalf("mutator called for a %s session: %v", st, m.calls)
			}
		})
	}
}

// Viewers who may not change state never ack: a read-only server, a server
// with web mutations off, and a request without the token.
func TestIssue3472_AcknowledgeRefusedForViewers(t *testing.T) {
	cases := []struct {
		name   string
		cfg    Config
		header http.Header
		want   int
	}{
		{"read-only", Config{ReadOnly: true, WebMutations: true}, nil, http.StatusForbidden},
		{"mutations disabled", Config{WebMutations: false}, nil, http.StatusForbidden},
		{"no token", Config{WebMutations: true, Token: "s3cret-token-for-test"},
			http.Header{"Origin": {"http://localhost"}}, http.StatusUnauthorized},
		{"cross-site page", Config{WebMutations: true},
			http.Header{"Origin": {"https://evil.example"}}, http.StatusForbidden},
		{"wrong token", Config{WebMutations: true, Token: "s3cret-token-for-test"},
			http.Header{"Authorization": {"Bearer nope"}, "Origin": {"http://localhost"}}, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, m := issue3472Server(tc.cfg, session.StatusWaiting)
			rr := postAcknowledge(srv, "sess-1", tc.header)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if len(m.calls) != 0 {
				t.Fatalf("mutator called for a viewer that may not ack: %v", m.calls)
			}
		})
	}
}

func TestIssue3472_AcknowledgeWithToken(t *testing.T) {
	srv, m := issue3472Server(Config{WebMutations: true, Token: "s3cret-token-for-test"}, session.StatusWaiting)
	rr := postAcknowledge(srv, "sess-1", http.Header{
		"Authorization": {"Bearer s3cret-token-for-test"},
		"Origin":        {"http://localhost"},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if len(m.calls) != 1 {
		t.Fatalf("mutator calls = %v, want one", m.calls)
	}
}

func TestIssue3472_AcknowledgeUnknownSession(t *testing.T) {
	srv, m := issue3472Server(Config{WebMutations: true}, session.StatusWaiting)
	rr := postAcknowledge(srv, "other", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", rr.Code, rr.Body.String())
	}
	if len(m.calls) != 0 {
		t.Fatalf("mutator called for an unknown session: %v", m.calls)
	}
}

// A GET (what background polling sends) never acks.
func TestIssue3472_AcknowledgeNeedsPost(t *testing.T) {
	srv, m := issue3472Server(Config{WebMutations: true}, session.StatusWaiting)
	req := newLocalRequest(http.MethodGet, "/api/sessions/sess-1/acknowledge", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code == http.StatusOK {
		t.Fatalf("GET acknowledged: %s", rr.Body.String())
	}
	if len(m.calls) != 0 {
		t.Fatalf("mutator called on GET: %v", m.calls)
	}
}
