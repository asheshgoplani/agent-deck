package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"golang.org/x/time/rate"
)

var sendTestSeq atomic.Int64

type sendTestEnv struct {
	srv     *Server
	id      string
	workers []string
}

// newSendTestServer serves one stopped-or-running fake session under a
// session id no other test uses, so the shared test profile's send queue
// never mixes two tests' records.
func newSendTestServer(t *testing.T, cfg Config, running bool) *sendTestEnv {
	t.Helper()
	env := &sendTestEnv{id: fmt.Sprintf("send-test-%d", sendTestSeq.Add(1))}
	inst := session.NewInstanceWithTool("chat", t.TempDir(), "claude")
	inst.ID = env.id
	inst.ClaudeSessionID = "conversation-1"
	cfg.ListenAddr = "127.0.0.1:0"
	env.srv = NewServer(cfg)
	service := NewSessionDataService("")
	service.openStorage = func(string) (storageLoader, error) {
		return &fakeStorage{instances: []*session.Instance{inst}, profile: "_test"}, nil
	}
	env.srv.menuData = service

	oldWorker, oldRunning, oldNow, oldDelivery, oldList, oldBudget := chatSendWorker, chatSessionRunning, chatStatusNow, chatPromptDeliveryError, chatListSends, chatSendBudget
	t.Cleanup(func() {
		chatSendWorker, chatSessionRunning, chatStatusNow, chatPromptDeliveryError, chatListSends, chatSendBudget = oldWorker, oldRunning, oldNow, oldDelivery, oldList, oldBudget
	})
	chatSendBudget = func(string, *session.Instance, []*session.Instance) costs.BudgetResult {
		return costs.BudgetResult{Action: costs.BudgetActionNone}
	}
	chatSendWorker = func(profile, id string) error {
		env.workers = append(env.workers, profile+"/"+id)
		return nil
	}
	chatSessionRunning = func(*session.Instance) bool { return running }
	return env
}

func sendQueueTestDir(t *testing.T) string {
	t.Helper()
	dir, err := session.GetProfileDir("_test")
	if err != nil {
		t.Fatal(err)
	}
	return sendqueue.Dir(dir)
}

func (e *sendTestEnv) records(t *testing.T) []*sendqueue.Record {
	t.Helper()
	records, err := sendqueue.List(sendQueueTestDir(t), e.id)
	if err != nil {
		t.Fatal(err)
	}
	return records
}

type sendTestRequest struct {
	method, path, body string
	origin             string
	bearer             string
}

func (e *sendTestEnv) do(req sendTestRequest) *httptest.ResponseRecorder {
	if req.method == "" {
		req.method = http.MethodPost
	}
	if req.path == "" {
		req.path = "/api/sessions/" + e.id + "/send"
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

func sendBody(text, clientID string) string {
	b, _ := json.Marshal(map[string]string{"text": text, "client_id": clientID})
	return string(b)
}

type sendResponse struct {
	SendID   string `json:"send_id"`
	ClientID string `json:"client_id"`
	State    string `json:"state"`
	Final    bool   `json:"final"`
	Created  bool   `json:"created"`
}

func decodeSendResponse(t *testing.T, rr *httptest.ResponseRecorder) sendResponse {
	t.Helper()
	var resp sendResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %s: %v", rr.Body.String(), err)
	}
	return resp
}

func TestSessionSendQueuesOneRecordPerClientID(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	message := "你好\nrun `echo $HOME`; then stop"
	before := time.Now()

	first := env.do(sendTestRequest{body: sendBody(message, "client-0001"), origin: "http://localhost"})
	if first.Code != http.StatusAccepted {
		t.Fatalf("first send: status=%d body=%s", first.Code, first.Body.String())
	}
	got := decodeSendResponse(t, first)
	if got.SendID == "" || got.State != sendqueue.StateQueued || got.Final || !got.Created || got.ClientID != "client-0001" {
		t.Fatalf("first send response: %+v", got)
	}

	retry := env.do(sendTestRequest{body: sendBody(message, "client-0001"), origin: "http://localhost"})
	if retry.Code != http.StatusAccepted {
		t.Fatalf("retry: status=%d body=%s", retry.Code, retry.Body.String())
	}
	again := decodeSendResponse(t, retry)
	if again.SendID != got.SendID || again.Created {
		t.Fatalf("retry queued again: first %+v retry %+v", got, again)
	}

	records := env.records(t)
	if len(records) != 1 {
		t.Fatalf("records=%d want 1: %+v", len(records), records)
	}
	rec := records[0]
	deadline, err := time.Parse(time.RFC3339Nano, rec.Deadline)
	if err != nil || deadline.Before(before.Add(sendqueue.DefaultRetryBudget-time.Minute)) {
		t.Fatalf("deadline=%q err=%v", rec.Deadline, err)
	}
	if rec.SendID != got.SendID || rec.Message != message || rec.Sender != "web" ||
		rec.Key != "web-send:"+env.id+":client-0001" || !rec.RequireInputPrompt || rec.IgnoreBudget ||
		rec.State != sendqueue.StateQueued || rec.ClaudeSessionID != "conversation-1" || rec.Tool != "claude" {
		t.Fatalf("unexpected record: %+v", rec)
	}
	want := "_test/" + env.id
	if len(env.workers) != 2 || env.workers[0] != want || env.workers[1] != want {
		t.Fatalf("workers=%v want two starts of %s", env.workers, want)
	}

	other := env.do(sendTestRequest{body: sendBody(message, "client-0002"), origin: "http://localhost"})
	if other.Code != http.StatusAccepted || decodeSendResponse(t, other).SendID == got.SendID {
		t.Fatalf("a new client_id must queue a new send: status=%d body=%s", other.Code, other.Body.String())
	}
	if n := len(env.records(t)); n != 2 {
		t.Fatalf("records=%d want 2", n)
	}
}

func TestSessionSendWorkerStartFailureStillQueues(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	chatSendWorker = func(string, string) error { return fmt.Errorf("no binary") }
	rr := env.do(sendTestRequest{body: sendBody("hello", "client-0001"), origin: "http://localhost"})
	if rr.Code != http.StatusAccepted || !strings.Contains(rr.Body.String(), `"warning"`) {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if n := len(env.records(t)); n != 1 {
		t.Fatalf("records=%d want 1", n)
	}
}

func TestSessionSendRefusals(t *testing.T) {
	const local = "http://localhost"
	ok := sendBody("hello", "client-0001")
	for _, tc := range []struct {
		name    string
		cfg     Config
		stopped bool
		limited bool
		// undeliverable: the session has a PromptDeliveryError.
		undeliverable bool
		overBudget    bool
		req           sendTestRequest
		wantCode      int
		wantErr       string
		wantMessage   string
	}{
		{name: "chat send off", cfg: Config{WebMutations: true}, req: sendTestRequest{body: ok, origin: local}, wantCode: 403, wantErr: ErrCodeForbidden, wantMessage: "[web] chat_send = true"},
		{name: "read-only", cfg: Config{ReadOnly: true, WebMutations: true, ChatSend: true}, req: sendTestRequest{body: ok, origin: local}, wantCode: 403, wantErr: ErrCodeReadOnly},
		{name: "mutations off", cfg: Config{}, req: sendTestRequest{body: ok, origin: local}, wantCode: 403, wantErr: ErrCodeForbidden},
		{name: "missing token", cfg: Config{WebMutations: true, ChatSend: true, Token: "secret"}, req: sendTestRequest{body: ok, origin: local}, wantCode: 401, wantErr: ErrCodeUnauthorized},
		{name: "wrong token", cfg: Config{WebMutations: true, ChatSend: true, Token: "secret"}, req: sendTestRequest{body: ok, origin: local, bearer: "nope"}, wantCode: 401, wantErr: ErrCodeUnauthorized},
		{name: "missing csrf origin with token", cfg: Config{WebMutations: true, ChatSend: true, Token: "secret"}, req: sendTestRequest{body: ok, bearer: "secret"}, wantCode: 403, wantErr: ErrCodeCSRF},
		{name: "cross origin", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{body: ok, origin: "https://evil.example"}, wantCode: 403, wantErr: ErrCodeCSRF},
		{name: "unknown session", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{path: "/api/sessions/missing/send", body: ok, origin: local}, wantCode: 404, wantErr: ErrCodeNotFound},
		{name: "bad json", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{body: `{"text":`, origin: local}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "empty text", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{body: sendBody(" \n\t", "client-0001"), origin: local}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "only control characters", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{body: sendBody("\x01\x1b \u200b\n", "client-0001"), origin: local}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "only escape sequences", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{body: sendBody("\x1b[201~", "client-0001"), origin: local}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "colours around spaces", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{body: sendBody("\x1b[1;32m \x1b[0m\r\n", "client-0001"), origin: local}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "oversized text", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{body: sendBody(strings.Repeat("x", maxChatSendBytes+1), "client-0001"), origin: local}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "missing client_id", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{body: `{"text":"hello"}`, origin: local}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "bad client_id", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{body: sendBody("hello", "../../etc"), origin: local}, wantCode: 400, wantErr: ErrCodeBadRequest},
		{name: "not running", cfg: Config{WebMutations: true, ChatSend: true}, stopped: true, req: sendTestRequest{body: ok, origin: local}, wantCode: 409, wantErr: ErrCodeSessionNotRunning},
		{name: "prompt cannot be delivered", cfg: Config{WebMutations: true, ChatSend: true}, undeliverable: true, req: sendTestRequest{body: ok, origin: local}, wantCode: 409, wantErr: ErrCodePromptUndeliverable},
		{name: "over budget", cfg: Config{WebMutations: true, ChatSend: true}, overBudget: true, req: sendTestRequest{body: ok, origin: local}, wantCode: 409, wantErr: ErrCodeBudgetExceeded,
			wantMessage: "budget exceeded: daily budget exceeded ($5.10 used of $5.00); nothing was sent to 'chat'. Raise or remove the limit under [costs.budgets] in config.toml\""},
		{name: "rate limited", cfg: Config{WebMutations: true, ChatSend: true}, limited: true, req: sendTestRequest{body: ok, origin: local}, wantCode: 429, wantErr: ErrCodeRateLimited},
		{name: "wrong method", cfg: Config{WebMutations: true, ChatSend: true}, req: sendTestRequest{method: http.MethodGet}, wantCode: 405, wantErr: ErrCodeMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSendTestServer(t, tc.cfg, !tc.stopped)
			if tc.limited {
				env.srv.mutationLimiter = rate.NewLimiter(0, 0)
			}
			if tc.undeliverable {
				chatPromptDeliveryError = func(*session.Instance) error { return errors.New("no terminal prompt") }
			}
			if tc.overBudget {
				chatSendBudget = func(string, *session.Instance, []*session.Instance) costs.BudgetResult {
					return costs.BudgetResult{Action: costs.BudgetActionStop, Reason: "daily budget exceeded", UsedMicro: 5_100_000, LimitMicro: 5_000_000}
				}
			}
			rr := env.do(tc.req)
			if rr.Code != tc.wantCode || !strings.Contains(rr.Body.String(), `"`+tc.wantErr+`"`) {
				t.Fatalf("status=%d want %d %s, body=%s", rr.Code, tc.wantCode, tc.wantErr, rr.Body.String())
			}
			if tc.wantMessage != "" && !strings.Contains(rr.Body.String(), tc.wantMessage) {
				t.Fatalf("body=%s want message %q", rr.Body.String(), tc.wantMessage)
			}
			if n := len(env.records(t)); n != 0 {
				t.Fatalf("a refused send queued %d records", n)
			}
			if len(env.workers) != 0 {
				t.Fatalf("a refused send started workers: %v", env.workers)
			}
		})
	}
}

func TestSessionSendAcceptsTokenWithSameOrigin(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true, Token: "secret"}, true)
	rr := env.do(sendTestRequest{body: sendBody("hello", "client-0001"), origin: "http://localhost", bearer: "secret"})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestSessionSendStatusListsOnlyThisSession(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true, Token: "secret"}, true)
	dir := sendQueueTestDir(t)
	now := time.Now()
	queue := func(sessionID, message, key string) *sendqueue.Record {
		t.Helper()
		s := sendqueue.Send{SessionID: sessionID, Running: true, Message: message, Sender: "web", Key: key}
		var rec *sendqueue.Record
		var err error
		if key == "" {
			rec, err = sendqueue.Enqueue("_test", dir, s, now)
		} else {
			rec, _, err = sendqueue.EnqueueOnce("_test", dir, s, now)
		}
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	// Older finished sends beyond the cap are left out; unfinished ones never are.
	pending := queue(env.id, "still queued", "web-send:"+env.id+":client-0000")
	var finished []*sendqueue.Record
	for i := 0; i < maxChatSendStatus+3; i++ {
		rec := queue(env.id, fmt.Sprintf("done %d", i), fmt.Sprintf("web-send:%s:client-%04d", env.id, i+1))
		if _, err := sendqueue.Update(dir, rec.SendID, now, func(r *sendqueue.Record) {
			r.State, r.Reason = sendqueue.StateFailed, "target busy"
		}); err != nil {
			t.Fatal(err)
		}
		finished = append(finished, rec)
	}
	queue("send-test-other", "not mine", "web-send:send-test-other:client-0000")
	// A CLI or conductor send to the same session is not the composer's.
	queue(env.id, "from the cli", "")
	queue(env.id, "from a conductor", "conductor:abc")

	if rr := env.do(sendTestRequest{method: http.MethodGet, path: "/api/sessions/" + env.id + "/send-status"}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status=%d", rr.Code)
	}
	rr := env.do(sendTestRequest{method: http.MethodGet, path: "/api/sessions/" + env.id + "/send-status", bearer: "secret"})
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var body struct {
		Sends []chatSendStatus `json:"sends"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sends) != maxChatSendStatus+1 {
		t.Fatalf("sends=%d want %d", len(body.Sends), maxChatSendStatus+1)
	}
	first := body.Sends[0]
	if first.SendID != pending.SendID || first.ClientID != "client-0000" || first.Final || first.State != sendqueue.StateQueued || first.Message != "still queued" {
		t.Fatalf("pending send: %+v", first)
	}
	if body.Sends[1].SendID != finished[3].SendID {
		t.Fatalf("oldest kept finished send=%s want %s", body.Sends[1].SendID, finished[3].SendID)
	}
	last := body.Sends[len(body.Sends)-1]
	if last.SendID != finished[len(finished)-1].SendID || !last.Final || last.State != sendqueue.StateFailed || last.Reason != "target busy" || last.ClientID != fmt.Sprintf("client-%04d", len(finished)) {
		t.Fatalf("newest send: %+v", last)
	}
	for _, s := range body.Sends {
		if s.Message == "not mine" || s.Message == "from the cli" || s.Message == "from a conductor" {
			t.Fatalf("a send that is not this session's web send leaked: %+v", s)
		}
	}

	if rr := env.do(sendTestRequest{method: http.MethodGet, path: "/api/sessions/missing/send-status", bearer: "secret"}); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown session: status=%d", rr.Code)
	}
	if rr := env.do(sendTestRequest{method: http.MethodPost, path: "/api/sessions/" + env.id + "/send-status", origin: "http://localhost", bearer: "secret"}); rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST send-status: status=%d", rr.Code)
	}
}

func TestSessionSendRetryAfterStopReturnsQueuedRecord(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	first := env.do(sendTestRequest{body: sendBody("hello", "client-0001"), origin: "http://localhost"})
	if first.Code != http.StatusAccepted {
		t.Fatalf("first send: status=%d body=%s", first.Code, first.Body.String())
	}
	queued := decodeSendResponse(t, first)

	chatSessionRunning = func(*session.Instance) bool { return false }
	retry := env.do(sendTestRequest{body: sendBody("hello", "client-0001"), origin: "http://localhost"})
	if retry.Code != http.StatusAccepted {
		t.Fatalf("retry after stop: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if got := decodeSendResponse(t, retry); got.SendID != queued.SendID || got.Created {
		t.Fatalf("retry after stop: got %+v, want send %s with created false", got, queued.SendID)
	}

	fresh := env.do(sendTestRequest{body: sendBody("hello", "client-0002"), origin: "http://localhost"})
	if fresh.Code != http.StatusConflict {
		t.Fatalf("new send to a stopped session: status=%d body=%s", fresh.Code, fresh.Body.String())
	}
	if n := len(env.records(t)); n != 1 {
		t.Fatalf("records=%d want 1", n)
	}
}

func TestSessionSendStatusStartsWorkerOnlyForUnfinishedSends(t *testing.T) {
	for _, tc := range []struct {
		name        string
		unfinished  int
		finished    int
		wantWorkers int
	}{
		{name: "unfinished sends", unfinished: 2, finished: 1, wantWorkers: 1},
		{name: "only final sends", finished: 2, wantWorkers: 0},
		{name: "no sends", wantWorkers: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
			dir := sendQueueTestDir(t)
			now := time.Now()
			for i := 0; i < tc.unfinished+tc.finished; i++ {
				rec, err := sendqueue.Enqueue("_test", dir, sendqueue.Send{SessionID: env.id, Running: true, Message: "m", Sender: "web"}, now)
				if err != nil {
					t.Fatal(err)
				}
				if i >= tc.unfinished {
					if _, err := sendqueue.Update(dir, rec.SendID, now, func(r *sendqueue.Record) { r.State = sendqueue.StateLanded }); err != nil {
						t.Fatal(err)
					}
				}
			}
			rr := env.do(sendTestRequest{method: http.MethodGet, path: "/api/sessions/" + env.id + "/send-status"})
			if rr.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			if len(env.workers) != tc.wantWorkers {
				t.Fatalf("workers=%v want %d", env.workers, tc.wantWorkers)
			}
			if tc.wantWorkers > 0 && env.workers[0] != "_test/"+env.id {
				t.Fatalf("worker=%s want _test/%s", env.workers[0], env.id)
			}
		})
	}
}

// queueUnfinishedSends writes n queued web sends for the env's session.
func (e *sendTestEnv) queueUnfinishedSends(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("%s%s:queued-%04d", chatSendKeyPrefix, e.id, i)
		if _, _, err := sendqueue.EnqueueOnce("_test", sendQueueTestDir(t), sendqueue.Send{SessionID: e.id, Running: true, Message: "m", Sender: "web", Key: key}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionSendStatusStartsNoWorkerWhenTheServerMayNotWrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{name: "read-only", cfg: Config{ReadOnly: true, WebMutations: true, ChatSend: true}},
		{name: "mutations off", cfg: Config{}},
		{name: "chat send off", cfg: Config{WebMutations: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSendTestServer(t, tc.cfg, true)
			env.queueUnfinishedSends(t, 1)
			rr := env.do(sendTestRequest{method: http.MethodGet, path: "/api/sessions/" + env.id + "/send-status"})
			if rr.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			var body struct {
				Sends []chatSendStatus `json:"sends"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if len(body.Sends) != 1 || body.Sends[0].Final {
				t.Fatalf("sends=%+v want the one unfinished send", body.Sends)
			}
			if len(env.workers) != 0 {
				t.Fatalf("a server that may not write started workers: %v", env.workers)
			}
		})
	}
}

func TestSessionSendStatusDebouncesWorkerStarts(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	env.queueUnfinishedSends(t, 1)
	now := time.Now()
	chatStatusNow = func() time.Time { return now }
	read := func() {
		t.Helper()
		if rr := env.do(sendTestRequest{method: http.MethodGet, path: "/api/sessions/" + env.id + "/send-status"}); rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
	}
	read()
	read()
	now = now.Add(statusWorkerInterval - time.Second)
	read()
	if len(env.workers) != 1 {
		t.Fatalf("workers=%v want one start within %s", env.workers, statusWorkerInterval)
	}
	now = now.Add(time.Second)
	read()
	if len(env.workers) != 2 {
		t.Fatalf("workers=%v want a second start after %s", env.workers, statusWorkerInterval)
	}
	if !env.srv.allowStatusWorkerStart("_test/another-session", now) {
		t.Fatal("another session must not share the debounce")
	}
}

func TestSessionSendSameClientIDOtherTextReturnsFirstRecord(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	first := env.do(sendTestRequest{body: sendBody("first text", "client-0001"), origin: "http://localhost"})
	if first.Code != http.StatusAccepted {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	second := env.do(sendTestRequest{body: sendBody("other text", "client-0001"), origin: "http://localhost"})
	if second.Code != http.StatusAccepted {
		t.Fatalf("second: status=%d body=%s", second.Code, second.Body.String())
	}
	a, b := decodeSendResponse(t, first), decodeSendResponse(t, second)
	if b.SendID != a.SendID || b.Created {
		t.Fatalf("second=%+v want the first record %s unchanged", b, a.SendID)
	}
	records := env.records(t)
	if len(records) != 1 || records[0].Message != "first text" {
		t.Fatalf("records=%+v want one record with the first text", records)
	}
}

func TestSessionSendCapsUnfinishedWebSends(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	// Sends from the CLI do not count against the web cap.
	if _, err := sendqueue.Enqueue("_test", sendQueueTestDir(t), sendqueue.Send{SessionID: env.id, Running: true, Message: "cli", Sender: "cli"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxUnfinishedChatSends; i++ {
		rr := env.do(sendTestRequest{body: sendBody("hello", fmt.Sprintf("client-%04d", i)), origin: "http://localhost"})
		if rr.Code != http.StatusAccepted {
			t.Fatalf("send %d: status=%d body=%s", i, rr.Code, rr.Body.String())
		}
	}
	over := env.do(sendTestRequest{body: sendBody("hello", "client-over"), origin: "http://localhost"})
	if over.Code != http.StatusTooManyRequests || !strings.Contains(over.Body.String(), `"`+ErrCodeRateLimited+`"`) {
		t.Fatalf("send over the cap: status=%d body=%s", over.Code, over.Body.String())
	}
	// A retry of a queued send still gets its record back.
	if retry := env.do(sendTestRequest{body: sendBody("hello", "client-0000"), origin: "http://localhost"}); retry.Code != http.StatusAccepted {
		t.Fatalf("retry at the cap: status=%d body=%s", retry.Code, retry.Body.String())
	}
	// Once one finishes there is room again.
	dir := sendQueueTestDir(t)
	for _, rec := range env.records(t) {
		if rec.Key == chatSendKeyPrefix+env.id+":client-0000" {
			if _, err := sendqueue.Update(dir, rec.SendID, time.Now(), func(r *sendqueue.Record) { r.State = sendqueue.StateLanded }); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rr := env.do(sendTestRequest{body: sendBody("hello", "client-over"), origin: "http://localhost"}); rr.Code != http.StatusAccepted {
		t.Fatalf("send after one finished: status=%d body=%s", rr.Code, rr.Body.String())
	}
}

// existsStorage answers InstanceExists, as session.Storage does, and counts
// full loads.
type existsStorage struct {
	fakeStorage
	loads int
}

func (s *existsStorage) LoadWithGroups() ([]*session.Instance, []*session.GroupData, error) {
	s.loads++
	return s.fakeStorage.LoadWithGroups()
}

func (s *existsStorage) InstanceExists(id string) (bool, error) {
	for _, inst := range s.instances {
		if inst.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func TestSessionSendStatusDoesNotLoadEverySession(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	inst := session.NewInstanceWithTool("chat", t.TempDir(), "claude")
	inst.ID = env.id
	storage := &existsStorage{fakeStorage: fakeStorage{instances: []*session.Instance{inst}, profile: "_test"}}
	service := NewSessionDataService("")
	service.openStorage = func(string) (storageLoader, error) { return storage, nil }
	env.srv.menuData = service
	env.queueUnfinishedSends(t, 1)

	rr := env.do(sendTestRequest{method: http.MethodGet, path: "/api/sessions/" + env.id + "/send-status"})
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"queued-0000"`) {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if rr := env.do(sendTestRequest{method: http.MethodGet, path: "/api/sessions/missing/send-status"}); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown session: status=%d", rr.Code)
	}
	if storage.loads != 0 {
		t.Fatalf("send-status loaded every session %d times", storage.loads)
	}
}

func TestSessionSendRefusesWhenTheQueueCannotBeCounted(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	first := env.do(sendTestRequest{body: sendBody("hello", "client-0001"), origin: "http://localhost"})
	if first.Code != http.StatusAccepted {
		t.Fatalf("first send: status=%d body=%s", first.Code, first.Body.String())
	}
	chatListSends = func(string, string) ([]*sendqueue.Record, error) { return nil, errors.New("permission denied") }
	rr := env.do(sendTestRequest{body: sendBody("hello", "client-0002"), origin: "http://localhost"})
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("unreadable queue: status=%d body=%s", rr.Code, rr.Body.String())
	}
	// A retry of the queued send still gets its record back.
	if retry := env.do(sendTestRequest{body: sendBody("hello", "client-0001"), origin: "http://localhost"}); retry.Code != http.StatusAccepted {
		t.Fatalf("retry: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if n := len(env.records(t)); n != 1 {
		t.Fatalf("records=%d want 1", n)
	}
}

// The other tests stub chatSendBudget. This one keeps the real gate and
// spends past an enforced daily limit, so the route is shown to run
// session.WakeBudget.
func TestSessionSendRefusesAgainstARealEnforcedBudget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	cfgDir := filepath.Join(home, "config", "agent-deck")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte("[costs.budgets]\nenforce = true\ndaily_limit = 1.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	realBudget := chatSendBudget
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	chatSendBudget = realBudget

	storage, err := session.NewStorageWithProfile("_test")
	if err != nil {
		t.Fatal(err)
	}
	if err := costs.NewStore(storage.GetDB().DB()).WriteCostEvent(costs.CostEvent{
		ID: "ev-" + env.id, SessionID: env.id, Timestamp: time.Now(), Model: "claude-test",
		InputTokens: 1000, CostMicrodollars: 5_000_000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := storage.Close(); err != nil {
		t.Fatal(err)
	}

	rr := env.do(sendTestRequest{body: sendBody("hello", "client-0001"), origin: "http://localhost"})
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), `"`+ErrCodeBudgetExceeded+`"`) ||
		!strings.Contains(rr.Body.String(), "daily global limit exceeded") {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if n := len(env.records(t)); n != 0 {
		t.Fatalf("an over-budget send queued %d records", n)
	}
}

func TestSessionSendRetryReturnsLandedRowID(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	req := sendTestRequest{body: sendBody("hello", "client-0001"), origin: "http://localhost"}
	first := decodeSendResponse(t, env.do(req))
	if _, err := sendqueue.Update(sendQueueTestDir(t), first.SendID, time.Now(), func(r *sendqueue.Record) {
		r.State, r.LandedRowID = sendqueue.StateLanded, "user-1"
	}); err != nil {
		t.Fatal(err)
	}
	retry := env.do(req)
	var got chatSendStatus
	if err := json.Unmarshal(retry.Body.Bytes(), &got); err != nil || retry.Code != http.StatusAccepted {
		t.Fatalf("retry: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if got.SendID != first.SendID || !got.Final || got.State != sendqueue.StateLanded || got.LandedRowID != "user-1" {
		t.Fatalf("retry should identify the delivered timeline row: %s", retry.Body.String())
	}
	if len(env.workers) != 1 || len(env.records(t)) != 1 {
		t.Fatal("retry restarted delivery")
	}
}

func TestSessionSendPostCountsAsTheStatusWorkerStart(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	now := time.Now()
	chatStatusNow = func() time.Time { return now }
	if rr := env.do(sendTestRequest{body: sendBody("hello", "client-0001"), origin: "http://localhost"}); rr.Code != http.StatusAccepted {
		t.Fatalf("send: status=%d body=%s", rr.Code, rr.Body.String())
	}
	read := func() {
		t.Helper()
		if rr := env.do(sendTestRequest{method: http.MethodGet, path: "/api/sessions/" + env.id + "/send-status"}); rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
	}
	read()
	if len(env.workers) != 1 {
		t.Fatalf("workers=%v want only the POST's start", env.workers)
	}
	now = now.Add(statusWorkerInterval)
	read()
	if len(env.workers) != 2 {
		t.Fatalf("workers=%v want a status start once the window passed", env.workers)
	}
}

func TestStatusWorkerStartsDropsPassedWindows(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	now := time.Now()
	for i := range 50 {
		srv.allowStatusWorkerStart(fmt.Sprintf("_test/session-%d", i), now)
	}
	srv.allowStatusWorkerStart("_test/later", now.Add(statusWorkerInterval))
	srv.statusWorkerMu.Lock()
	defer srv.statusWorkerMu.Unlock()
	if len(srv.statusWorkerStarts) != 1 {
		t.Fatalf("statusWorkerStarts has %d entries, want only the session started last", len(srv.statusWorkerStarts))
	}
}

// The web route and the `session send` child the queue worker runs must
// agree on what is empty: text the route accepts is never one the child
// refuses as "message is empty".
func TestHasPrintableCharTextIsNotEmptyAfterTrim(t *testing.T) {
	parts := []string{" ", "\t", "\n", "\r", "\x1b", "\x1b[0m", "\x1b[201~", "\x01", "​", " ", "　", "a", "é", "中", "!", "\x7f"}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		var b strings.Builder
		for range 1 + rng.IntN(6) {
			b.WriteString(parts[rng.IntN(len(parts))])
		}
		text := b.String()
		if hasPrintableChar(text) && strings.TrimSpace(text) == "" {
			t.Fatalf("hasPrintableChar(%q) is true but the worker would trim it to empty", text)
		}
	}
}

// Crush opens its command list on a "/": Chat refuses such a message before
// it is queued.
func TestSessionSendToCrushRefusesSlashFirst(t *testing.T) {
	env := newSendTestServer(t, Config{WebMutations: true, ChatSend: true}, true)
	inst := session.NewInstanceWithTool("chat", t.TempDir(), "crush")
	inst.ID = env.id
	env.srv.menuData.(*SessionDataService).openStorage = func(string) (storageLoader, error) {
		return &fakeStorage{instances: []*session.Instance{inst}, profile: "_test"}, nil
	}
	const origin = "http://localhost"
	rr := env.do(sendTestRequest{body: sendBody("/status", "client-0001"), origin: origin})
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "command list") || len(env.records(t)) != 0 {
		t.Fatalf("status=%d body=%s records=%d", rr.Code, rr.Body.String(), len(env.records(t)))
	}
	rr = env.do(sendTestRequest{body: sendBody("look at /tmp/x", "client-0002"), origin: origin})
	if rr.Code != http.StatusAccepted || len(env.records(t)) != 1 {
		t.Fatalf("status=%d body=%s records=%d", rr.Code, rr.Body.String(), len(env.records(t)))
	}
}
