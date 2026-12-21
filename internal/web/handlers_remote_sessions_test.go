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
	"golang.org/x/time/rate"
)

type fakeRemoteSessionRunner struct {
	mu                sync.Mutex
	catalog           *session.RemoteCreationCatalog
	catalogErr        error
	catalogCalls      int
	createID          string
	createErr         error
	createBlock       chan struct{}
	createdOpts       []session.RemoteAddOptions
	lookupResult      []session.RemoteSessionInfo
	lookupErr         error
	lookupCalls       int
	actions           []string
	actionErr         error
	attachCmd         *exec.Cmd
	attachCmdFn       func(string) (*exec.Cmd, error)
	attachErr         error
	attachCalls       int
	attachIgnoreSizes []bool
}

func (f *fakeRemoteSessionRunner) FetchCreationCatalog(ctx context.Context) (*session.RemoteCreationCatalog, error) {
	f.mu.Lock()
	f.catalogCalls++
	f.mu.Unlock()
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

func (f *fakeRemoteSessionRunner) WebAttachCommand(sessionID string, ignoreSize bool) (*exec.Cmd, error) {
	f.mu.Lock()
	f.attachCalls++
	f.attachIgnoreSizes = append(f.attachIgnoreSizes, ignoreSize)
	f.mu.Unlock()
	if f.attachErr != nil {
		return nil, f.attachErr
	}
	if f.attachCmdFn != nil {
		return f.attachCmdFn(sessionID)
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
		RemoteControl: true,
		RemoteFleet:   &fakeRemoteFleetLoader{snapshot: onlineRemoteSnapshot("mac")},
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
		srv := NewServer(Config{Token: "0123456789abcdef0123456789abcdef", WebMutations: true, RemoteControl: true, RemoteFleet: fleet})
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
		srv := NewServer(Config{Token: "0123456789abcdef0123456789abcdef", WebMutations: true, RemoteControl: true, RemoteFleet: fleet})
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
		srv := NewServer(Config{WebMutations: false, RemoteControl: true, RemoteFleet: fleet})
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
		req := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(`{"title":"a","tool":"claude","projectPath":"/tmp"}`))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})

	t.Run("rejects path-like account and unsafe control chars", func(t *testing.T) {
		srv := NewServer(Config{WebMutations: true, RemoteControl: true, RemoteFleet: fleet})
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
		srv := NewServer(Config{WebMutations: true, RemoteControl: true, RemoteFleet: offline})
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
		WebMutations:  true,
		RemoteControl: true,
		RemoteFleet:   &fakeRemoteFleetLoader{snapshot: onlineRemoteSnapshot("mac")},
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
		srv := NewServer(Config{RemoteControl: true, WebMutations: true, RemoteFleet: fleet})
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
		srv := NewServer(Config{ReadOnly: true, WebMutations: true, RemoteControl: true, RemoteFleet: fleet})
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
		srv := NewServer(Config{RemoteControl: true, WebMutations: true, RemoteFleet: fleet})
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
	srv := NewServer(Config{WebMutations: true, RemoteControl: true, RemoteFleet: fleet})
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

	roSrv := NewServer(Config{WebMutations: false, RemoteControl: true, RemoteFleet: fleet})
	roSrv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
	recRO := httptest.NewRecorder()
	roSrv.Handler().ServeHTTP(recRO, newLocalRequest(http.MethodDelete, "/api/remotes/mac/sessions/sess-1", nil))
	if recRO.Code != http.StatusForbidden {
		t.Fatalf("read-only delete: status = %d, want 403", recRO.Code)
	}
}

func TestRemoteCreateSession_CustomToolWithSpaceAndControlCharReject(t *testing.T) {
	runner := &fakeRemoteSessionRunner{
		createID: "custom-tool-1",
		catalog: &session.RemoteCreationCatalog{
			Version: 1,
			Tools: []session.RemoteCreationTool{
				{Name: "my custom tool", Kind: "agent"},
				{Name: "claude", Kind: "agent"},
			},
		},
	}
	fleet := &fakeRemoteFleetLoader{snapshot: onlineRemoteSnapshot("mac")}
	srv := NewServer(Config{WebMutations: true, RemoteControl: true, RemoteFleet: fleet})
	srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }

	// Remote-only custom tools declared in the remote's own catalog (including spaces)
	// are accepted without requiring a local registry entry.
	req := newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(
		`{"title":"custom","tool":"my custom tool","projectPath":"/srv/app"}`,
	))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("remote custom tool with space: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(runner.createdOpts) != 1 || runner.createdOpts[0].Tool != "my custom tool" {
		t.Fatalf("createdOpts = %+v, want Tool=%q", runner.createdOpts, "my custom tool")
	}

	// Arbitrary multi-word commands not present in the remote catalog and
	// control characters in any create field are rejected with 400.
	badPayloads := []string{
		`{"title":"cmd","tool":"python3 -m http.server","projectPath":"/srv/app"}`,
		`{"title":"bad\nline","tool":"claude","projectPath":"/srv/app"}`,
		`{"title":"ok","tool":"bad\ntool","projectPath":"/srv/app"}`,
		`{"title":"ok","tool":"claude","projectPath":"/srv/\u0000app"}`,
		`{"title":"ok","tool":"claude","projectPath":"/srv/app","modelId":"m\r1"}`,
	}
	for _, body := range badPayloads {
		badRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(badRec, newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(body)))
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("payload %s: status = %d, want 400", body, badRec.Code)
		}
	}
}

func TestRemoteSessionWS_SnapshotMissRespectsReadSemaphore(t *testing.T) {
	runner := &fakeRemoteSessionRunner{
		lookupResult: []session.RemoteSessionInfo{{ID: "brand-new", Title: "fresh"}},
	}
	fleet := &fakeRemoteFleetLoader{snapshot: onlineRemoteSnapshot("mac")}
	srv := NewServer(Config{WebMutations: true, RemoteControl: true, RemoteFleet: fleet})
	srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }

	// Saturate all read slots for "mac" before dialing a snapshot-miss session.
	readSlots := srv.remoteTimelineSlot("mac")
	for i := 0; i < cap(readSlots); i++ {
		readSlots <- struct{}{}
	}
	defer func() {
		for i := 0; i < cap(readSlots); i++ {
			<-readSlots
		}
	}()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/remotes/mac/sessions/brand-new", nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("saturated lookup: err=%v resp=%v, want 429", err, resp)
	}
	if runner.lookupCalls != 0 {
		t.Fatalf("LookupSessions called %d times while read semaphore was full, want 0", runner.lookupCalls)
	}
}

func TestRemoteSessionWS_ClosesAndReleasesSlotWhenBridgeExits(t *testing.T) {
	prevCap := remoteTerminalPerHost
	remoteTerminalPerHost = 1
	defer func() { remoteTerminalPerHost = prevCap }()

	runner := &fakeRemoteSessionRunner{
		attachCmdFn: func(string) (*exec.Cmd, error) {
			return exec.Command("sh", "-c", "printf 'bye\\n'"), nil
		},
	}
	fleet := &fakeRemoteFleetLoader{
		snapshot: onlineRemoteSnapshot("mac", session.RemoteSessionInfo{ID: "sess-exit", Title: "short"}),
	}
	srv := NewServer(Config{WebMutations: true, RemoteControl: true, RemoteFleet: fleet})
	srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/remotes/mac/sessions/sess-exit"

	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("first dial: %v", err)
	}
	defer conn.Close()

	// Drain until the server sends a CloseNormalClosure frame after the PTY exits.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var closeErr error
	for {
		if _, _, readErr := conn.ReadMessage(); readErr != nil {
			closeErr = readErr
			break
		}
	}
	if !websocket.IsCloseError(closeErr, websocket.CloseNormalClosure) {
		t.Fatalf("expected CloseNormalClosure when remote bridge exits, got: %v", closeErr)
	}

	// With remoteTerminalPerHost == 1, a subsequent dial must succeed once the
	// server handler returns and releases its per-remote terminal slot.
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn2, resp, dialErr := websocket.DefaultDialer.Dial(wsURL, nil)
		if dialErr == nil {
			_ = conn2.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("second dial after bridge exit failed (slot leaked): err=%v resp=%v", dialErr, resp)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func TestRemoteControlDisabledByDefault(t *testing.T) {
	runner := &fakeRemoteSessionRunner{}
	fleet := &fakeRemoteFleetLoader{
		snapshot: onlineRemoteSnapshot("mac", session.RemoteSessionInfo{ID: "sess-1", Title: "dev"}),
	}
	// RemoteControl omitted (defaults to false) even when WebMutations is true.
	srv := NewServer(Config{WebMutations: true, RemoteFleet: fleet})
	srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }

	// Existing read-only fleet listing stays unchanged.
	recFleet := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recFleet, newLocalRequest(http.MethodGet, "/api/remotes", nil))
	if recFleet.Code != http.StatusOK {
		t.Fatalf("GET /api/remotes = %d, want 200", recFleet.Code)
	}

	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/remotes/mac/catalog", ""},
		{http.MethodPost, "/api/remotes/mac/sessions", `{"title":"a","tool":"claude","projectPath":"/tmp"}`},
		{http.MethodDelete, "/api/remotes/mac/sessions/sess-1", ""},
		{http.MethodPost, "/api/remotes/mac/sessions/sess-1/start", ""},
		{http.MethodPost, "/api/remotes/mac/sessions/sess-1/stop", ""},
		{http.MethodPost, "/api/remotes/mac/sessions/sess-1/restart", ""},
	}
	for _, rt := range routes {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, newLocalRequest(rt.method, rt.path, strings.NewReader(rt.body)))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s with remote_control off: status = %d, want 403 (body=%s)", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/remotes/mac/sessions/sess-1", nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("WS with remote_control off: err=%v resp=%v, want 403", err, resp)
	}

	runner.mu.Lock()
	defer runner.mu.Unlock()
	if runner.catalogCalls != 0 || len(runner.createdOpts) != 0 || len(runner.actions) != 0 || runner.lookupCalls != 0 || runner.attachCalls != 0 {
		t.Fatalf("runner invoked while remote_control=false: catalog=%d create=%d actions=%d lookup=%d attach=%d",
			runner.catalogCalls, len(runner.createdOpts), len(runner.actions), runner.lookupCalls, runner.attachCalls)
	}
}

func TestRemoteRoutes_AuthOriginReadOnlyAndMutationsMatrix(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	fleet := &fakeRemoteFleetLoader{
		snapshot: onlineRemoteSnapshot("mac", session.RemoteSessionInfo{ID: "sess-1", Title: "dev"}),
	}
	type httpRoute struct {
		name     string
		method   string
		path     string
		body     string
		mutating bool
		wantOK   int
	}
	httpRoutes := []httpRoute{
		{"catalog", http.MethodGet, "/api/remotes/mac/catalog", "", false, http.StatusOK},
		{"create", http.MethodPost, "/api/remotes/mac/sessions", `{"title":"a","tool":"claude","projectPath":"/tmp"}`, true, http.StatusCreated},
		{"delete", http.MethodDelete, "/api/remotes/mac/sessions/sess-1", "", true, http.StatusOK},
		{"start", http.MethodPost, "/api/remotes/mac/sessions/sess-1/start", "", true, http.StatusOK},
		{"stop", http.MethodPost, "/api/remotes/mac/sessions/sess-1/stop", "", true, http.StatusOK},
		{"restart", http.MethodPost, "/api/remotes/mac/sessions/sess-1/restart", "", true, http.StatusOK},
	}

	makeServer := func(cfg Config) (*Server, *fakeRemoteSessionRunner) {
		runner := &fakeRemoteSessionRunner{}
		cfg.RemoteFleet = fleet
		srv := NewServer(cfg)
		srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
		return srv, runner
	}

	t.Run("unauthenticated returns 401 on every route", func(t *testing.T) {
		srv, _ := makeServer(Config{Token: token, WebMutations: true, RemoteControl: true})
		for _, rt := range httpRoutes {
			req := newLocalRequest(rt.method, rt.path, strings.NewReader(rt.body))
			req.Header.Set("Origin", "http://"+req.Host)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s unauth: status = %d, want 401", rt.name, rec.Code)
			}
		}
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		headers := http.Header{"Origin": {ts.URL}}
		_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/remotes/mac/sessions/sess-1", headers)
		if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("ws unauth: err=%v resp=%v, want 401", err, resp)
		}
	})

	t.Run("cross-origin blocked on mutations and WS; catalog emits no ACAO", func(t *testing.T) {
		srv, _ := makeServer(Config{Token: token, WebMutations: true, RemoteControl: true})
		for _, rt := range httpRoutes {
			req := newLocalRequest(rt.method, rt.path, strings.NewReader(rt.body))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Origin", "https://evil.example")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rt.mutating {
				if rec.Code != http.StatusForbidden {
					t.Fatalf("%s cross-origin: status = %d, want 403", rt.name, rec.Code)
				}
			} else if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
				t.Fatalf("%s unexpectedly set Access-Control-Allow-Origin=%q", rt.name, acao)
			}
		}
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		headers := http.Header{
			"Authorization": {"Bearer " + token},
			"Origin":        {"https://evil.example"},
		}
		_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/remotes/mac/sessions/sess-1", headers)
		if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("ws cross-origin: err=%v resp=%v, want 403", err, resp)
		}
	})

	t.Run("missing origin fails closed when token configured and allows loopback without token", func(t *testing.T) {
		srv, _ := makeServer(Config{Token: token, WebMutations: true, RemoteControl: true})
		for _, rt := range httpRoutes {
			if !rt.mutating {
				continue
			}
			req := newLocalRequest(rt.method, rt.path, strings.NewReader(rt.body))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s missing origin with token: status = %d, want 403", rt.name, rec.Code)
			}
		}
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		headers := http.Header{"Authorization": {"Bearer " + token}}
		_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/remotes/mac/sessions/sess-1", headers)
		if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("ws missing origin with token: err=%v resp=%v, want 403", err, resp)
		}

		// Loopback no-token mode still admits WS without Origin.
		openSrv, _ := makeServer(Config{WebMutations: true, RemoteControl: true})
		openTS := httptest.NewServer(openSrv.Handler())
		defer openTS.Close()
		conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(openTS.URL, "http")+"/ws/remotes/mac/sessions/sess-1", nil)
		if err != nil {
			t.Fatalf("loopback no-token ws missing origin: err=%v resp=%v", err, resp)
		}
		_ = conn.Close()
	})

	t.Run("owner with token and matching origin succeeds on every route", func(t *testing.T) {
		srv, _ := makeServer(Config{Token: token, WebMutations: true, RemoteControl: true})
		for _, rt := range httpRoutes {
			req := newLocalRequest(rt.method, rt.path, strings.NewReader(rt.body))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Origin", "http://"+req.Host)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != rt.wantOK {
				t.Fatalf("%s owner: status = %d, want %d (body=%s)", rt.name, rec.Code, rt.wantOK, rec.Body.String())
			}
		}
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		headers := http.Header{
			"Authorization": {"Bearer " + token},
			"Origin":        {ts.URL},
		}
		conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/remotes/mac/sessions/sess-1", headers)
		if err != nil {
			t.Fatalf("ws owner: err=%v resp=%v", err, resp)
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("read connected: %v", err)
			}
			if mt != websocket.TextMessage {
				continue
			}
			var msg wsServerMessage
			if json.Unmarshal(data, &msg) == nil && msg.Event == "connected" {
				if msg.ReadOnly {
					t.Fatalf("owner connected frame unexpectedly marked readOnly=true")
				}
				return
			}
		}
	})

	for _, mode := range []struct {
		name string
		cfg  Config
	}{
		{"ReadOnly blocks mutations and WS input", Config{RemoteControl: true, WebMutations: true, ReadOnly: true}},
		{"WebMutations=false blocks mutations and WS input", Config{RemoteControl: true, WebMutations: false, ReadOnly: false}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			srv, _ := makeServer(mode.cfg)
			for _, rt := range httpRoutes {
				req := newLocalRequest(rt.method, rt.path, strings.NewReader(rt.body))
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				if rt.mutating {
					if rec.Code != http.StatusForbidden {
						t.Fatalf("%s: status = %d, want 403", rt.name, rec.Code)
					}
				} else if rec.Code != http.StatusOK {
					t.Fatalf("%s: status = %d, want 200", rt.name, rec.Code)
				}
			}

			ts := httptest.NewServer(srv.Handler())
			defer ts.Close()
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/remotes/mac/sessions/sess-1", nil)
			if err != nil {
				t.Fatalf("ws dial: %v", err)
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

			sawReadOnlyConnected := false
			for !sawReadOnlyConnected {
				mt, data, err := conn.ReadMessage()
				if err != nil {
					t.Fatalf("read connected: %v", err)
				}
				if mt != websocket.TextMessage {
					continue
				}
				var msg wsServerMessage
				if json.Unmarshal(data, &msg) == nil && msg.Event == "connected" {
					if !msg.ReadOnly {
						t.Fatalf("expected connected.readOnly=true")
					}
					sawReadOnlyConnected = true
				}
			}
			if err := conn.WriteJSON(wsClientMessage{Type: "input", Data: "echo pwned\n"}); err != nil {
				t.Fatalf("write input: %v", err)
			}
			for {
				mt, data, err := conn.ReadMessage()
				if err != nil {
					t.Fatalf("read READ_ONLY error: %v", err)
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
	}
}

func TestRemoteCreateSession_HostileInputs(t *testing.T) {
	runner := &fakeRemoteSessionRunner{}
	fleet := &fakeRemoteFleetLoader{snapshot: onlineRemoteSnapshot("mac")}
	srv := NewServer(Config{WebMutations: true, RemoteControl: true, RemoteFleet: fleet})
	srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }

	cases := []struct {
		name    string
		payload string
	}{
		{"bidi title", `{"title":"safe\u202eevil","tool":"claude","projectPath":"/tmp"}`},
		{"bidi path", `{"title":"ok","tool":"claude","projectPath":"/tmp/\u202eevil"}`},
		{"bidi group", `{"title":"ok","tool":"claude","projectPath":"/tmp","groupPath":"ml/\u202e"}`},
		{"ansi title", `{"title":"ok\u001b[31m","tool":"claude","projectPath":"/tmp"}`},
		{"ansi path", `{"title":"ok","tool":"claude","projectPath":"/tmp/\u001b[2J"}`},
		{"nul byte in path", `{"title":"ok","tool":"claude","projectPath":"/tmp/\u0000x"}`},
		{"newline in title", `{"title":"a\nb","tool":"claude","projectPath":"/tmp"}`},
		{"shell semicolon in tool", `{"title":"ok","tool":"claude;id","projectPath":"/tmp"}`},
		{"shell pipe in tool", `{"title":"ok","tool":"claude|cat","projectPath":"/tmp"}`},
		{"command subst in tool", `{"title":"ok","tool":"$(whoami)","projectPath":"/tmp"}`},
		{"backtick in tool", "{\"title\":\"ok\",\"tool\":\"`id`\",\"projectPath\":\"/tmp\"}"},
		{"leading dash tool", `{"title":"ok","tool":"-c","projectPath":"/tmp"}`},
		{"tilde account", `{"title":"ok","tool":"claude","projectPath":"/tmp","account":"~/.claude"}`},
		{"dotdot account", `{"title":"ok","tool":"claude","projectPath":"/tmp","account":"../work"}`},
		{"slash account", `{"title":"ok","tool":"claude","projectPath":"/tmp","account":"a/b"}`},
		{"backslash account", `{"title":"ok","tool":"claude","projectPath":"/tmp","account":"a\\b"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(tc.payload)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
			}
		})
	}

	t.Run("oversized body rejected with 413", func(t *testing.T) {
		huge := `{"title":"` + strings.Repeat("a", 70<<10) + `","tool":"claude","projectPath":"/tmp"}`
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, newLocalRequest(http.MethodPost, "/api/remotes/mac/sessions", strings.NewReader(huge)))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized body status = %d, want 413 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.createdOpts) != 0 {
		t.Fatalf("hostile inputs reached CreateSessionWithOptions: %+v", runner.createdOpts)
	}
}

func TestRemoteSessionWS_LimitsResizeInputRateAndShutdown(t *testing.T) {
	origCap := remoteTerminalPerHost
	t.Cleanup(func() { remoteTerminalPerHost = origCap })
	remoteTerminalPerHost = 1

	runner := &fakeRemoteSessionRunner{}
	fleet := &fakeRemoteFleetLoader{
		snapshot: onlineRemoteSnapshot("mac", session.RemoteSessionInfo{ID: "sess-1", Title: "dev"}),
	}
	srv := NewServer(Config{RemoteControl: true, WebMutations: true, RemoteFleet: fleet})
	srv.wsLimits = remoteWSLimits{
		maxMessageBytes:  512,
		inputRatePerSec:  rate.Limit(1),
		inputRateBurst:   3,
		inputBytesPerSec: rate.Limit(64),
		inputBytesBurst:  64,
		inputMaxWait:     50 * time.Millisecond,
	}
	srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/remotes/mac/sessions/sess-1"

	waitAttached := func(t *testing.T, conn *websocket.Conn) {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("waiting for terminal_attached: %v", err)
			}
			if mt != websocket.TextMessage {
				continue
			}
			var msg wsServerMessage
			if json.Unmarshal(data, &msg) == nil && msg.Event == "terminal_attached" {
				return
			}
		}
	}

	waitErrorCode := func(t *testing.T, conn *websocket.Conn, wantCode string) {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("waiting for error %s: %v", wantCode, err)
			}
			if mt != websocket.TextMessage {
				continue
			}
			var msg wsServerMessage
			if json.Unmarshal(data, &msg) == nil && msg.Type == "error" && msg.Code == wantCode {
				return
			}
		}
	}

	dialWhenSlotFree := func(t *testing.T) *websocket.Conn {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
			if err == nil {
				return conn
			}
			if time.Now().After(deadline) {
				t.Fatalf("dial failed (slot not released?): err=%v resp=%v", err, resp)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	// 1. Oversized resize, byte-rate limit, and frame-rate limit.
	conn := dialWhenSlotFree(t)
	waitAttached(t, conn)
	if err := conn.WriteJSON(wsClientMessage{Type: "resize", Cols: 65536, Rows: 24}); err != nil {
		t.Fatalf("write oversized resize: %v", err)
	}
	waitErrorCode(t, conn, "RESIZE_FAILED")

	// Single input exceeding inputBytesBurst (64) hits byte rate limiter.
	if err := conn.WriteJSON(wsClientMessage{Type: "input", Data: strings.Repeat("b", 80)}); err != nil {
		t.Fatalf("write over-burst bytes: %v", err)
	}
	waitErrorCode(t, conn, ErrCodeRateLimited)

	// Rapid burst of small frames hits frame rate limiter (burst 3, maxWait 50ms).
	for i := 0; i < 4; i++ {
		if err := conn.WriteJSON(wsClientMessage{Type: "input", Data: "x"}); err != nil {
			t.Fatalf("write input %d: %v", i, err)
		}
	}
	waitErrorCode(t, conn, ErrCodeRateLimited)

	// 2. Oversized inbound message (> 512 bytes) triggers CloseMessageTooBig (1009).
	oversized := wsClientMessage{Type: "input", Data: strings.Repeat("A", 1024)}
	if err := conn.WriteJSON(oversized); err != nil {
		t.Fatalf("write oversized msg: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var tooBigErr error
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			tooBigErr = err
			break
		}
	}
	if !websocket.IsCloseError(tooBigErr, websocket.CloseMessageTooBig) {
		t.Fatalf("expected CloseMessageTooBig (1009) for oversized inbound message, got: %v", tooBigErr)
	}
	_ = conn.Close()

	// 3. Server Shutdown promptly closes an active remote WS and joins its workers.
	conn2 := dialWhenSlotFree(t)
	defer conn2.Close()
	waitAttached(t, conn2)

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	// Shutdown must join active terminal handlers (including bridge cleanup)
	// before returning, so the per-remote terminal slot is released promptly.
	if got := len(srv.remoteTerminalSlot("mac")); got != 0 {
		t.Fatalf("remote terminal slots still held after Shutdown returned: %d", got)
	}
	_ = conn2.SetReadDeadline(time.Now().Add(5 * time.Second))
	var closeErr error
	for {
		if _, _, err := conn2.ReadMessage(); err != nil {
			closeErr = err
			break
		}
	}
	if !websocket.IsCloseError(closeErr, websocket.CloseGoingAway) {
		t.Fatalf("expected CloseGoingAway on Shutdown, got: %v", closeErr)
	}
}

func TestRemoteSessionWS_PhoneIgnoreSizeAndDesktopAttach(t *testing.T) {
	runner := &fakeRemoteSessionRunner{}
	fleet := &fakeRemoteFleetLoader{
		snapshot: onlineRemoteSnapshot("mac", session.RemoteSessionInfo{ID: "sess-1", Title: "dev"}),
	}
	srv := NewServer(Config{RemoteControl: true, WebMutations: true, RemoteFleet: fleet})
	srv.remoteSessionRunner = func(string) (remoteSessionRunner, error) { return runner, nil }
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	baseURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/remotes/mac/sessions/sess-1"

	// Phone terminal sends ?ignore-size=1; desktop omits it.
	phoneConn, resp, err := websocket.DefaultDialer.Dial(baseURL+"?ignore-size=1", nil)
	if err != nil {
		t.Fatalf("phone dial: %v (resp=%v)", err, resp)
	}
	_ = phoneConn.Close()

	desktopConn, resp, err := websocket.DefaultDialer.Dial(baseURL, nil)
	if err != nil {
		t.Fatalf("desktop dial: %v (resp=%v)", err, resp)
	}
	_ = desktopConn.Close()

	runner.mu.Lock()
	got := append([]bool(nil), runner.attachIgnoreSizes...)
	runner.mu.Unlock()
	if len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("attachIgnoreSizes = %v, want [true false] (phone then desktop)", got)
	}
}

func TestServerShutdown_ReturnsContextErrWhenTerminalJoinTimesOut(t *testing.T) {
	srv := NewServer(Config{RemoteControl: true, WebMutations: true})

	// Simulate an active terminal handler whose teardown exceeds Shutdown's deadline.
	srv.terminalWSWG.Add(1)
	defer srv.terminalWSWG.Done()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := srv.Shutdown(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown err = %v, want context.DeadlineExceeded", err)
	}
}
