package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/gorilla/websocket"
)

type fakeRemoteSessionRunner struct {
	mu           sync.Mutex
	catalog      *session.RemoteCreationCatalog
	catalogErr   error
	createID     string
	createErr    error
	createBlock  chan struct{}
	createdOpts  []session.RemoteAddOptions
	lookupResult []session.RemoteSessionInfo
	lookupErr    error
	lookupCalls  int
	actions      []string
	actionErr    error
	attachCmd    *exec.Cmd
	attachErr    error
}

func (f *fakeRemoteSessionRunner) FetchCreationCatalog(ctx context.Context) (*session.RemoteCreationCatalog, error) {
	if f.catalogErr != nil {
		return nil, f.catalogErr
	}
	if f.catalog != nil {
		return f.catalog, nil
	}
	return &session.RemoteCreationCatalog{
		Version:     1,
		DefaultTool: "claude",
		Tools: []session.RemoteCreationTool{
			{Name: "antigravity", Kind: "agent"},
			{Name: "claude", Kind: "agent", Models: []string{"claude-opus-4-6"}},
			{Name: "", Kind: "shell"},
		},
		Accounts: []string{"personal", "work"},
	}, nil
}

func (f *fakeRemoteSessionRunner) CreateSessionWithOptions(ctx context.Context, opts session.RemoteAddOptions) (string, error) {
	f.mu.Lock()
	f.createdOpts = append(f.createdOpts, opts)
	block := f.createBlock
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if f.createErr != nil {
		return "", f.createErr
	}
	if f.createID == "" {
		return "rem-sess-1", nil
	}
	return f.createID, nil
}

func (f *fakeRemoteSessionRunner) LookupSessions(ctx context.Context, ids []string) ([]session.RemoteSessionInfo, error) {
	f.mu.Lock()
	f.lookupCalls++
	f.mu.Unlock()
	if f.lookupErr != nil {
		return nil, f.lookupErr
	}
	return f.lookupResult, nil
}

func (f *fakeRemoteSessionRunner) StartSession(ctx context.Context, sessionID string) error {
	f.mu.Lock()
	f.actions = append(f.actions, "start:"+sessionID)
	f.mu.Unlock()
	return f.actionErr
}

func (f *fakeRemoteSessionRunner) StopSession(ctx context.Context, sessionID string) error {
	f.mu.Lock()
	f.actions = append(f.actions, "stop:"+sessionID)
	f.mu.Unlock()
	return f.actionErr
}

func (f *fakeRemoteSessionRunner) RestartSession(ctx context.Context, sessionID string) error {
	f.mu.Lock()
	f.actions = append(f.actions, "restart:"+sessionID)
	f.mu.Unlock()
	return f.actionErr
}

func (f *fakeRemoteSessionRunner) DeleteSession(ctx context.Context, sessionID string) error {
	f.mu.Lock()
	f.actions = append(f.actions, "delete:"+sessionID)
	f.mu.Unlock()
	return f.actionErr
}

func (f *fakeRemoteSessionRunner) WebAttachCommand(sessionID string) (*exec.Cmd, error) {
	if f.attachErr != nil {
		return nil, f.attachErr
	}
	if f.attachCmd != nil {
		return f.attachCmd, nil
	}
	return exec.Command("sh", "-c", "printf 'REMOTE_READY\\n'; cat"), nil
}

func onlineRemoteSnapshot(name string, sessions ...session.RemoteSessionInfo) session.RemoteFleetSnapshot {
	return session.RemoteFleetSnapshot{
		ObservedAt: time.Now().UTC(),
		Remotes: []session.RemoteFleetRemote{
			{Name: name, Online: true, LatencyMS: 18, Sessions: sessions},
		},
		Counts: session.RemoteFleetCounts{RemotesOnline: 1, Sessions: len(sessions)},
	}
}

func TestRemoteCatalogReturnsToolsAndAccounts(t *testing.T) {
	runner := &fakeRemoteSessionRunner{}
	srv := NewServer(Config{
		RemoteFleet: &fakeRemoteFleetLoader{snapshot: onlineRemoteSnapshot("mac")},
	})
	srv.remoteSessionRunner = func(name string) (remoteSessionRunner, error) {
		if name != "mac" {
			return nil, errRemoteNotConfigured
		}
		return runner, nil
	}

	req := newLocalRequest(http.MethodGet, "/api/remotes/mac/catalog", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body remoteCatalogResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.RemoteName != "mac" || body.DefaultTool != "claude" || len(body.Accounts) != 2 || len(body.Tools) != 3 {
		t.Fatalf("unexpected catalog: %+v", body)
	}
}

func TestRemoteCreateSessionSecurityAndValidation(t *testing.T) {
	runner := &fakeRemoteSessionRunner{}
	fleet := &fakeRemoteFleetLoader{snapshot: onlineRemoteSnapshot("mac")}

	t.Run("requires auth when token configured", func(t *testing.T) {
		srv := NewServer(Config{Token: "0123456789abcdef0123456789abcdef", WebMutations: true, RemoteFleet: fleet})
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
		req := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(`{"title":"a","tool":"claude","projectPath":"/tmp"}`))
		req.Header.Set("Origin", "http://"+req.Host)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("rejects cross-origin POST", func(t *testing.T) {
		srv := NewServer(Config{Token: "0123456789abcdef0123456789abcdef", WebMutations: true, RemoteFleet: fleet})
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
		req := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(`{"title":"a","tool":"claude","projectPath":"/tmp"}`))
		req.Header.Set("Authorization", "Bearer 0123456789abcdef0123456789abcdef")
		req.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})

	t.Run("rejects when mutations disabled or read-only", func(t *testing.T) {
		srv := NewServer(Config{WebMutations: false, RemoteFleet: fleet})
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
		req := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(`{"title":"a","tool":"claude","projectPath":"/tmp"}`))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})

	t.Run("rejects path-like account and unsafe control chars", func(t *testing.T) {
		srv := NewServer(Config{WebMutations: true, RemoteFleet: fleet})
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
		cases := []string{
			`{"title":"","tool":"claude","projectPath":"/tmp"}`,
			`{"title":"ok","tool":"claude","projectPath":""}`,
			`{"title":"ok","tool":"claude","projectPath":"/tmp","account":"~/.claude-work"}`,
			`{"title":"bad\u001b[31m","tool":"claude","projectPath":"/tmp"}`,
			`{"title":"ok","tool":"claude;rm","projectPath":"/tmp"}`,
		}
		for _, payload := range cases {
			req := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(payload))
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("payload %s: status = %d, want 400 (body=%s)", payload, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("returns 503 when remote offline", func(t *testing.T) {
		offline := &fakeRemoteFleetLoader{snapshot: session.RemoteFleetSnapshot{
			ObservedAt: time.Now().UTC(),
			Remotes:    []session.RemoteFleetRemote{{Name: "mac", Online: false}},
		}}
		srv := NewServer(Config{WebMutations: true, RemoteFleet: offline})
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
		req := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(`{"title":"a","tool":"antigravity","projectPath":"/tmp"}`))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
		}
	})
}

func TestRemoteCreateSessionForwardsOptionsAndHandlesQueuedAndMissingPath(t *testing.T) {
	runner := &fakeRemoteSessionRunner{createID: "mac-sess-42"}
	srv := NewServer(Config{
		WebMutations: true,
		RemoteFleet:  &fakeRemoteFleetLoader{snapshot: onlineRemoteSnapshot("mac")},
	})
	srv.remoteSessionRunner = func(name string) (remoteSessionRunner, error) { return runner, nil }

	body := `{"title":"train","tool":"antigravity","projectPath":"/Users/me/repo","groupPath":"ml/lift","account":"work","modelId":"gemini-3","reasoningEffort":"high","createDir":true}`
	req := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp RemoteSessionActionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.SessionID != "mac-sess-42" || resp.RemoteName != "mac" {
		t.Fatalf("resp = %+v", resp)
	}
	if len(runner.createdOpts) != 1 {
		t.Fatalf("createdOpts = %+v", runner.createdOpts)
	}
	got := runner.createdOpts[0]
	if got.Title != "train" || got.Tool != "antigravity" || got.Path != "/Users/me/repo" ||
		got.Group != "ml/lift" || got.Account != "work" || got.Model != "gemini-3" ||
		got.ReasoningEffort != "high" || !got.CreateDir {
		t.Fatalf("unexpected RemoteAddOptions: %+v", got)
	}

	// "shell" maps to empty Tool for RemoteAddOptions.
	reqShell := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(`{"title":"sh","tool":"shell","projectPath":"/tmp"}`))
	recShell := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recShell, reqShell)
	if recShell.Code != http.StatusCreated || runner.createdOpts[1].Tool != "" {
		t.Fatalf("shell create: status=%d opts=%+v", recShell.Code, runner.createdOpts[1])
	}

	// Queued session is still 201 Created.
	runner.createErr = &session.RemoteSessionQueuedError{ID: "queued-9", Title: "q"}
	reqQ := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(`{"title":"q","tool":"claude","projectPath":"/tmp"}`))
	recQ := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recQ, reqQ)
	if recQ.Code != http.StatusCreated || !strings.Contains(recQ.Body.String(), `"queued-9"`) {
		t.Fatalf("queued create: status=%d body=%s", recQ.Code, recQ.Body.String())
	}

	// Missing remote directory surfaces as 400.
	runner.createErr = errors.New("failed to create remote session: path does not exist: /nope")
	reqMiss := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(`{"title":"m","tool":"claude","projectPath":"/nope"}`))
	recMiss := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusBadRequest {
		t.Fatalf("missing path: status=%d, want 400 (body=%s)", recMiss.Code, recMiss.Body.String())
	}
}

func TestRemoteSessionWSBridgesPTYAndEnforcesReadOnly(t *testing.T) {
	runner := &fakeRemoteSessionRunner{}
	fleet := &fakeRemoteFleetLoader{
		snapshot: onlineRemoteSnapshot("mac", session.RemoteSessionInfo{ID: "sess-1", Title: "dev", Tool: "antigravity"}),
	}

	t.Run("interactive echo and resize", func(t *testing.T) {
		srv := NewServer(Config{RemoteFleet: fleet})
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()

		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/remotes/mac/sessions/sess-1"
		conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatalf("Dial: %v (resp=%v)", err, resp)
		}
		defer conn.Close()

		// Read connected, ready, terminal_attached status frames (keep any early PTY binary output).
		var out bytes.Buffer
		attached := false
		deadline := time.Now().Add(5 * time.Second)
		_ = conn.SetReadDeadline(deadline)
		for !attached {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("ReadMessage waiting for attach: %v", err)
			}
			if mt == websocket.BinaryMessage {
				out.Write(data)
				continue
			}
			if mt == websocket.TextMessage {
				var msg wsServerMessage
				if json.Unmarshal(data, &msg) == nil && msg.Event == "terminal_attached" {
					attached = true
				}
			}
		}

		if err := conn.WriteJSON(wsClientMessage{Type: "resize", Cols: 100, Rows: 30}); err != nil {
			t.Fatalf("resize: %v", err)
		}
		if err := conn.WriteJSON(wsClientMessage{Type: "input", Data: "hello-remote\n"}); err != nil {
			t.Fatalf("input: %v", err)
		}

		for !strings.Contains(out.String(), "hello-remote") || !strings.Contains(out.String(), "REMOTE_READY") {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("ReadMessage waiting for echo (got %q): %v", out.String(), err)
			}
			if mt == websocket.BinaryMessage {
				out.Write(data)
			}
		}
	})

	t.Run("read-only mode blocks terminal input", func(t *testing.T) {
		srv := NewServer(Config{ReadOnly: true, RemoteFleet: fleet})
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()

		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/remotes/mac/sessions/sess-1"
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

		if err := conn.WriteJSON(wsClientMessage{Type: "input", Data: "blocked"}); err != nil {
			t.Fatalf("write input: %v", err)
		}
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("ReadMessage: %v", err)
			}
			if mt != websocket.TextMessage {
				continue
			}
			var msg wsServerMessage
			if json.Unmarshal(data, &msg) == nil && msg.Type == "error" && msg.Code == "READ_ONLY" {
				return
			}
		}
	})

	t.Run("lookup fallback admits newly created session and rejects unknown", func(t *testing.T) {
		freshRunner := &fakeRemoteSessionRunner{
			lookupResult: []session.RemoteSessionInfo{{ID: "brand-new", Title: "fresh"}},
		}
		srv := NewServer(Config{RemoteFleet: fleet})
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return freshRunner, nil }
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()

		// Unknown session returns 404 before WS upgrade.
		_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/remotes/mac/sessions/does-not-exist", nil)
		if err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
			t.Fatalf("unknown session: err=%v resp=%v, want 404", err, resp)
		}

		// Freshly created session found by LookupSessions upgrades cleanly.
		conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/remotes/mac/sessions/brand-new", nil)
		if err != nil {
			t.Fatalf("fresh session dial failed: %v (resp=%v)", err, resp)
		}
		_ = conn.Close()
		if freshRunner.lookupCalls < 2 {
			t.Fatalf("expected LookupSessions to be called on snapshot misses, got %d", freshRunner.lookupCalls)
		}
	})
}

func TestRemoteSessionLifecycleActionsAndDelete(t *testing.T) {
	runner := &fakeRemoteSessionRunner{}
	fleet := &fakeRemoteFleetLoader{
		snapshot: onlineRemoteSnapshot("mac", session.RemoteSessionInfo{ID: "sess-1", Title: "dev"}),
	}
	srv := NewServer(Config{WebMutations: true, RemoteFleet: fleet})
	srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }

	for _, action := range []string{"start", "stop", "restart"} {
		req := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions/sess-1/"+action, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %s", action, rec.Code, rec.Body.String())
		}
	}

	reqDel := newLocalRequest(http.MethodDelete, "/api/remotes/mac/sessions/sess-1", nil)
	recDel := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK || !strings.Contains(recDel.Body.String(), `"deleted":"sess-1"`) {
		t.Fatalf("delete: status = %d, body = %s", recDel.Code, recDel.Body.String())
	}

	want := []string{"start:sess-1", "stop:sess-1", "restart:sess-1", "delete:sess-1"}
	if strings.Join(runner.actions, ",") != strings.Join(want, ",") {
		t.Fatalf("actions = %v, want %v", runner.actions, want)
	}

	// Unknown action and read-only server are rejected.
	reqBad := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions/sess-1/unknown", nil)
	recBad := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusNotFound {
		t.Fatalf("unknown action: status = %d, want 404", recBad.Code)
	}

	roSrv := NewServer(Config{WebMutations: false, RemoteFleet: fleet})
	roSrv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
	recRO := httptest.NewRecorder()
	roSrv.Handler().ServeHTTP(recRO, newLocalRequest(http.MethodDelete, "/api/remotes/mac/sessions/sess-1", nil))
	if recRO.Code != http.StatusForbidden {
		t.Fatalf("read-only delete: status = %d, want 403", recRO.Code)
	}
}
