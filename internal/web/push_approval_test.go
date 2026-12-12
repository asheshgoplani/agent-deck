package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	pushEndpointA = "https://push.example/sub-a"
	pushEndpointB = "https://push.example/sub-b"
)

// pushApprovalEnv is an input-prompt test server (fake Codex pane) plus a
// push service with a fake sender and two unfocused phones, wired as
// NewServer wires them.
type pushApprovalEnv struct {
	*inputPromptTestEnv
	push   *pushService
	sender *fakePushSender
	now    time.Time
}

func newPushApprovalEnv(t *testing.T, o inputPromptTestOpts, pane *approvalPane, ms MenuSession) *pushApprovalEnv {
	t.Helper()
	env := &pushApprovalEnv{inputPromptTestEnv: newInputPromptTestServer(t, o, pane), sender: &fakePushSender{}, now: time.Now()}
	oldNow := inputPromptNow
	t.Cleanup(func() { inputPromptNow = oldNow })
	inputPromptNow = func() time.Time { return env.now }

	ms.ID, ms.Title = env.id, "worker"
	running, waiting := ms, ms
	running.Status, waiting.Status = "running", "waiting"
	snap := func(s MenuSession) *MenuSnapshot {
		return &MenuSnapshot{Profile: "_test", Items: []MenuItem{{Type: MenuItemTypeSession, Session: &s}}}
	}
	store := newFakePushStore()
	unfocused := false
	for _, endpoint := range []string{pushEndpointA, pushEndpointB} {
		_ = store.Upsert(context.Background(), pushSubscription{Endpoint: endpoint, ClientFocused: &unfocused, Keys: pushSubscriptionKeys{P256DH: "k1", Auth: "k2"}})
	}
	env.push = &pushService{
		enabled:    true,
		menuData:   &rotatingPushMenuData{snapshots: []*MenuSnapshot{snap(running), snap(waiting)}},
		store:      store,
		sender:     env.sender,
		lastStatus: make(map[string]string),
		approvals:  env.srv,
	}
	env.push.syncOnce(context.Background()) // baseline
	env.push.syncOnce(context.Background()) // running -> waiting: the push
	return env
}

// messages returns the pushes sent, keyed by the endpoint their ticket is for
// (the fake sender does not record it, so match on the store's ticket).
func (e *pushApprovalEnv) messages(t *testing.T) []pushMessage {
	t.Helper()
	var out []pushMessage
	for _, payload := range e.sender.payloads {
		var msg pushMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			t.Fatalf("decode push %s: %v", payload, err)
		}
		out = append(out, msg)
	}
	return out
}

// ticketFor returns the push sent to endpoint's ticket and Deny choice.
func (e *pushApprovalEnv) ticketFor(t *testing.T, endpoint string) (string, string) {
	t.Helper()
	for _, msg := range e.messages(t) {
		if msg.Approval == nil || msg.Approval.Ticket == "" {
			continue
		}
		e.srv.pushTickets.mu.Lock()
		ticket := e.srv.pushTickets.tickets[msg.Approval.Ticket]
		e.srv.pushTickets.mu.Unlock()
		if ticket != nil && ticket.endpoint == endpoint {
			return msg.Approval.Ticket, msg.Approval.Options[0].Choice
		}
	}
	t.Fatalf("no ticket for %s in %d pushes", endpoint, len(e.sender.payloads))
	return "", ""
}

type pushAnswer struct {
	ticket, choice, endpoint string
	bearer                   string
}

func (e *pushApprovalEnv) answer(a pushAnswer) (int, string) {
	b, _ := json.Marshal(map[string]string{"ticket": a.ticket, "choice": a.choice, "endpoint": a.endpoint})
	rr := e.do(inputPromptRequest{path: "/api/push/answer", body: string(b), origin: "http://localhost", bearer: a.bearer})
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if rr.Code != http.StatusOK && !strings.HasSuffix(body.Error.Message, "answer in the app") {
		return rr.Code, "message lacks 'answer in the app': " + body.Error.Message
	}
	return rr.Code, body.Error.Code
}

func codexMenuSession() MenuSession { return MenuSession{Tool: "codex"} }

// The user flow: a Codex approval sends a push with a Deny button and no
// command text; Deny presses only the "No" digit; the same button again, and
// the other phone's button, send nothing more.
func TestPushApprovalDenyAnswersOnlyTheNoOption(t *testing.T) {
	pane := &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle}
	env := newPushApprovalEnv(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane, codexMenuSession())

	msgs := env.messages(t)
	if len(msgs) != 2 {
		t.Fatalf("pushes = %d, want one per phone", len(msgs))
	}
	for i, msg := range msgs {
		raw := string(env.sender.payloads[i])
		if strings.Contains(raw, "curl") || strings.Contains(raw, "example.com") {
			t.Fatalf("push carries command text on the lock screen: %s", raw)
		}
		a := msg.Approval
		if a == nil || a.Kind != pushApprovalKindCodex || a.Ticket == "" || a.ExpiresAt == "" || !msg.RequireInt {
			t.Fatalf("push = %+v approval %+v", msg, a)
		}
		if fmt.Sprint(a.Options) != fmt.Sprint([]inputPromptOption{{Choice: "3", Label: "Deny"}}) {
			t.Fatalf("options = %+v, want only Deny on option 3", a.Options)
		}
		// Even a phone with a ticket may only support tapping the notification.
		if want := "Codex wants approval. Open the app to review."; msg.Body != want {
			t.Fatalf("lock-screen body = %q, want %q", msg.Body, want)
		}
	}
	if msgs[0].Approval.Ticket == msgs[1].Approval.Ticket {
		t.Fatal("two phones share one ticket")
	}

	ticket, choice := env.ticketFor(t, pushEndpointA)
	if code, errCode := env.answer(pushAnswer{ticket: ticket, choice: choice, endpoint: pushEndpointA}); code != http.StatusOK {
		t.Fatalf("Deny = %d %s", code, errCode)
	}
	if fmt.Sprint(pane.keys) != "[3]" {
		t.Fatalf("keys = %v, want exactly [3]", pane.keys)
	}
	if code, errCode := env.answer(pushAnswer{ticket: ticket, choice: choice, endpoint: pushEndpointA}); code != http.StatusConflict || errCode != ErrCodeAlreadyAnswered {
		t.Fatalf("second tap = %d %s, want 409 %s", code, errCode, ErrCodeAlreadyAnswered)
	}
	other, _ := env.ticketFor(t, pushEndpointB)
	if code, errCode := env.answer(pushAnswer{ticket: other, choice: choice, endpoint: pushEndpointB}); code != http.StatusConflict || errCode != ErrCodeNoPrompt {
		t.Fatalf("other phone's tap = %d %s, want 409 %s", code, errCode, ErrCodeNoPrompt)
	}
	if len(pane.keys) != 1 {
		t.Fatalf("later taps sent keys %v", pane.keys)
	}
}

// Every doubt sends nothing and says "answer in the app".
func TestPushApprovalRefusalsSendNothing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cfg      Config
		panes    []string // the push's read, then later reads
		before   func(*pushApprovalEnv)
		answer   func(ticket, choice string) pushAnswer
		wantCode int
		wantErr  string
	}{
		{name: "no auth", cfg: Config{Token: "secret"},
			answer:   func(tk, c string) pushAnswer { return pushAnswer{ticket: tk, choice: c, endpoint: pushEndpointA} },
			wantCode: 401, wantErr: ErrCodeUnauthorized},
		{name: "unknown ticket",
			answer:   func(_, c string) pushAnswer { return pushAnswer{ticket: "forged", choice: c, endpoint: pushEndpointA} },
			wantCode: 409, wantErr: ErrCodeTicketUnknown},
		{name: "approve instead of deny",
			answer:   func(tk, _ string) pushAnswer { return pushAnswer{ticket: tk, choice: "1", endpoint: pushEndpointA} },
			wantCode: 409, wantErr: ErrCodeTicketMismatch},
		{name: "other phone's endpoint",
			answer:   func(tk, c string) pushAnswer { return pushAnswer{ticket: tk, choice: c, endpoint: pushEndpointB} },
			wantCode: 409, wantErr: ErrCodeTicketMismatch},
		{name: "expired", before: func(e *pushApprovalEnv) { e.now = e.now.Add(pushTicketTTL) },
			wantCode: 409, wantErr: ErrCodeTicketExpired},
		{name: "not read in the last 10 s", before: func(e *pushApprovalEnv) { e.now = e.now.Add(inputPromptFreshness + time.Second) },
			wantCode: 409, wantErr: ErrCodeStalePrompt},
		{name: "prompt swapped", panes: []string{approvalPaneA, approvalPaneB},
			wantCode: 409, wantErr: ErrCodePromptChanged},
		{name: "prompt gone", panes: []string{approvalPaneA, approvalPaneIdle},
			wantCode: 409, wantErr: ErrCodeNoPrompt},
		// The refresh tick sees the prompt clear, then the same text is asked
		// again: a new occurrence, so the old push cannot answer it.
		{name: "same prompt asked again", panes: []string{approvalPaneA, approvalPaneIdle, approvalPaneA},
			before:   func(e *pushApprovalEnv) { e.srv.refreshPushApprovals() },
			wantCode: 409, wantErr: ErrCodePromptChanged},
		{name: "read-only since the push", before: func(e *pushApprovalEnv) { e.srv.cfg.ReadOnly = true },
			wantCode: 403, wantErr: ErrCodeReadOnly},
		{name: "web mutations off since the push", before: func(e *pushApprovalEnv) { e.srv.cfg.WebMutations = false },
			wantCode: 403, wantErr: ErrCodeForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.panes == nil {
				tc.panes = []string{approvalPaneA}
			}
			tc.cfg.WebMutations = true
			pane := &approvalPane{panes: tc.panes, afterKey: approvalPaneIdle}
			env := newPushApprovalEnv(t, inputPromptTestOpts{cfg: tc.cfg}, pane, codexMenuSession())
			ticket, choice := env.ticketFor(t, pushEndpointA)
			if tc.before != nil {
				tc.before(env)
			}
			a := pushAnswer{ticket: ticket, choice: choice, endpoint: pushEndpointA}
			if tc.answer != nil {
				a = tc.answer(ticket, choice)
			}
			if code, errCode := env.answer(a); code != tc.wantCode || errCode != tc.wantErr {
				t.Fatalf("answer = %d %s, want %d %s", code, errCode, tc.wantCode, tc.wantErr)
			}
			if len(pane.keys) != 0 {
				t.Fatalf("sent keys %v", pane.keys)
			}
		})
	}
}

// The push tick keeps re-reading the pane while a ticket lives, so a tap
// 16 s after the push still answers when every read showed the same prompt.
func TestPushApprovalRefreshKeepsTicketFresh(t *testing.T) {
	pane := &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle}
	env := newPushApprovalEnv(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane, codexMenuSession())
	ticket, choice := env.ticketFor(t, pushEndpointA)
	for range 2 {
		env.now = env.now.Add(8 * time.Second)
		env.push.syncOnce(context.Background())
	}
	if code, errCode := env.answer(pushAnswer{ticket: ticket, choice: choice, endpoint: pushEndpointA}); code != http.StatusOK {
		t.Fatalf("Deny = %d %s", code, errCode)
	}
	if fmt.Sprint(pane.keys) != "[3]" {
		t.Fatalf("keys = %v", pane.keys)
	}
}

// Pushes with no Deny button: the server would not answer, or cannot from a
// push. None carries a ticket or the request text.
func TestPushApprovalReviewOnly(t *testing.T) {
	header := "  Would you like to run the following command?\n\n  $ make\n\n"
	for _, tc := range []struct {
		name     string
		cfg      Config
		tool     string
		ms       MenuSession
		pane     string
		wantKind string
	}{
		{name: "claude permission dialog", cfg: Config{WebMutations: true}, tool: "claude", ms: MenuSession{Tool: "claude", Substate: "interactive-menu"}, pane: approvalPaneIdle, wantKind: pushApprovalKindClaude},
		{name: "claude waiting at its prompt", cfg: Config{WebMutations: true}, tool: "claude", ms: MenuSession{Tool: "claude"}, pane: approvalPaneIdle},
		{name: "codex prompt not readable in full", cfg: Config{WebMutations: true}, ms: codexMenuSession(), pane: "  $ make\n\n" + approvalMenu, wantKind: pushApprovalKindCodex},
		{name: "codex two No options", cfg: Config{WebMutations: true}, ms: codexMenuSession(), pane: header + "› 1. Yes, proceed (y)\n  2. No, skip (n)\n  3. No, and tell Codex (esc)\n", wantKind: pushApprovalKindCodex},
		{name: "codex web mutations off", cfg: Config{}, ms: codexMenuSession(), pane: approvalPaneA, wantKind: pushApprovalKindCodex},
		{name: "codex read-only", cfg: Config{WebMutations: true, ReadOnly: true}, ms: codexMenuSession(), pane: approvalPaneA, wantKind: pushApprovalKindCodex},
		{name: "codex no prompt", cfg: Config{WebMutations: true}, ms: codexMenuSession(), pane: approvalPaneIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pane := &approvalPane{panes: []string{tc.pane}}
			env := newPushApprovalEnv(t, inputPromptTestOpts{cfg: tc.cfg, tool: tc.tool}, pane, tc.ms)
			for _, msg := range env.messages(t) {
				if tc.wantKind == "" {
					if msg.Approval != nil {
						t.Fatalf("approval = %+v, want a plain push", msg.Approval)
					}
					continue
				}
				a := msg.Approval
				if a == nil || a.Kind != tc.wantKind || a.Ticket != "" || len(a.Options) != 0 || !strings.Contains(msg.Body, "Open the app") {
					t.Fatalf("push = %+v approval %+v, want Review only", msg, a)
				}
			}
			if len(env.srv.pushTickets.tickets) != 0 || len(pane.keys) != 0 {
				t.Fatalf("tickets %d keys %v", len(env.srv.pushTickets.tickets), pane.keys)
			}
		})
	}
}

func TestPushDenyOption(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		want   string
	}{
		{labels: []string{"Yes, proceed (y)", "No, and tell Codex what to do differently (esc)"}, want: "2"},
		{labels: []string{"Yes", "No"}, want: "2"},
		{labels: []string{"Yes", "Nope, later"}},
		{labels: []string{"Yes", "Run `no` (n)"}},
		{labels: []string{"Yes, and don't ask again for `no, x`", "Cancel"}},
		{labels: []string{"No, skip", "Yes", "No, stop"}},
	} {
		view := &inputPrompt{}
		for i, label := range tc.labels {
			view.Options = append(view.Options, inputPromptOption{Choice: fmt.Sprint(i + 1), Label: label})
		}
		got, ok := pushDenyOption(view)
		if (tc.want == "") == ok || got.Choice != tc.want {
			t.Fatalf("%q: got %+v %v, want %q", tc.labels, got, ok, tc.want)
		}
	}
}

// The same Deny over a real loopback HTTP server, as the service worker sends
// it: the token cookie from a tokened visit, same-origin Origin, JSON body.
// Without the cookie, or without an Origin, nothing is sent.
func TestPushApprovalDenyOverHTTPWithTokenCookie(t *testing.T) {
	pane := &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle}
	env := newPushApprovalEnv(t, inputPromptTestOpts{cfg: Config{WebMutations: true, Token: "secret"}}, pane, codexMenuSession())
	ts := httptest.NewServer(env.srv.Handler())
	t.Cleanup(ts.Close)
	ticket, choice := env.ticketFor(t, pushEndpointA)
	body := `{"ticket":"` + ticket + `","choice":"` + choice + `","endpoint":"` + pushEndpointA + `"}`
	post := func(client *http.Client, origin string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/push/answer", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if code := post(&http.Client{}, ts.URL); code != http.StatusUnauthorized {
		t.Fatalf("no cookie = %d, want 401", code)
	}
	jar, _ := cookiejar.New(nil)
	phone := &http.Client{Jar: jar}
	resp, err := phone.Get(ts.URL + "/healthz?token=secret")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if code := post(phone, ""); code != http.StatusForbidden {
		t.Fatalf("no Origin = %d, want 403", code)
	}
	if len(pane.keys) != 0 {
		t.Fatalf("refused requests sent keys %v", pane.keys)
	}
	if code := post(phone, ts.URL); code != http.StatusOK {
		t.Fatalf("Deny with cookie = %d, want 200", code)
	}
	if fmt.Sprint(pane.keys) != "[3]" {
		t.Fatalf("keys = %v, want exactly [3]", pane.keys)
	}
}

// TestPushApprovalLogHoldsNoRequestText: CodeQL go/log-injection on the
// push_answer line. The log is built only from server-held values: the
// ticket appears as a label derived when the server minted it (never any
// part of the ticket the client sent, which is a bearer secret), and the
// session id and option come from the stored ticket.
func TestPushApprovalLogHoldsNoRequestText(t *testing.T) {
	var buf bytes.Buffer
	old := inputPromptLog
	inputPromptLog = slog.New(slog.NewJSONHandler(&buf, nil))
	t.Cleanup(func() { inputPromptLog = old })

	pane := &approvalPane{panes: []string{approvalPaneA}, afterKey: approvalPaneIdle}
	env := newPushApprovalEnv(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane, codexMenuSession())
	env.messages(t)
	ticket, choice := env.ticketFor(t, pushEndpointA)
	if code, errCode := env.answer(pushAnswer{ticket: ticket, choice: choice, endpoint: pushEndpointA}); code != http.StatusOK {
		t.Fatalf("Deny = %d %s", code, errCode)
	}

	var line map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(l), &entry); err == nil && entry["msg"] == "push_answer" {
			line = entry
		}
	}
	if line == nil {
		t.Fatalf("no push_answer log line in %q", buf.String())
	}
	if line["outcome"] != "answered" || line["option"] != choice {
		t.Fatalf("log line = %v", line)
	}
	if strings.Contains(buf.String(), ticket[:6]) {
		t.Fatalf("log holds part of the ticket the client sent: %s", buf.String())
	}
	if label, _ := line["ticket"].(string); label != pushTicketLabel(ticket) || len(label) != 8 {
		t.Fatalf("ticket label = %v, want %q", line["ticket"], pushTicketLabel(ticket))
	}
}

// TestPushApprovalSkipsUnsendableSubscription checks that subscriptions dropped
// by sendableSubscription do not mint unused approval tickets (and do not keep
// refreshPushApprovals polling the pane for 120s).
func TestPushApprovalSkipsUnsendableSubscription(t *testing.T) {
	pane := &approvalPane{panes: []string{approvalPaneA}}
	ipt := newInputPromptTestServer(t, inputPromptTestOpts{cfg: Config{WebMutations: true}}, pane)
	sender := &fakePushSender{}

	ms := codexMenuSession()
	ms.ID, ms.Title = ipt.id, "worker"
	running, waiting := ms, ms
	running.Status, waiting.Status = "running", "waiting"
	snap := func(s MenuSession) *MenuSnapshot {
		return &MenuSnapshot{Profile: "_test", Items: []MenuItem{{Type: MenuItemTypeSession, Session: &s}}}
	}

	store := newFakePushStore()
	unfocused := false
	// Loopback HTTP endpoint fails storedPushSubscriptionCheck and is dropped.
	_ = store.Upsert(context.Background(), pushSubscription{
		Endpoint:      "http://127.0.0.1/invalid-sub",
		ClientFocused: &unfocused,
		Keys:          pushSubscriptionKeys{P256DH: "k1", Auth: "k2"},
	})

	svc := &pushService{
		enabled:    true,
		menuData:   &rotatingPushMenuData{snapshots: []*MenuSnapshot{snap(running), snap(waiting)}},
		store:      store,
		sender:     sender,
		lastStatus: make(map[string]string),
		approvals:  ipt.srv,
	}
	svc.syncOnce(context.Background())
	svc.syncOnce(context.Background())

	if len(sender.payloads) != 0 {
		t.Fatalf("sent %d pushes to unsendable subscription, want 0", len(sender.payloads))
	}
	if got := len(ipt.srv.pushTickets.tickets); got != 0 {
		t.Fatalf("minted %d tickets for unsendable subscription, want 0", got)
	}
}
