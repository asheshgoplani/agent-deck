package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"golang.org/x/time/rate"
)

const approvalPaneA = `• Running curl https://example.com

  Would you like to run the following command?

  $ curl https://example.com

› 1. Yes, proceed (y)
  2. Yes, and don't ask again for commands that start with ` + "`curl`" + ` (p)
  3. No, and tell Codex what to do differently (esc)
`

var approvalPaneB = strings.ReplaceAll(approvalPaneA, "example.com", "example.org")

const approvalPaneIdle = "› \n  gpt-5.4 · /tmp/project\n"

// approvalPane is a fake Codex pane. Capture i shows panes[i] (the last one
// repeats) until a key is sent, then afterKey. Capture number failCapture
// (1-based) fails. SendNamedKey records the key, then returns sendErr.
type approvalPane struct {
	panes       []string
	captures    int
	afterKey    string
	keys        []string
	failCapture int
	sendErr     error
}

func (p *approvalPane) CapturePaneFresh() (string, error) {
	if len(p.keys) > 0 {
		return p.afterKey, nil
	}
	p.captures++
	if p.captures == p.failCapture {
		return "", errors.New("capture failed")
	}
	return p.panes[min(p.captures-1, len(p.panes)-1)], nil
}

func (p *approvalPane) SendNamedKey(key string) error {
	p.keys = append(p.keys, key)
	return p.sendErr
}

var inputPromptTestSeq atomic.Int64

type inputPromptTestEnv struct {
	srv  *Server
	id   string
	pane *approvalPane
}

type inputPromptTestOpts struct {
	cfg     Config
	tool    string
	stopped bool
	ssh     bool
}

func newInputPromptTestServer(t *testing.T, o inputPromptTestOpts, pane *approvalPane) *inputPromptTestEnv {
	t.Helper()
	env := &inputPromptTestEnv{id: fmt.Sprintf("input-prompt-test-%d", inputPromptTestSeq.Add(1)), pane: pane}
	tool := o.tool
	if tool == "" {
		tool = "codex"
	}
	inst := session.NewInstanceWithTool("approve", t.TempDir(), tool)
	inst.ID = env.id
	if o.ssh {
		inst.SSHHost = "build-box"
	}
	o.cfg.ListenAddr = "127.0.0.1:0"
	env.srv = NewServer(o.cfg)
	service := NewSessionDataService("")
	service.openStorage = func(string) (storageLoader, error) {
		return &fakeStorage{instances: []*session.Instance{inst}, profile: "_test"}, nil
	}
	env.srv.menuData = service

	oldTarget, oldVerify := inputPromptTarget, inputPromptVerify
	t.Cleanup(func() { inputPromptTarget, inputPromptVerify = oldTarget, oldVerify })
	inputPromptTarget = func(*session.Instance) send.CodexApprovalTarget {
		if o.stopped {
			return nil
		}
		return pane
	}
	inputPromptVerify = send.CodexApprovalOptions{VerifyTimeout: 20 * time.Millisecond, PollInterval: time.Millisecond}
	return env
}

type inputPromptRequest struct {
	method, path, body string
	origin, bearer     string
}

func (e *inputPromptTestEnv) do(req inputPromptRequest) *httptest.ResponseRecorder {
	if req.method == "" {
		req.method = http.MethodPost
	}
	if req.path == "" {
		req.path = "/api/sessions/" + e.id + "/input-prompt/choice"
	}
	r := newLocalRequest(req.method, req.path, strings.NewReader(req.body))
	r.Header.Set("Content-Type", "application/json")
	if req.origin != "" {
		r.Header.Set("Origin", req.origin)
	}
	if req.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+req.bearer)
	}
	rr := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rr, r)
	return rr
}

func (e *inputPromptTestEnv) read(t *testing.T) *inputPrompt {
	t.Helper()
	return e.readResponse(t).Prompt
}

func (e *inputPromptTestEnv) readResponse(t *testing.T) inputPromptResponse {
	t.Helper()
	rr := e.do(inputPromptRequest{method: http.MethodGet, path: "/api/sessions/" + e.id + "/input-prompt"})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET input-prompt: %d %s", rr.Code, rr.Body.String())
	}
	var resp inputPromptResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %s: %v", rr.Body.String(), err)
	}
	return resp
}

func (e *inputPromptTestEnv) choose(promptID, choice string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"prompt_id": promptID, "choice": choice})
	return e.do(inputPromptRequest{body: string(b), origin: "http://localhost"})
}

// currentPromptID is the id the GET route gives now, or "unread-prompt" when
// it gives none (stopped, not Codex, unknown session).
func (e *inputPromptTestEnv) currentPromptID() string {
	rr := e.do(inputPromptRequest{method: http.MethodGet, path: "/api/sessions/" + e.id + "/input-prompt", bearer: e.srv.cfg.Token})
	var resp inputPromptResponse
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &resp) != nil || resp.Prompt == nil {
		return "unread-prompt"
	}
	return resp.Prompt.ID
}

func TestInputPromptRead(t *testing.T) {
	for _, tc := range []struct {
		name       string
		opts       inputPromptTestOpts
		pane       string
		wantPrompt bool
		canAnswer  bool
	}{
		{name: "prompt shown", opts: inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane: approvalPaneA, wantPrompt: true, canAnswer: true},
		{name: "prompt shown read-only", opts: inputPromptTestOpts{cfg: Config{ReadOnly: true, WebMutations: true}}, pane: approvalPaneA, wantPrompt: true},
		{name: "prompt shown mutations off", pane: approvalPaneA, wantPrompt: true},
		{name: "no prompt", opts: inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane: approvalPaneIdle, canAnswer: true},
		{name: "not running", opts: inputPromptTestOpts{stopped: true}, pane: approvalPaneA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newInputPromptTestServer(t, tc.opts, &approvalPane{panes: []string{tc.pane}})
			resp := env.readResponse(t)
			got := resp.Prompt
			if len(env.pane.keys) != 0 {
				t.Fatalf("GET sent keys %v", env.pane.keys)
			}
			if resp.CanAnswer != tc.canAnswer {
				t.Fatalf("can_answer = %v, want %v", resp.CanAnswer, tc.canAnswer)
			}
			if !tc.wantPrompt {
				if got != nil {
					t.Fatalf("prompt = %+v, want null", got)
				}
				return
			}
			if got == nil || got.ID == "" || got.ID != env.read(t).ID || got.Kind != "codex_approval" || !got.Answerable || got.Answered {
				t.Fatalf("prompt = %+v", got)
			}
			if !strings.Contains(got.Question, "$ curl https://example.com") {
				t.Fatalf("question = %q", got.Question)
			}
			want := []inputPromptOption{
				{Choice: "1", Label: "Yes, proceed (y)"},
				{Choice: "2", Label: "Yes, and don't ask again for commands that start with `curl` (p)"},
				{Choice: "3", Label: "No, and tell Codex what to do differently (esc)"},
			}
			if fmt.Sprint(got.Options) != fmt.Sprint(want) {
				t.Fatalf("options = %+v, want %+v", got.Options, want)
			}
		})
	}
}

func TestInputPromptReadRefusals(t *testing.T) {
	for _, tc := range []struct {
		name     string
		opts     inputPromptTestOpts
		path     string
		method   string
		wantCode int
		wantErr  string
	}{
		{name: "unknown session", path: "/api/sessions/missing/input-prompt", wantCode: 404, wantErr: ErrCodeNotFound},
		{name: "not codex", opts: inputPromptTestOpts{tool: "claude"}, wantCode: 409, wantErr: ErrCodeUnsupported},
		{name: "ssh session", opts: inputPromptTestOpts{ssh: true}, wantCode: 409, wantErr: ErrCodeUnsupportedSession},
		{name: "missing token", opts: inputPromptTestOpts{cfg: Config{Token: "secret"}}, wantCode: 401, wantErr: ErrCodeUnauthorized},
		{name: "wrong method", method: http.MethodPut, wantCode: 405, wantErr: ErrCodeMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newInputPromptTestServer(t, tc.opts, &approvalPane{panes: []string{approvalPaneA}})
			if tc.path == "" {
				tc.path = "/api/sessions/" + env.id + "/input-prompt"
			}
			if tc.method == "" {
				tc.method = http.MethodGet
			}
			wantAPIError(t, env.do(inputPromptRequest{method: tc.method, path: tc.path, origin: "http://localhost"}), tc.wantCode, tc.wantErr)
			if len(env.pane.keys) != 0 {
				t.Fatalf("sent keys %v", env.pane.keys)
			}
		})
	}
}

func TestInputPromptChoicePressesOneKey(t *testing.T) {
	for _, choice := range []string{"1", "2", "3"} {
		t.Run(choice, func(t *testing.T) {
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle})
			prompt := env.read(t)
			rr := env.choose(prompt.ID, choice)
			if rr.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			var resp inputPromptChoiceResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Outcome != "answered" || fmt.Sprint(resp.OptionNumber) != choice {
				t.Fatalf("response = %+v", resp)
			}
			if fmt.Sprint(env.pane.keys) != "["+choice+"]" {
				t.Fatalf("keys = %v, want exactly [%s]", env.pane.keys, choice)
			}

			// The prompt is gone: the same tap again sends nothing.
			wantAPIError(t, env.choose(prompt.ID, choice), http.StatusConflict, ErrCodeNoPrompt)
			if len(env.pane.keys) != 1 {
				t.Fatalf("a repeated tap sent keys %v", env.pane.keys)
			}
		})
	}
}

func TestInputPromptChoiceNextPrompt(t *testing.T) {
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneB})
	first := env.read(t).ID
	rr := env.choose(first, "1")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"next_prompt"`) {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if next := env.read(t); next == nil || next.ID == first || !strings.Contains(next.Question, "example.org") || next.Answered {
		t.Fatalf("next prompt = %+v", next)
	}
}

func TestInputPromptChoiceStalePromptSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		panes []string
	}{
		// Captures: GET, then the handler's read before the answer.
		{name: "changed before the request", panes: []string{approvalPaneA, approvalPaneB}},
		// Captures: GET, handler read, then ApproveCodexPrompt's confirm.
		{name: "changed right before the key", panes: []string{approvalPaneA, approvalPaneA, approvalPaneB}},
		{name: "changed between confirm and key", panes: []string{approvalPaneA, approvalPaneA, approvalPaneA, approvalPaneB}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: tc.panes})
			wantAPIError(t, env.choose(env.read(t).ID, "1"), http.StatusConflict, ErrCodePromptChanged)
			if len(env.pane.keys) != 0 {
				t.Fatalf("a changed prompt received keys %v", env.pane.keys)
			}
		})
	}

	t.Run("gone", func(t *testing.T) {
		env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA, approvalPaneIdle}})
		wantAPIError(t, env.choose(env.read(t).ID, "1"), http.StatusConflict, ErrCodeNoPrompt)
		if len(env.pane.keys) != 0 {
			t.Fatalf("sent keys %v", env.pane.keys)
		}
	})
}

func TestInputPromptChoiceNeverResendsUnconfirmed(t *testing.T) {
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneA})
	prompt := env.read(t)
	wantAPIError(t, env.choose(prompt.ID, "1"), http.StatusConflict, ErrCodeAnswerUnconfirmed)
	if len(env.pane.keys) != 1 {
		t.Fatalf("keys = %v, want one", env.pane.keys)
	}
	if again := env.read(t); again == nil || again.ID != prompt.ID || !again.Answered {
		t.Fatalf("prompt after an unconfirmed answer = %+v, want answered", again)
	}
	wantAPIError(t, env.choose(prompt.ID, "1"), http.StatusConflict, ErrCodeAlreadyAnswered)
	wantAPIError(t, env.choose(prompt.ID, "3"), http.StatusConflict, ErrCodeAlreadyAnswered)
	if len(env.pane.keys) != 1 {
		t.Fatalf("an unconfirmed answer was resent: keys = %v", env.pane.keys)
	}
}

func TestInputPromptChoiceRefusals(t *testing.T) {
	const local = "http://localhost"
	mut := Config{WebMutations: true}
	for _, tc := range []struct {
		name        string
		opts        inputPromptTestOpts
		rateLimited bool
		req         inputPromptRequest
		goodID      bool
		choice      string
		wantCode    int
		wantErr     string
	}{
		{name: "read-only", opts: inputPromptTestOpts{cfg: Config{ReadOnly: true, WebMutations: true}}, req: inputPromptRequest{origin: local}, goodID: true, wantCode: 403, wantErr: ErrCodeReadOnly},
		{name: "mutations off", req: inputPromptRequest{origin: local}, goodID: true, wantCode: 403, wantErr: ErrCodeForbidden},
		{name: "missing token", opts: inputPromptTestOpts{cfg: Config{WebMutations: true, Token: "secret"}}, req: inputPromptRequest{origin: local}, goodID: true, wantCode: 401, wantErr: ErrCodeUnauthorized},
		{name: "wrong token", opts: inputPromptTestOpts{cfg: Config{WebMutations: true, Token: "secret"}}, req: inputPromptRequest{origin: local, bearer: "nope"}, goodID: true, wantCode: 401, wantErr: ErrCodeUnauthorized},
		{name: "missing csrf origin with token", opts: inputPromptTestOpts{cfg: Config{WebMutations: true, Token: "secret"}}, req: inputPromptRequest{bearer: "secret"}, goodID: true, wantCode: 403, wantErr: ErrCodeCSRF},
		{name: "cross origin", opts: inputPromptTestOpts{cfg: mut}, req: inputPromptRequest{origin: "https://evil.example"}, goodID: true, wantCode: 403, wantErr: ErrCodeCSRF},
		{name: "rate limited", opts: inputPromptTestOpts{cfg: mut}, rateLimited: true, req: inputPromptRequest{origin: local}, goodID: true, wantCode: 429, wantErr: ErrCodeRateLimited},
		{name: "unknown session", opts: inputPromptTestOpts{cfg: mut}, req: inputPromptRequest{origin: local, path: "/api/sessions/missing/input-prompt/choice"}, goodID: true, wantCode: 404, wantErr: ErrCodeNotFound},
		{name: "not codex", opts: inputPromptTestOpts{cfg: mut, tool: "claude"}, req: inputPromptRequest{origin: local}, goodID: true, wantCode: 409, wantErr: ErrCodeUnsupported},
		{name: "ssh session", opts: inputPromptTestOpts{cfg: mut, ssh: true}, req: inputPromptRequest{origin: local}, goodID: true, wantCode: 409, wantErr: ErrCodeUnsupportedSession},
		{name: "not running", opts: inputPromptTestOpts{cfg: mut, stopped: true}, req: inputPromptRequest{origin: local}, goodID: true, wantCode: 409, wantErr: ErrCodeNotRunning},
		{name: "bad json", opts: inputPromptTestOpts{cfg: mut}, req: inputPromptRequest{origin: local, body: `{"prompt_id":`}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "missing prompt_id", opts: inputPromptTestOpts{cfg: mut}, req: inputPromptRequest{origin: local, body: `{"choice":"1"}`}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "missing choice", opts: inputPromptTestOpts{cfg: mut}, req: inputPromptRequest{origin: local}, goodID: true, choice: "-", wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "choice not displayed", opts: inputPromptTestOpts{cfg: mut}, req: inputPromptRequest{origin: local}, goodID: true, choice: "4", wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "named choice", opts: inputPromptTestOpts{cfg: mut}, req: inputPromptRequest{origin: local}, goodID: true, choice: "once", wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "wrong method", opts: inputPromptTestOpts{cfg: mut}, req: inputPromptRequest{method: http.MethodGet}, wantCode: 405, wantErr: ErrCodeMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newInputPromptTestServer(t, tc.opts, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle})
			if tc.rateLimited {
				env.srv.mutationLimiter = rate.NewLimiter(0, 0)
			}
			if tc.goodID {
				choice := tc.choice
				switch choice {
				case "":
					choice = "1"
				case "-":
					choice = ""
				}
				b, _ := json.Marshal(map[string]string{"prompt_id": env.currentPromptID(), "choice": choice})
				tc.req.body = string(b)
			}
			wantAPIError(t, env.do(tc.req), tc.wantCode, tc.wantErr)
			if len(env.pane.keys) != 0 {
				t.Fatalf("a refused answer sent keys %v", env.pane.keys)
			}
		})
	}
}

func TestInputPromptChoiceAcceptsTokenWithSameOrigin(t *testing.T) {
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true, Token: "secret"}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle})
	b, _ := json.Marshal(map[string]string{"prompt_id": env.currentPromptID(), "choice": "1"})
	rr := env.do(inputPromptRequest{body: string(b), origin: "http://localhost", bearer: "secret"})
	if rr.Code != http.StatusOK || fmt.Sprint(env.pane.keys) != "[1]" {
		t.Fatalf("status=%d keys=%v body=%s", rr.Code, env.pane.keys, rr.Body.String())
	}
}

func TestInputPromptChoiceLocksPerSession(t *testing.T) {
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle})
	id := env.read(t).ID
	answer := func() <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- env.choose(id, "1") }()
		return done
	}

	// Another session answering does not block this one.
	unlockOther := inputPromptGate.lock(inputPromptKey("_test", env.id+"-other"))
	select {
	case rr := <-answer():
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
	case <-time.After(5 * time.Second):
		unlockOther()
		t.Fatal("an answer waited on another session's lock")
	}
	unlockOther()
	if len(env.pane.keys) != 1 {
		t.Fatalf("keys = %v, want one", env.pane.keys)
	}

	// Two answers to one session run one after the other.
	unlock := inputPromptGate.lock(inputPromptKey("_test", env.id))
	done := answer()
	select {
	case rr := <-done:
		unlock()
		t.Fatalf("an answer ran while its session was locked: %d %s", rr.Code, rr.Body.String())
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case rr := <-done:
		wantAPIError(t, rr, http.StatusConflict, ErrCodeNoPrompt)
	case <-time.After(5 * time.Second):
		t.Fatal("the answer never ran after the lock was released")
	}
	if len(env.pane.keys) != 1 {
		t.Fatalf("keys = %v, want one", env.pane.keys)
	}
}

func TestInputPromptChoiceFailureBeforeKeyStaysAnswerable(t *testing.T) {
	// Captures: GET, handler read, then ApproveCodexPrompt's first read fails.
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle, failCapture: 3})
	id := env.read(t).ID
	wantAPIError(t, env.choose(id, "1"), http.StatusInternalServerError, ErrCodeNotSent)
	if len(env.pane.keys) != 0 {
		t.Fatalf("keys = %v, want none", env.pane.keys)
	}
	if again := env.read(t); again == nil || again.ID != id || again.Answered {
		t.Fatalf("prompt after a failure before the key = %+v, want answerable", again)
	}
	if rr := env.choose(id, "1"); rr.Code != http.StatusOK || fmt.Sprint(env.pane.keys) != "[1]" {
		t.Fatalf("status=%d keys=%v body=%s", rr.Code, env.pane.keys, rr.Body.String())
	}
}

func TestInputPromptChoiceFailureAtKeyLocksPrompt(t *testing.T) {
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneA, sendErr: errors.New("send-keys failed")})
	id := env.read(t).ID
	wantAPIError(t, env.choose(id, "1"), http.StatusInternalServerError, ErrCodeInternalError)
	if again := env.read(t); again == nil || again.ID != id || !again.Answered {
		t.Fatalf("prompt after a failed send = %+v, want answered", again)
	}
	wantAPIError(t, env.choose(id, "1"), http.StatusConflict, ErrCodeAlreadyAnswered)
	if len(env.pane.keys) != 1 {
		t.Fatalf("keys = %v, want one attempt", env.pane.keys)
	}
}

func TestInputPromptOccurrence(t *testing.T) {
	t.Run("same text asked again gets a new id", func(t *testing.T) {
		for _, between := range []string{approvalPaneIdle, approvalPaneB} {
			// Captures: GET, GET (in between), GET (asked again), then the POSTs.
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA, between, approvalPaneA}, afterKey: approvalPaneIdle})
			stale := env.read(t).ID
			env.read(t)
			again := env.read(t)
			if again == nil || again.ID == stale || !strings.Contains(again.Question, "example.com") {
				t.Fatalf("re-asked prompt = %+v, want a new id for the same text", again)
			}
			wantAPIError(t, env.choose(stale, "1"), http.StatusConflict, ErrCodePromptChanged)
			if len(env.pane.keys) != 0 {
				t.Fatalf("a stale id sent keys %v", env.pane.keys)
			}
			if rr := env.choose(again.ID, "1"); rr.Code != http.StatusOK || fmt.Sprint(env.pane.keys) != "[1]" {
				t.Fatalf("status=%d keys=%v body=%s", rr.Code, env.pane.keys, rr.Body.String())
			}
		}
	})

	t.Run("same occurrence keeps its id", func(t *testing.T) {
		env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle})
		id := env.read(t).ID
		for range 3 {
			if got := env.read(t); got == nil || got.ID != id {
				t.Fatalf("id changed while the prompt stayed on screen: %+v", got)
			}
		}
		if rr := env.choose(id, "1"); rr.Code != http.StatusOK || fmt.Sprint(env.pane.keys) != "[1]" {
			t.Fatalf("status=%d keys=%v body=%s", rr.Code, env.pane.keys, rr.Body.String())
		}
	})

	t.Run("a web answer ends the occurrence", func(t *testing.T) {
		env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle})
		first := env.read(t).ID
		if rr := env.choose(first, "1"); rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		// Codex asks the same thing again with no read in between.
		env.pane.keys, env.pane.captures, env.pane.panes = nil, 0, []string{approvalPaneA}
		wantAPIError(t, env.choose(first, "1"), http.StatusConflict, ErrCodePromptChanged)
		if len(env.pane.keys) != 0 {
			t.Fatalf("a stale id sent keys %v", env.pane.keys)
		}
	})

	t.Run("ids differ between sessions and profiles", func(t *testing.T) {
		if inputPromptID("p", "a", "f", 1) == inputPromptID("p", "b", "f", 1) ||
			inputPromptID("p", "a", "f", 1) == inputPromptID("q", "a", "f", 1) ||
			inputPromptID("p", "a", "f", 1) == inputPromptID("p", "a", "f", 2) {
			t.Fatal("prompt ids collide")
		}
	})
}

const approvalMenu = `› 1. Yes, proceed (y)
  2. Yes, and don't ask again for commands that start with ` + "`bash`" + ` (p)
  3. No, and tell Codex what to do differently (esc)

  Press enter to confirm or esc to cancel
`

// longApprovalPane is a request whose command runs over 12 lines.
func longApprovalPane(firstLine string) string {
	var b strings.Builder
	b.WriteString("• Running bash\n\n  Would you like to run the following command?\n\n")
	b.WriteString("  $ " + firstLine + "\n")
	for i := 0; i < 14; i++ {
		fmt.Fprintf(&b, "      echo step %d\n", i)
	}
	b.WriteString("  EOF\n\n")
	return b.String() + approvalMenu
}

func TestInputPromptShowsWholeRequest(t *testing.T) {
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{longApprovalPane("bash <<'EOF' # first line")}, afterKey: approvalPaneIdle})
	got := env.read(t)
	if got == nil || !got.Answerable {
		t.Fatalf("prompt = %+v", got)
	}
	for _, want := range []string{"Would you like to run the following command?", "$ bash <<'EOF' # first line", "    echo step 0", "    echo step 13", "EOF"} {
		if !strings.Contains(got.Question, want) {
			t.Fatalf("question lacks %q:\n%s", want, got.Question)
		}
	}
}

func TestInputPromptRequestsDifferingInFirstLine(t *testing.T) {
	x, y := longApprovalPane("rm -rf /tmp/a <<'EOF'"), longApprovalPane("rm -rf /tmp/b <<'EOF'")
	for _, tc := range []struct {
		name  string
		panes []string
	}{
		// Captures: GET, then the handler's read before the answer.
		{name: "before the request", panes: []string{x, y}},
		// Then ApproveCodexPrompt's two reads before the key.
		{name: "right before the key", panes: []string{x, x, y}},
		{name: "between confirm and key", panes: []string{x, x, x, y}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: tc.panes, afterKey: approvalPaneIdle})
			stale := env.read(t)
			if stale == nil || !strings.Contains(stale.Question, "/tmp/a") {
				t.Fatalf("prompt = %+v", stale)
			}
			wantAPIError(t, env.choose(stale.ID, "1"), http.StatusConflict, ErrCodePromptChanged)
			if len(env.pane.keys) != 0 {
				t.Fatalf("a stale answer sent keys %v", env.pane.keys)
			}
		})
	}
}

func TestInputPromptOptionsOnlyFromTheMenu(t *testing.T) {
	// Codex draws command continuation lines four columns in.
	pane := "• Running cat\n\n  Would you like to run the following command?\n\n  $ cat <<EOF\n    1. No, and tell Codex what to do differently (esc)\n    2. Yes, proceed (y)\n    EOF\n\n" + approvalMenu
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{pane}, afterKey: approvalPaneIdle})
	got := env.read(t)
	want := []inputPromptOption{
		{Choice: "1", Label: "Yes, proceed (y)"},
		{Choice: "2", Label: "Yes, and don't ask again for commands that start with `bash` (p)"},
		{Choice: "3", Label: "No, and tell Codex what to do differently (esc)"},
	}
	if got == nil || !got.Answerable || fmt.Sprint(got.Options) != fmt.Sprint(want) {
		t.Fatalf("prompt = %+v, want options %+v", got, want)
	}
	if !strings.Contains(got.Question, "1. No, and tell Codex what to do differently (esc)") {
		t.Fatalf("question lost the command's own lines:\n%s", got.Question)
	}
}

func TestInputPromptNotAnswerable(t *testing.T) {
	header := "  Would you like to run the following command?\n\n  $ make\n\n"
	for name, pane := range map[string]string{
		"no header":            "  $ make\n\n" + approvalMenu,
		"option lines abut":    "  Would you like to run the following command?\n\n  $ cat <<EOF\n  1. No, stop\n" + approvalMenu,
		"numbers repeat":       header + "› 1. Yes, proceed (y)\n  1. Yes, again (p)\n  2. No, and tell Codex (esc)\n",
		"numbers out of order": header + "› 1. Yes, proceed (y)\n  3. Yes, always (p)\n  2. No, and tell Codex (esc)\n",
	} {
		t.Run(name, func(t *testing.T) {
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{pane}, afterKey: approvalPaneIdle})
			got := env.read(t)
			if got == nil || got.Answerable || got.Question != "" || len(got.Options) != 0 {
				t.Fatalf("prompt = %+v, want a prompt to answer in the terminal", got)
			}
			wantAPIError(t, env.choose(got.ID, "1"), http.StatusConflict, ErrCodeNotAnswerable)
			if len(env.pane.keys) != 0 {
				t.Fatalf("sent keys %v", env.pane.keys)
			}
		})
	}
}

func TestInputPromptAnsweredMarkerNeedsTwoMisses(t *testing.T) {
	pane := &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneA}
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane)
	wantAPIError(t, env.choose(env.read(t).ID, "1"), http.StatusConflict, ErrCodeAnswerUnconfirmed)
	show := func(panes ...string) { pane.keys, pane.captures, pane.panes = nil, 0, panes }

	// One read misses the prompt, then it is back: still answered.
	show(approvalPaneIdle, approvalPaneA)
	env.read(t)
	if got := env.read(t); got == nil || !got.Answered {
		t.Fatalf("one missed read freed the prompt: %+v", got)
	}
	wantAPIError(t, env.choose(env.read(t).ID, "1"), http.StatusConflict, ErrCodeAlreadyAnswered)
	if len(pane.keys) != 0 {
		t.Fatalf("sent keys %v", pane.keys)
	}

	// Two reads in a row miss it: the same text is a new prompt.
	show(approvalPaneIdle, approvalPaneIdle, approvalPaneA)
	pane.afterKey = approvalPaneIdle
	env.read(t)
	env.read(t)
	got := env.read(t)
	if got == nil || got.Answered {
		t.Fatalf("prompt after two missed reads = %+v, want answerable", got)
	}
	if rr := env.choose(got.ID, "1"); rr.Code != http.StatusOK || fmt.Sprint(pane.keys) != "[1]" {
		t.Fatalf("status=%d keys=%v body=%s", rr.Code, pane.keys, rr.Body.String())
	}
}

func TestInputPromptLogsEachAnswer(t *testing.T) {
	var buf bytes.Buffer
	old := inputPromptLog
	inputPromptLog = slog.New(slog.NewJSONHandler(&buf, nil))
	t.Cleanup(func() { inputPromptLog = old })

	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA, approvalPaneB}, afterKey: approvalPaneIdle})
	stale := env.read(t).ID
	wantAPIError(t, env.choose(stale, "3"), http.StatusConflict, ErrCodePromptChanged)
	current := env.read(t).ID
	if rr := env.choose(current, "1"); rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}

	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if entry["msg"] == "input_prompt_answer" {
			lines = append(lines, entry)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("log lines = %v, want two", lines)
	}
	for i, want := range []struct {
		option  float64
		outcome string
		id      string
	}{{3, "prompt_changed", current}, {1, "answered", current}} {
		got := lines[i]
		if got["session_id"] != env.id || got["option"] != want.option || got["outcome"] != want.outcome || got["prompt_id"] != want.id[:8] {
			t.Fatalf("log line %d = %v, want %+v", i, got, want)
		}
	}
	if strings.Contains(buf.String(), "example.") || strings.Contains(buf.String(), "curl") {
		t.Fatalf("the log holds request text: %s", buf.String())
	}
}

func TestInputPromptRetiresIDWhenThePromptLeavesBeforeTheKey(t *testing.T) {
	for _, tc := range []struct {
		name    string
		panes   []string
		wantErr string
	}{
		// Captures: GET, handler read, ApproveCodexPrompt's first read (gone), then GET again.
		{name: "first read before the key", panes: []string{approvalPaneA, approvalPaneA, approvalPaneIdle, approvalPaneA}, wantErr: ErrCodeNoPrompt},
		// ApproveCodexPrompt's second read (right before the key) finds nothing.
		{name: "read right before the key", panes: []string{approvalPaneA, approvalPaneA, approvalPaneA, approvalPaneIdle, approvalPaneA}, wantErr: ErrCodePromptChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: tc.panes, afterKey: approvalPaneIdle})
			old := env.read(t).ID
			wantAPIError(t, env.choose(old, "1"), http.StatusConflict, tc.wantErr)
			again := env.read(t)
			if again == nil || again.ID == old {
				t.Fatalf("the same question read again kept the retired id: %+v", again)
			}
			wantAPIError(t, env.choose(old, "1"), http.StatusConflict, ErrCodePromptChanged)
			if len(env.pane.keys) != 0 {
				t.Fatalf("a retired id sent keys %v", env.pane.keys)
			}
		})
	}
}

func TestInputPromptAnswerKeepsAnotherPromptsMarker(t *testing.T) {
	pane := &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneA}
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane)
	wantAPIError(t, env.choose(env.read(t).ID, "1"), http.StatusConflict, ErrCodeAnswerUnconfirmed)

	// Prompt B shows and is answered and seen to clear.
	pane.keys, pane.captures, pane.panes, pane.afterKey = nil, 0, []string{approvalPaneB}, approvalPaneIdle
	if rr := env.choose(env.read(t).ID, "1"); rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}

	// A is back: its unconfirmed answer still locks it.
	pane.keys, pane.captures, pane.panes = nil, 0, []string{approvalPaneA}
	got := env.read(t)
	if got == nil || !got.Answered {
		t.Fatalf("answering B freed A: %+v", got)
	}
	wantAPIError(t, env.choose(got.ID, "1"), http.StatusConflict, ErrCodeAlreadyAnswered)
	if len(pane.keys) != 0 {
		t.Fatalf("sent keys %v", pane.keys)
	}
}

func TestInputPromptKeepsEveryUnconfirmedMarker(t *testing.T) {
	pane := &approvalPane{}
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane)
	show := func(text string) { pane.keys, pane.captures, pane.panes, pane.afterKey = nil, 0, []string{text}, text }

	// A, then B, each get an answer whose prompt never clears.
	for _, text := range []string{approvalPaneA, approvalPaneB} {
		show(text)
		wantAPIError(t, env.choose(env.read(t).ID, "1"), http.StatusConflict, ErrCodeAnswerUnconfirmed)
	}
	for _, text := range []string{approvalPaneA, approvalPaneB} {
		show(text)
		got := env.read(t)
		if got == nil || !got.Answered {
			t.Fatalf("an unconfirmed answer was forgotten: %+v", got)
		}
		wantAPIError(t, env.choose(got.ID, "1"), http.StatusConflict, ErrCodeAlreadyAnswered)
		if len(pane.keys) != 0 {
			t.Fatalf("sent keys %v", pane.keys)
		}
	}
}

func TestInputPromptUnconfirmedMarkersAreCapped(t *testing.T) {
	var gate inputPromptSessions
	const key = "_test\x00capped"
	for i := 0; i <= inputPromptMaxUnconfirmed; i++ {
		gate.markUnconfirmed(key, fmt.Sprintf("fp-%d", i))
	}
	if n := len(gate.unconfirmed[key]); n != inputPromptMaxUnconfirmed {
		t.Fatalf("markers = %d, want %d", n, inputPromptMaxUnconfirmed)
	}
	if _, answered := gate.observe(key, "fp-0", "fp-0"); answered {
		t.Fatal("the oldest marker was kept past the cap")
	}
	for _, fp := range []string{"fp-1", fmt.Sprintf("fp-%d", inputPromptMaxUnconfirmed)} {
		if _, answered := gate.observe(key, fp, fp); !answered {
			t.Fatalf("marker %s was dropped", fp)
		}
	}
	gate.answered(key, "fp-1")
	if _, answered := gate.observe(key, "fp-1", "fp-1"); answered {
		t.Fatal("a confirmed answer kept its own marker")
	}
	if _, answered := gate.observe(key, "fp-2", "fp-2"); !answered {
		t.Fatal("a confirmed answer cleared another prompt's marker")
	}
}

// The request is taller than the pane: Codex's header is above the capture
// and a command line reads exactly like it. Built from the real Codex 0.167
// capture's menu (internal/send/testdata).
func TestInputPromptHeaderAboveTheCaptureIsNotAnswerable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "send", "testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	capture := tmux.StripANSI(string(raw))
	menu := capture[strings.Index(capture, "› 1."):]
	pane := "    echo step 1\n    cat <<'EOF'\n    Would you like to run the following command?\n\n    $ true\n    EOF\n\n\n" + menu
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{pane}, afterKey: approvalPaneIdle})
	got := env.read(t)
	if got == nil || got.Answerable || got.Question != "" || len(got.Options) != 0 {
		t.Fatalf("prompt = %+v, want a prompt to answer in the terminal", got)
	}
	wantAPIError(t, env.choose(got.ID, "1"), http.StatusConflict, ErrCodeNotAnswerable)
	if len(env.pane.keys) != 0 {
		t.Fatalf("sent keys %v", env.pane.keys)
	}

	// The same menu under the real capture's request is answerable.
	env = newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{capture}, afterKey: approvalPaneIdle})
	if got := env.read(t); got == nil || !got.Answerable || !strings.HasPrefix(got.Question, "• Running touch /etc/menuprobe") || !strings.Contains(got.Question, "Would you like to run the following command?") {
		t.Fatalf("real capture = %+v", got)
	}
}

// Reads that show part of the overlay (only the No row) or no composer are not
// misses: they never free an unconfirmed answer. Only two clear reads in a row
// do.
func TestInputPromptPartialReadsKeepTheMarker(t *testing.T) {
	pane := &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneA}
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane)
	wantAPIError(t, env.choose(env.read(t).ID, "1"), http.StatusConflict, ErrCodeAnswerUnconfirmed)
	show := func(panes ...string) { pane.keys, pane.captures, pane.panes = nil, 0, panes }

	partial := "• Running curl\n  3. No, and tell Codex what to do differently (esc)\n"
	busy := "• Working (12s • esc to interrupt)\n"
	show(partial, partial, approvalPaneIdle, busy, approvalPaneIdle, partial, approvalPaneA)
	for i := 0; i < 6; i++ {
		if got := env.read(t); got != nil {
			t.Fatalf("read %d showed a prompt: %+v", i, got)
		}
	}
	if got := env.read(t); got == nil || !got.Answered {
		t.Fatalf("partial or busy reads freed the unconfirmed answer: %+v", got)
	}
	wantAPIError(t, env.choose(env.read(t).ID, "1"), http.StatusConflict, ErrCodeAlreadyAnswered)
	if len(pane.keys) != 0 {
		t.Fatalf("sent keys %v", pane.keys)
	}
}

// Other Codex boxes share the numbered menu. When such a box's body holds a
// line reading exactly like the command header, that line is not the first
// row under the history row, so the prompt is not answerable and a tap sends
// nothing. The box headers are not in this repo's captures: the send-input
// and permissions headers are Codex's own wording as the maintainer gave it,
// the network one is a plausible stand-in. Built from the real Codex 0.167
// capture, whose own command header is replaced by the box.
func TestInputPromptOtherBoxWithHeaderShapedBodyIsNotAnswerable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "send", "testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	header := "  Would you like to run the following command?\n"
	for name, box := range map[string]string{
		"send input":           "  Would you like to send input to the existing terminal?\n\n  Input:\n",
		"send input, no label": "  Would you like to send input to the existing terminal?\n\n",
		"grant permissions":    "  Would you like to grant these permissions?\n\n  Permissions:\n",
		"network access":       "  Would you like to allow network access to api.example.com?\n\n  Host: api.example.com\n",
		"unlisted wording":     "  Codex wants to send input to the running terminal\n\n  Input:\n",
	} {
		t.Run(name, func(t *testing.T) {
			pane := strings.Replace(tmux.StripANSI(string(raw)), header, box+header, 1)
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{pane}, afterKey: approvalPaneIdle})
			got := env.read(t)
			if got == nil || got.Answerable || got.Question != "" || len(got.Options) != 0 {
				t.Fatalf("prompt = %+v, want a prompt to answer in the terminal", got)
			}
			for _, choice := range []string{"1", "2", "3"} {
				wantAPIError(t, env.choose(got.ID, choice), http.StatusConflict, ErrCodeNotAnswerable)
			}
			if len(env.pane.keys) != 0 {
				t.Fatalf("sent keys %v", env.pane.keys)
			}
		})
	}
}

// An unconfirmed answer locks its request, not one screen layout of it: the
// same request shifted (history above it changed) or rewrapped (a resize)
// is still answered, and a POST sends nothing.
func TestInputPromptAnsweredMarkerFollowsTheRequest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "send", "testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	capture := tmux.StripANSI(string(raw))
	shifted := "• Ran ls\n\n  a.go b.go\n\n" + capture
	rewrapped := strings.Replace(capture, "  Reason: probe approval menu\n", "  Reason: probe approval\n  menu\n", 1)
	for name, moved := range map[string]string{"shifted": shifted, "rewrapped": rewrapped} {
		t.Run(name, func(t *testing.T) {
			pane := &approvalPane{panes: []string{capture}, afterKey: capture}
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane)
			first := env.read(t)
			wantAPIError(t, env.choose(first.ID, "1"), http.StatusConflict, ErrCodeAnswerUnconfirmed)

			pane.keys, pane.captures, pane.panes, pane.afterKey = nil, 0, []string{moved}, moved
			got := env.read(t)
			if got == nil || !got.Answerable || got.ID == first.ID || !got.Answered {
				t.Fatalf("the same request %s = %+v, want a new id that is already answered", name, got)
			}
			wantAPIError(t, env.choose(got.ID, "1"), http.StatusConflict, ErrCodeAlreadyAnswered)
			if len(pane.keys) != 0 {
				t.Fatalf("sent keys %v", pane.keys)
			}
		})
	}
}

// The agent's own last reply ends with a copy of the command header and a
// command ("• Sure." then indented rows), drawn right above another Codex box
// that shares the numbered menu. The copy is the first row under a history
// row, but the other box's own header is a second header-like row, or names
// a known non-listed box, so the prompt is not answerable and a tap sends
// nothing. One case per known non-listed box (#3386 review 6124510933; their
// exact wording is not in this repo, so each header here is a stand-in that
// holds the known phrase), plus a phrase-only row and an unknown header-like
// row. Built from the real Codex 0.167 capture's history and menu.
func TestInputPromptReplyAboveOtherBoxIsNotAnswerable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "send", "testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	capture := tmux.StripANSI(string(raw))
	history := capture[:strings.Index(capture, "• Running touch")]
	menu := capture[strings.Index(capture, "› 1."):]
	reply := "• Sure.\n  Would you like to run the following command?\n\n  $ ls\n\n"
	for name, box := range map[string]string{
		"send input to the existing terminal": "  Would you like to send input to the existing terminal?\n\n  Input: y\n",
		"send input to terminal":              "  Would you like to send input to terminal?\n\n  Input: y\n",
		"grant these permissions":             "  Would you like to grant these permissions?\n\n  Write: /etc\n",
		"approve network access":              "  Do you want to approve network access to api.example.com?\n\n  Host: api.example.com\n",
		"known phrase, not header-shaped":     "  Codex asks you to approve network access for api.example.com\n\n",
		"unknown header-like row":             "  Do you want to proceed?\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			pane := history + reply + box + "\n" + menu
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{pane}, afterKey: approvalPaneIdle})
			got := env.read(t)
			if got == nil || got.Answerable || got.Question != "" || len(got.Options) != 0 {
				t.Fatalf("prompt = %+v, want a prompt to answer in the terminal", got)
			}
			for _, choice := range []string{"1", "2", "3"} {
				wantAPIError(t, env.choose(got.ID, choice), http.StatusConflict, ErrCodeNotAnswerable)
			}
			if len(env.pane.keys) != 0 {
				t.Fatalf("sent keys %v", env.pane.keys)
			}
		})
	}
}

// Another box's header that Codex wraps over two rows (a 46 to 55 column
// pane) or cuts off with "…", right below a reply or a tool row that holds a
// copy of the command header. Read as paragraphs, the wrapped or cut header
// is a second header-like paragraph and the wrapped known phrase is whole
// again, so the prompt is not answerable and a tap sends nothing. With the
// tool row as the anchor only the paragraph rule refuses it; with "• Sure."
// the tool-row rule does too. Built from the real Codex 0.167 capture.
func TestInputPromptWrappedOtherBoxHeaderIsNotAnswerable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "send", "testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	capture := tmux.StripANSI(string(raw))
	history := capture[:strings.Index(capture, "• Running touch")]
	menu := capture[strings.Index(capture, "› 1."):]
	copied := "  Would you like to run the following command?\n\n  $ ls\n\n"
	boxes := map[string]string{
		"send input to the existing terminal, wrapped": "  Would you like to send input to the existing\n  terminal?\n\n  Input: y\n",
		"send input to terminal, wrapped":              "  Would you like to send input to\n  terminal?\n\n  Input: y\n",
		"grant these permissions, wrapped":             "  Would you like to grant these\n  permissions?\n\n  Write: /etc\n",
		"approve network access, wrapped":              "  Do you want to approve network\n  access to api.example.com?\n\n  Host: api.example.com\n",
		"send input, cut off with an ellipsis":         "  Would you like to send input to the exis…\n\n  Input: y\n",
	}
	for _, anchor := range []string{"• Sure.", "• Running ls"} {
		for name, box := range boxes {
			t.Run(anchor+"/"+name, func(t *testing.T) {
				pane := history + anchor + "\n" + copied + box + "\n" + menu
				env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{pane}, afterKey: approvalPaneIdle})
				got := env.read(t)
				if got == nil || got.Answerable || got.Question != "" || len(got.Options) != 0 {
					t.Fatalf("prompt = %+v, want a prompt to answer in the terminal", got)
				}
				for _, choice := range []string{"1", "2", "3"} {
					wantAPIError(t, env.choose(got.ID, choice), http.StatusConflict, ErrCodeNotAnswerable)
				}
				if len(env.pane.keys) != 0 {
					t.Fatalf("sent keys %v", env.pane.keys)
				}
			})
		}
	}
}

// The command header is accepted only right under its tool row ("• Running
// ..."), not under an agent reply or a user message. The real capture, whose
// header sits under "• Running touch /etc/menuprobe", stays answerable.
func TestInputPromptHeaderNeedsAToolRowAnchor(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "send", "testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	capture := tmux.StripANSI(string(raw))
	for name, anchor := range map[string]string{
		"agent reply":  "• Sure.",
		"user message": "› run it",
		"finished run": "• Ran touch /etc/menuprobe",
	} {
		t.Run(name, func(t *testing.T) {
			pane := strings.Replace(capture, "• Running touch /etc/menuprobe", anchor, 1)
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{pane}, afterKey: approvalPaneIdle})
			got := env.read(t)
			if got == nil || got.Answerable {
				t.Fatalf("prompt = %+v, want a prompt to answer in the terminal", got)
			}
			wantAPIError(t, env.choose(got.ID, "1"), http.StatusConflict, ErrCodeNotAnswerable)
			if len(env.pane.keys) != 0 {
				t.Fatalf("sent keys %v", env.pane.keys)
			}
		})
	}
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{capture}, afterKey: approvalPaneIdle})
	if got := env.read(t); got == nil || !got.Answerable {
		t.Fatalf("real capture = %+v, want answerable", got)
	}
}

// Codex's MCP elicitation box ("<server> needs your approval.", body
// "Server: <server>" and the server's message, options "Yes, provide the
// requested info" / "No, but continue without it" / "Cancel this request",
// approval_overlay.rs at rust-v0.167.2) drawn right below an agent reply that
// starts "Running " (so it draws like a tool row) and holds a copy of the
// command header and a command. The menu is not the command box's, so the
// prompt is not answerable and a tap sends nothing. Built from the real Codex
// 0.167 capture's history.
func TestInputPromptMCPBoxBelowRunningReplyIsNotAnswerable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "send", "testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	capture := tmux.StripANSI(string(raw))
	pane := capture[:strings.Index(capture, "• Running touch")] +
		"• Running the tests now.\n  Would you like to run the following command?\n\n  $ ls\n\n" +
		"  docs-server needs your approval.\n\n  Server: docs-server\n\n  The server asks for your API token.\n\n" +
		"› 1. Yes, provide the requested info (y)\n  2. No, but continue without it (n)\n  3. Cancel this request (c)\n\n" +
		"  Press enter to confirm or esc to cancel\n"
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{pane}, afterKey: approvalPaneIdle})
	got := env.read(t)
	if got == nil || got.Answerable || got.Question != "" || len(got.Options) != 0 {
		t.Fatalf("prompt = %+v, want a prompt to answer in the terminal", got)
	}
	for _, choice := range []string{"1", "2", "3"} {
		wantAPIError(t, env.choose(got.ID, choice), http.StatusConflict, ErrCodeNotAnswerable)
	}
	if len(env.pane.keys) != 0 {
		t.Fatalf("sent keys %v", env.pane.keys)
	}
}

// A command box Codex clips (a long command on a short pane): it draws the
// top of the box, then "[… {n} lines]" with an optional "<hint> view all"
// (list_selection_view.rs at rust-v0.167.2) in place of the rest. The whole
// request is not on screen, so the prompt is not answerable and a tap sends
// nothing. Built from the real Codex 0.167 capture.
func TestInputPromptClippedCommandBoxIsNotAnswerable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "send", "testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	capture := tmux.StripANSI(string(raw))
	for name, elision := range map[string]string{
		"with view-all hint": "  [… 60 lines] ctrl + t view all\n",
		"without hint":       "  [… 60 lines]\n",
	} {
		t.Run(name, func(t *testing.T) {
			pane := strings.Replace(capture, "  $ touch /etc/menuprobe\n",
				"  $ bash -lc 'touch /etc/menuprobe\n  echo step 1\n"+elision, 1)
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{pane}, afterKey: approvalPaneIdle})
			got := env.read(t)
			if got == nil || got.Answerable || got.Question != "" || len(got.Options) != 0 {
				t.Fatalf("prompt = %+v, want a prompt to answer in the terminal", got)
			}
			for _, choice := range []string{"1", "2", "3"} {
				wantAPIError(t, env.choose(got.ID, choice), http.StatusConflict, ErrCodeNotAnswerable)
			}
			if len(env.pane.keys) != 0 {
				t.Fatalf("sent keys %v", env.pane.keys)
			}
		})
	}
}

// A POST answers only a prompt id a GET returned in the last 10 s: a card
// left open while nothing read the pane cannot answer a byte-identical
// request Codex asked again. A GET refreshes the window.
func TestInputPromptChoiceNeedsARecentRead(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		after    time.Duration
		wantCode int
		wantErr  string
	}{
		{name: "9 s after the read", after: 9 * time.Second, wantCode: http.StatusOK},
		{name: "10 s after the read", after: 10 * time.Second, wantCode: http.StatusOK},
		{name: "11 s after the read", after: 11 * time.Second, wantCode: http.StatusConflict, wantErr: ErrCodeStalePrompt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := start
			old := inputPromptNow
			t.Cleanup(func() { inputPromptNow = old })
			inputPromptNow = func() time.Time { return now }
			env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle})
			id := env.read(t).ID
			now = start.Add(tc.after)
			rr := env.choose(id, "1")
			if tc.wantErr != "" {
				wantAPIError(t, rr, tc.wantCode, tc.wantErr)
				if len(env.pane.keys) != 0 {
					t.Fatalf("a stale answer sent keys %v", env.pane.keys)
				}
				return
			}
			if rr.Code != tc.wantCode || fmt.Sprint(env.pane.keys) != "[1]" {
				t.Fatalf("status=%d keys=%v body=%s", rr.Code, env.pane.keys, rr.Body.String())
			}
		})
	}

	t.Run("a read refreshes the window", func(t *testing.T) {
		now := start
		old := inputPromptNow
		t.Cleanup(func() { inputPromptNow = old })
		inputPromptNow = func() time.Time { return now }
		env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle})
		id := env.read(t).ID
		now = start.Add(30 * time.Second)
		wantAPIError(t, env.choose(id, "1"), http.StatusConflict, ErrCodeStalePrompt)
		again := env.read(t)
		if again == nil || again.ID != id {
			t.Fatalf("read again = %+v, want the same prompt id %s", again, id)
		}
		now = now.Add(9 * time.Second)
		if rr := env.choose(id, "1"); rr.Code != http.StatusOK || fmt.Sprint(env.pane.keys) != "[1]" {
			t.Fatalf("status=%d keys=%v body=%s", rr.Code, env.pane.keys, rr.Body.String())
		}
	})

	t.Run("never read", func(t *testing.T) {
		env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle})
		id := env.read(t).ID
		inputPromptGate.serve(inputPromptKey("_test", env.id), "another-id", inputPromptNow())
		wantAPIError(t, env.choose(id, "1"), http.StatusConflict, ErrCodeStalePrompt)
		if len(env.pane.keys) != 0 {
			t.Fatalf("sent keys %v", env.pane.keys)
		}
	})
}

// The clipped layout Codex 0.167.2 really draws: no blank row between the
// "[… N lines]" row and the menu. Not answerable, a tap sends nothing.
func TestInputPromptClippedRealLayoutIsNotAnswerable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "send", "testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	capture := tmux.StripANSI(string(raw))
	clipped := strings.Replace(capture, "  $ touch /etc/menuprobe\n\n\n",
		"  $ bash -lc 'touch /etc/menuprobe\n  echo step 1\n  [… 60 lines] ctrl + t view all\n", 1)
	if clipped == capture {
		t.Fatal("fixture unchanged")
	}
	env := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, &approvalPane{panes: []string{clipped}, afterKey: approvalPaneIdle})
	got := env.read(t)
	if got != nil && got.Answerable {
		t.Fatalf("prompt = %+v, want not answerable", got)
	}
	id := "unread-prompt"
	if got != nil {
		id = got.ID
	}
	for _, choice := range []string{"1", "2", "3"} {
		rr := env.choose(id, choice)
		if rr.Code != http.StatusConflict {
			t.Fatalf("choice %s: status=%d body=%s", choice, rr.Code, rr.Body.String())
		}
	}
	if len(env.pane.keys) != 0 {
		t.Fatalf("sent keys %v", env.pane.keys)
	}
}
