package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/events"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

const testIssuer = "https://deck.example.ts.net"

func testGrok(t *testing.T) (*GrokServer, *fakeExec) {
	t.Helper()
	svc, fx := newTestService(t, DefaultLimits)
	g, err := NewGrokServer(svc, GrokPolicy{Issuer: testIssuer, Profile: "_test", Scopes: []Scope{ScopeRead}})
	if err != nil {
		t.Fatal(err)
	}
	return g, fx
}

func grokRequest(h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, testIssuer+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.HasPrefix(path, "/authorize") || path == "/token" || path == "/revoke" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", testIssuer)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestGrokCloudRegistration(t *testing.T) {
	g, _ := testGrok(t)
	if _, err := g.State.Pair(); err != nil {
		t.Fatal(err)
	}
	const web = "https://www.cursor.com/agents/mcp/oauth/callback"
	const desktop = "http://localhost:8787/callback"
	for _, redirects := range [][]string{
		{desktop}, {web, desktop + "/extra"}, {web, "http://example.com/callback"},
		{"https://other.example/callback", desktop},
	} {
		body, _ := json.Marshal(map[string][]string{"redirect_uris": redirects})
		if w := grokRequest(g, "POST", "/register", string(body), ""); w.Code != 400 {
			t.Fatalf("unexpected registration for %q: %d", redirects, w.Code)
		}
	}
	w := grokRequest(g, "POST", "/register", `{"redirect_uris":["`+web+`","`+desktop+`"]}`, "")
	var registered struct {
		ID        string   `json:"client_id"`
		Redirects []string `json:"redirect_uris"`
	}
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &registered) != nil || !slices.Equal(registered.Redirects, []string{web}) {
		t.Fatalf("expected only cloud callback, got %d %s", w.Code, w.Body)
	}
	for callback, want := range map[string]int{web: 200, desktop: 400} {
		q := url.Values{"client_id": {registered.ID}, "redirect_uri": {callback}, "response_type": {"code"},
			"code_challenge": {strings.Repeat("A", 43)}, "code_challenge_method": {"S256"}}
		if w := grokRequest(g, "GET", "/authorize?"+q.Encode(), "", ""); w.Code != want {
			t.Fatalf("authorizing %q: got %d, want %d", callback, w.Code, want)
		}
	}
}

func TestGrokReadOnlyConnector(t *testing.T) {
	g, fx := testGrok(t)
	for _, p := range []string{"/", "/connect", "/api/assistant/v1/sessions", "/terminal"} {
		if w := grokRequest(g, "GET", p, "", ""); w.Code != 404 {
			t.Fatal(p, w.Code)
		}
	}
	w := grokRequest(g, "POST", MCPPath, "", "")
	if w.Code != 401 || !strings.Contains(w.Header().Get("WWW-Authenticate"), testIssuer+"/.well-known/oauth-protected-resource/mcp") {
		t.Fatal(w)
	}
	for _, p := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server"} {
		if w := grokRequest(g, "GET", p, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), testIssuer) {
			t.Fatal(w)
		}
	}
	const callback = "https://client.example/oauth/callback"
	const verifier = "01234567890123456789012345678901234567890123456789"
	sum := sha256.Sum256([]byte(verifier))
	pair, err := g.State.Pair()
	if err != nil || strings.Contains(pair.Link, pair.Code) || !strings.HasPrefix(pair.Link, "grokbot://") {
		t.Fatal(err)
	}
	w = grokRequest(g, "POST", "/register", `{"redirect_uris":["`+callback+`"],"token_endpoint_auth_method":"none"}`, "")
	var client map[string]any
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &client) != nil {
		t.Fatal(w)
	}
	id := client["client_id"].(string)
	q := url.Values{"client_id": {id}, "redirect_uri": {callback}, "response_type": {"code"}, "state": {"keep+me"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {testIssuer + MCPPath}}
	path := "/authorize?" + q.Encode()
	for k, v := range map[string]string{"code_challenge_method": "plain", "redirect_uri": callback + "/extra", "resource": "https://wrong.example/mcp", "scope": "read approve", "client_id": "unregistered"} {
		old := q.Get(k)
		q.Set(k, v)
		if w = grokRequest(g, "GET", "/authorize?"+q.Encode(), "", ""); w.Code != 400 {
			t.Fatalf("%s accepted: %d", k, w.Code)
		}
		q.Set(k, old)
	}
	for _, bad := range []string{"&resource=https://other.example", "&redirect_uri=https://other.example"} {
		if w = grokRequest(g, "GET", path+bad, "", ""); w.Code != 400 {
			t.Fatal(w)
		}
	}
	if w = grokRequest(g, "GET", path, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), callback) || strings.Contains(w.Body.String(), pair.Code) {
		t.Fatal(w)
	}
	approve := func(code string) *httptest.ResponseRecorder {
		return grokRequest(g, "POST", path, url.Values{"approval": {code}}.Encode(), "")
	}
	if w = approve("wrong"); w.Code != 403 {
		t.Fatal(w)
	}
	w = approve(pair.Code)
	if w.Code != 303 {
		t.Fatal(w)
	}
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil || location.Query().Get("state") != "keep+me" || !strings.HasPrefix(location.String(), callback+"?") {
		t.Fatal(location, err)
	}
	if w = approve(pair.Code); w.Code != 403 {
		t.Fatal("approval replay", w)
	}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {id}, "code": {location.Query().Get("code")}, "redirect_uri": {callback}, "code_verifier": {verifier}, "resource": {testIssuer + MCPPath}}
	exchange := func(status int) map[string]any {
		t.Helper()
		resp := grokRequest(g, "POST", "/token", form.Encode(), "")
		var data map[string]any
		if resp.Code != status || json.Unmarshal(resp.Body.Bytes(), &data) != nil {
			t.Fatal(status, resp)
		}
		return data
	}
	form.Set("code_verifier", verifier+"X")
	exchange(400)
	form.Set("code_verifier", verifier)
	form.Set("redirect_uri", callback+"/extra")
	exchange(400)
	form.Set("redirect_uri", callback)
	tokens := exchange(200)
	exchange(400)
	access, refresh := tokens["access_token"].(string), tokens["refresh_token"].(string)
	contents, err := os.ReadFile(g.State.path)
	if err != nil || strings.Contains(string(contents), access) || strings.Contains(string(contents), refresh) || strings.Contains(string(contents), pair.Code) {
		t.Fatal("raw secret on disk", err)
	}
	mcp := func(tok, method, params string) *httptest.ResponseRecorder {
		return grokRequest(g, "POST", MCPPath, `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`, tok)
	}
	if w = mcp(access, "initialize", "{}"); w.Code != 200 || !strings.Contains(w.Body.String(), "deck.example.ts.net") {
		t.Fatal(w)
	}
	if w = mcp(access, "tools/list", "{}"); strings.Contains(w.Body.String(), `"send_message"`) || strings.Contains(w.Body.String(), `"approve"`) || !strings.Contains(w.Body.String(), "list_sessions") {
		t.Fatal(w)
	}
	if w = mcp(access, "tools/call", `{"name":"list_sessions"}`); !strings.Contains(w.Body.String(), "demo") || fx.last().profile != "_test" {
		t.Fatal(w)
	}
	if w = mcp(access, "tools/call", `{"name":"approve","arguments":{"session":"s2"}}`); !strings.Contains(w.Body.String(), `"isError":true`) || len(fx.calls) != 1 {
		t.Fatal(w)
	}
	legacy := issue(t, g.svc, "legacy", ScopeRead, ScopeApprove)
	if w = mcp(legacy, "ping", "{}"); w.Code != 401 {
		t.Fatal("legacy token accepted")
	}
	if _, err = g.svc.Store.Authenticate(access); err == nil {
		t.Fatal("OAuth credential accepted by legacy store")
	}
	now := time.Now().Add(time.Hour)
	g.State.now = func() time.Time { return now }
	if w = mcp(access, "ping", "{}"); w.Code != 401 {
		t.Fatal("access did not expire")
	}
	if w = grokRequest(g, "POST", "/revoke", url.Values{"client_id": {"other"}, "token": {refresh}}.Encode(), ""); w.Code != 200 {
		t.Fatal(w)
	}
	form = url.Values{"grant_type": {"refresh_token"}, "client_id": {id}, "refresh_token": {refresh}}
	form.Set("scope", "read send")
	exchange(400)
	form.Del("scope")
	newTokens := exchange(200)
	if newTokens["refresh_token"] == refresh || mcp(newTokens["access_token"].(string), "ping", "{}").Code != 200 {
		t.Fatal("rotation failed")
	}
	exchange(400)
	if mcp(newTokens["access_token"].(string), "ping", "{}").Code != 401 {
		t.Fatal("replay did not invalidate family")
	}
}

func TestGrokIsolationAndRevocation(t *testing.T) {
	g, _ := testGrok(t)
	if _, err := g.State.Pair(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(11 * time.Minute)
	g.State.now = func() time.Time { return now }
	if w := grokRequest(g, "POST", "/register", `{"redirect_uris":["https://client.example/oauth"]}`, ""); w.Code != 400 {
		t.Fatal("registered after pairing expired")
	}
	for _, host := range []string{"localhost", "other.example.ts.net"} {
		r := httptest.NewRequest("GET", "https://"+host+"/.well-known/oauth-authorization-server", nil)
		r.Header.Set("X-Forwarded-Host", "deck.example.ts.net")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal("trusted arbitrary Host", host)
		}
	}
	svc := NewService(g.svc.Store, &fakeExec{}, "test")
	other, err := NewGrokServer(svc, GrokPolicy{Issuer: testIssuer, Profile: "other", Scopes: []Scope{ScopeRead}})
	if err != nil {
		t.Fatal(err)
	}
	token := TokenPrefix + secret()
	if err := g.State.update(func(d *grokDisk) error {
		d.Grant = grokGrant{Client: "test-client", Access: HashToken(token), Until: now.Add(time.Hour), AccessUntil: now.Add(time.Minute), Scopes: []Scope{ScopeRead}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ping := func(server *GrokServer) int {
		return grokRequest(server, "POST", MCPPath, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, token).Code
	}
	if ping(g) != 200 || ping(other) != 401 {
		t.Fatal("profile isolation failed")
	}
	restarted, err := NewGrokServer(NewService(g.svc.Store, &fakeExec{}, "test"), g.policy)
	if err != nil || ping(restarted) != 200 {
		t.Fatal("same policy restart lost the grant", err)
	}
	if err := other.State.Revoke(); err != nil || ping(g) != 200 {
		t.Fatal("revoked wrong profile", err)
	}
	if w := grokRequest(g, "POST", "/revoke", url.Values{"client_id": {"test-client"}, "token": {token}}.Encode(), ""); w.Code != 200 || ping(g) != 401 {
		t.Fatal("client revoke failed")
	}
	if _, err := g.State.Pair(); err != nil {
		t.Fatal(err)
	}
	if err := NewGrokState(svc.Store, "_test").Revoke(); err != nil || ping(g) != 401 {
		t.Fatal("revoke not effective", err)
	}
	if status, err := g.State.Status(); err != nil || strings.Contains(status, "pending") {
		t.Fatal("approval still pending", status, err)
	}
	if _, err := g.State.Pair(); err != nil {
		t.Fatal(err)
	}
	changed := g.policy
	changed.Routine = true
	if _, err := NewGrokServer(NewService(g.svc.Store, &fakeExec{}, "test"), changed); err != nil {
		t.Fatal(err)
	}
	if status, err := g.State.Status(); err != nil || strings.Contains(status, "pending") {
		t.Fatal("policy change retained pending approval", status, err)
	}
}

func TestGrokWritePolicy(t *testing.T) {
	svc, fx := newTestService(t, DefaultLimits)
	path := t.TempDir()
	p := GrokPolicy{Issuer: testIssuer, Profile: "_test", Scopes: []Scope{ScopeRead, ScopeSend, ScopeLaunch}, Agents: []string{"codex"}, Projects: []string{path}}
	for _, change := range []func(*GrokPolicy){
		func(c *GrokPolicy) { c.Issuer = "http://localhost" },
		func(c *GrokPolicy) { c.Issuer = "https://public.example" },
		func(c *GrokPolicy) { c.Scopes = []Scope{ScopeRead, ScopeApprove} },
		func(c *GrokPolicy) { c.Projects = nil },
		func(c *GrokPolicy) { c.Agents = []string{"shell"} },
	} {
		bad := p
		change(&bad)
		if _, err := NewGrokServer(svc, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	g, err := NewGrokServer(svc, p)
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{Name: "bot", Profile: p.Profile, Scopes: p.Scopes}
	call := func(name string, args map[string]string) Result {
		data, _ := json.Marshal(args)
		return g.svc.Call(t.Context(), rec, name, data, "grok-bot")
	}
	for _, args := range []map[string]string{
		{"instance": "other", "message": "go", "session": "s2"},
		{"instance": p.instance(), "message": " /quit", "session": "s2"},
		{"instance": p.instance(), "message": "!!ls", "session": "s2"},
		{"instance": p.instance(), "message": " YES ", "session": "s2"},
		{"instance": p.instance(), "message": "1", "session": "s2"},
		{"instance": p.instance(), "message": "\x1b", "session": "s2"},
	} {
		if r := call(ToolSendMessage, args); r.Err == nil {
			t.Fatal("accepted", args)
		}
	}
	launch := map[string]string{"instance": p.instance(), "tool": "claude", "path": path, "title": "next"}
	if r := call(ToolLaunchSession, launch); r.Err == nil {
		t.Fatal("unapproved tool")
	}
	launch["tool"] = "codex"
	launch["path"] = filepath.Dir(path)
	if r := call(ToolLaunchSession, launch); r.Err == nil || len(fx.calls) != 0 {
		t.Fatal("unapproved project")
	}
	launch["path"] = path
	if r := call(ToolLaunchSession, launch); r.Err != nil || !slices.Contains(fx.last().args, "--no-parent") {
		t.Fatal(r.Err, fx.last())
	}
	send := map[string]string{"instance": p.instance(), "message": "Review the tests", "session": "s2"}
	if r := call(ToolSendMessage, send); r.Err != nil || !slices.Contains(fx.last().args, "--require-input-prompt") ||
		!slices.Contains(fx.last().args, "--no-wait") || fx.last().stdin != send["message"] || slices.Contains(fx.last().args, "--json") {
		t.Fatal(r.Err, fx.last())
	}
	target, _ := json.Marshal(grokTarget{ID: "s2", Profile: p.Profile, Agents: p.Agents, Projects: p.Projects})
	for _, tc := range []struct {
		id, agent, dir, ssh string
		ok                  bool
	}{
		{"s2", "codex", path, "", true}, {"s23", "codex", path, "", false}, {"s2", "shell", path, "", false},
		{"s2", "codex", path, "remote", false}, {"s2", "codex", filepath.Dir(path), "", false},
	} {
		t.Setenv(GrokTargetEnv, string(target))
		inst := &session.Instance{ID: tc.id, Tool: tc.agent, ProjectPath: tc.dir, SSHHost: tc.ssh}
		if err := CheckGrokTarget(p.Profile, inst, true, false); (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}

func TestGrokLaunchGroup(t *testing.T) {
	svc, fx := newTestService(t, DefaultLimits)
	project := t.TempDir()
	p := GrokPolicy{Issuer: testIssuer, Profile: "_test", Scopes: []Scope{ScopeRead, ScopeLaunch}, Agents: []string{"codex"}, Projects: []string{project}}
	g, err := NewGrokServer(svc, p)
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{Name: "bot", Profile: p.Profile, Scopes: p.Scopes}
	tools := p.tools(rec)
	i := slices.IndexFunc(tools, func(tool Tool) bool { return tool.Name == ToolLaunchSession })
	if i < 0 {
		t.Fatal("missing launch_session")
	}
	schema := tools[i].InputSchema
	props := schema["properties"].(map[string]any)
	prop, _ := props["group"].(map[string]any)
	if prop["type"] != "string" || slices.Contains(schema["required"].([]string), "group") {
		t.Errorf("expected an optional string group: %v", schema)
	}
	for _, group := range []string{"", "grok-bot-managed", "My Team/reviews"} {
		args := toolArgs{"instance": p.instance(), "tool": "codex", "path": project, "title": "next", "message": "Review tests"}
		want := []string{"launch", "--json", "--no-parent", "-t", "next", "-c", "codex"}
		if group != "" {
			args["group"] = " " + group + " "
			want = append(want, "--group", group)
		}
		want = append(want, "--message-file", "-", project)
		raw, _ := json.Marshal(args)
		if r := g.svc.Call(t.Context(), rec, ToolLaunchSession, raw, "grok-bot"); r.Err != nil {
			t.Fatalf("group %q: %v", group, r.Err)
		}
		if got := fx.last(); !slices.Equal(got.args, want) || got.stdin != args["message"] {
			t.Fatalf("group %q: got %+v, want %q with message on stdin", group, got, want)
		}
	}
}

type grokExec struct {
	fakeExec
	target string
}

func (x *grokExec) Run(ctx context.Context, profile string, args []string, stdin []byte) ([]byte, error) {
	x.target, _ = ctx.Value(grokTargetKey{}).(string)
	out, err := x.fakeExec.Run(ctx, profile, args, stdin)
	if slices.Contains(args, "--queue") {
		return []byte(`{"verdict":"queued","send_id":"q1"}`), nil
	}
	return out, err
}

func TestGrokStartingAgent(t *testing.T) {
	svc, _ := newTestService(t, Limits{WritePerMinute: 40})
	fx := &grokExec{}
	svc.Exec = fx
	path := t.TempDir()
	p := GrokPolicy{Issuer: testIssuer, Profile: "_test", Scopes: []Scope{ScopeRead, ScopeLaunch}, Agents: LaunchTools, Projects: []string{path}}
	g, err := NewGrokServer(svc, p)
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{Name: "bot", Profile: p.Profile, Scopes: p.Scopes}
	for _, tool := range p.tools(rec) {
		if tool.Name == ToolLaunchSession {
			props := tool.InputSchema["properties"].(map[string]any)
			if props["starting_agent"] == nil || slices.Contains(tool.InputSchema["required"].([]string), "starting_agent") {
				t.Errorf("missing optional starting_agent: %v", tool.InputSchema)
			}
		}
	}
	call := func(tool string, agent any) Result {
		raw, _ := json.Marshal(toolArgs{"instance": p.instance(), "tool": tool, "starting_agent": agent, "group": "managed", "path": path, "title": "review"})
		return g.svc.Call(t.Context(), rec, ToolLaunchSession, raw, "grok-bot")
	}
	for _, tool := range LaunchTools {
		if tool != "opencode" {
			if r := call(tool, "plan"); r.Err == nil || r.Err.Code != CodeInvalid || !strings.Contains(r.Err.Message, "opencode") {
				t.Errorf("%s: want opencode-only error, got %v", tool, r.Err)
			}
		}
	}
	for _, agent := range []any{nil, 3, "", " ", "-x", "build\n", "a b", "../plan", "build;sh", strings.Repeat("x", 129)} {
		if r := call("opencode", agent); r.Err == nil || r.Err.Code != CodeInvalid {
			t.Errorf("accepted %#v: %+v", agent, r)
		}
	}
	if len(fx.calls) != 0 {
		t.Fatal("invalid launch reached CLI")
	}
	if r := call("opencode", "code-review_2"); r.Err != nil {
		t.Fatal(r.Err)
	}
	inst := &session.Instance{Tool: "opencode", ProjectPath: path}
	if err := inst.SetOpenCodeOptions(&session.OpenCodeOptions{Model: "provider/model"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(GrokTargetEnv, fx.target)
	if err := CheckGrokTarget(p.Profile, inst, true, true); err != nil {
		t.Fatal(err)
	}
	if opts := inst.GetOpenCodeOptions(); opts == nil || opts.Agent != "code-review_2" || opts.Model != "provider/model" {
		t.Fatalf("launch options: %+v", opts)
	}
}

func TestGrokBusyMessageTools(t *testing.T) {
	for _, name := range []string{"steer_message", "queue_message"} {
		t.Run(name, func(t *testing.T) {
			svc, _ := newTestService(t, Limits{ReadPerMinute: 10, WritePerMinute: 30})
			fx := &grokExec{}
			svc.Exec = fx
			p := GrokPolicy{Issuer: testIssuer, Profile: "_test", Scopes: []Scope{ScopeRead, ScopeSend}, Agents: LaunchTools, AllProjects: true}
			g, err := NewGrokServer(svc, p)
			if err != nil {
				t.Fatal(err)
			}
			rec := Record{Name: "bot", Profile: p.Profile, Scopes: p.Scopes}
			read := Record{Name: "reader", Profile: p.Profile, Scopes: []Scope{ScopeRead}}
			listed := func(r Record) bool {
				return slices.ContainsFunc(p.tools(r), func(tool Tool) bool {
					return tool.Name == name && tool.Scope == ScopeSend && tool.Write && tool.Annotations["readOnlyHint"] == false &&
						slices.Equal(tool.InputSchema["required"].([]string), []string{"session", "message", "instance"})
				})
			}
			if !listed(rec) || listed(read) {
				t.Error("incorrect tool discovery")
			}
			if _, ok := LookupTool(name); ok {
				t.Fatal("Grok-only tool exposed to other connectors")
			}
			args := func(instance, id, msg string) json.RawMessage {
				raw, _ := json.Marshal(toolArgs{"instance": instance, "session": id, "message": msg})
				return raw
			}
			valid := args(p.instance(), "s2", "Review the latest changes")
			if r := svc.Call(t.Context(), read, name, valid, "grok-bot"); r.Err == nil || r.Err.Code != CodeScopeMissing {
				t.Errorf("read-only token: %+v", r)
			}
			for _, raw := range []json.RawMessage{
				args("other", "s2", "review"), args(p.instance(), "bad id", "review"),
				args(p.instance(), "s2", "yes"), args(p.instance(), "s2", "do this\n/quit"),
				args(p.instance(), "s2", "!ls"), args(p.instance(), "s2", "a\x1bb"), args(p.instance(), "s2", ""),
			} {
				if r := svc.Call(t.Context(), rec, name, raw, "grok-bot"); r.Err == nil || r.Err.Code != CodeInvalid {
					t.Errorf("invalid call %s: %+v", raw, r)
				}
			}
			if len(fx.calls) != 0 {
				t.Fatal("refused call reached CLI")
			}
			params, _ := json.Marshal(map[string]any{"name": name, "arguments": valid})
			result, rpcErr := g.mcp.dispatch(t.Context(), rec, rpcRequest{Method: "tools/call", Params: params})
			if rpcErr != nil || result.(map[string]any)["isError"] != false {
				t.Fatalf("tools/call: %v %v", result, rpcErr)
			}
			call := fx.last()
			if call.profile != p.Profile || call.stdin != "Review the latest changes" || !slices.Equal(call.args[:2], []string{"session", "send"}) ||
				!slices.Contains(call.args, "--require-input-prompt") || !slices.Contains(call.args, "--no-tag") ||
				!slices.Equal(call.args[len(call.args)-3:], []string{"--message-file", "-", "s2"}) {
				t.Fatalf("wrong send: %+v", call)
			}
			queue := name == "queue_message"
			if slices.Contains(call.args, "--queue") != queue || slices.Contains(call.args, "--no-wait") == queue {
				t.Fatalf("wrong mode: %v", call.args)
			}
			data := result.(map[string]any)["structuredContent"].(map[string]any)
			if data["instance"] != p.instance() || (queue && data["send_id"] != "q1") {
				t.Fatalf("missing receipt: %v", data)
			}
			path := t.TempDir()
			t.Setenv(GrokTargetEnv, fx.target)
			inst := &session.Instance{ID: "s2", Tool: "opencode", ProjectPath: path}
			opts, err := CheckGrokSendTarget(p.Profile, inst)
			if err != nil || opts.Steer == queue || opts.QueuedTarget == "" {
				t.Fatalf("send mode: %+v %v", opts, err)
			}
			for _, changed := range []*session.Instance{
				{ID: "s2", Tool: "codex", ProjectPath: path},
				{ID: "s2", Tool: "opencode", ProjectPath: t.TempDir()},
				{ID: "s2", Tool: "opencode", ProjectPath: path, SSHHost: "remote"},
			} {
				t.Setenv(GrokTargetEnv, opts.QueuedTarget)
				if _, err := CheckGrokSendTarget(p.Profile, changed); err == nil {
					t.Error("queued delivery followed a changed target")
				}
			}
			for _, tool := range LaunchTools {
				t.Setenv(GrokTargetEnv, fx.target)
				if err := CheckGrokTarget(p.Profile, &session.Instance{ID: "s2", Tool: tool, ProjectPath: path}, true, false); err != nil {
					t.Errorf("%s: %v", tool, err)
				}
			}
			t.Setenv(GrokTargetEnv, fx.target)
			if err := CheckGrokTarget(p.Profile, &session.Instance{ID: "s23", Tool: "codex", ProjectPath: path}, true, false); err == nil {
				t.Error("target ID prefix accepted")
			}
		})
	}
}

func TestGrokAllProjects(t *testing.T) {
	p := GrokPolicy{Issuer: testIssuer, Profile: "_test", Scopes: []Scope{ScopeRead, ScopeSend, ScopeLaunch}, Agents: LaunchTools, AllProjects: true}
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir() // Created after the policy was selected.
	mixed := p
	mixed.Projects = []string{project}
	if mixed.validate() == nil {
		t.Fatal("accepted ambiguous project policy")
	}
	rec := Record{Profile: p.Profile, Scopes: p.Scopes}
	for _, tool := range p.tools(rec) {
		if !tool.Write {
			continue
		}
		launch := tool.Name == ToolLaunchSession
		if launch {
			props := tool.InputSchema["properties"].(map[string]any)
			if _, ok := props["path"].(map[string]any)["enum"]; ok {
				t.Fatal("launch path restricted to a static list")
			}
		}
		a := toolArgs{"tool": "opencode", "path": project, "session": "s2", "message": "Review tests"}
		ctx, err := p.guard(t.Context(), tool, a)
		if err != nil {
			t.Fatal(err)
		}
		check := func(agent, path string, want bool) {
			t.Helper()
			t.Setenv(GrokTargetEnv, ctx.Value(grokTargetKey{}).(string))
			inst := &session.Instance{ID: "s2", ProjectPath: path, Tool: agent}
			if err := CheckGrokTarget(p.Profile, inst, true, launch); (err == nil) != want {
				t.Fatalf("%s %s %q: %v", tool.Name, agent, path, err)
			}
		}
		check("opencode", project, true)
		check("shell", project, false)
		check("opencode", "/", false)
		check("opencode", project+"/..", false)
		check("opencode", t.TempDir(), !launch)
		check("claude", project, !launch)
	}
}

type routineExec struct{ fakeExec }

func (x *routineExec) Run(ctx context.Context, profile string, args []string, stdin []byte) ([]byte, error) {
	if args[0] == "launch" {
		return []byte(`{"session_id":"launched"}`), nil
	}
	if args[len(args)-1] == "failed" {
		return nil, errors.New("send refused")
	}
	return x.fakeExec.Run(ctx, profile, args, stdin)
}

func TestGrokRoutineManagedSessions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	svc, _ := newTestService(t, DefaultLimits)
	svc.Exec = &routineExec{}
	p := GrokPolicy{Issuer: testIssuer, Profile: "_test", Routine: true, Scopes: []Scope{ScopeRead, ScopeSend, ScopeLaunch}, Agents: []string{"claude"}, AllProjects: true}
	g, err := NewGrokServer(svc, p)
	if err != nil {
		t.Fatal(err)
	}
	storage, err := session.NewStorageWithProfile(p.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	project := t.TempDir()
	var instances []*session.Instance
	for _, id := range []string{"launched", "sent", "steered", "queued", "grouped", "other", "read", "failed", "denied", "prefix", "muted"} {
		inst := session.NewInstance(id, project)
		inst.ID, inst.GroupPath = id, "work"
		switch id {
		case "grouped", "muted":
			inst.GroupPath = "grok-bot-managed"
			inst.NoTransitionNotify = id == "muted"
		case "prefix":
			inst.GroupPath = "grok-bot-managed-copy"
		}
		instances = append(instances, inst)
	}
	if err := storage.SaveWithGroups(instances, nil); err != nil {
		t.Fatal(err)
	}
	dir, err := events.DirFor(p.Profile)
	if err != nil {
		t.Fatal(err)
	}
	bus, err := events.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	now := time.Now()
	if err := g.State.update(func(d *grokDisk) error {
		d.Grant = grokGrant{Client: "test-client", Access: HashToken("token"), Refresh: HashToken("refresh"), Started: now, Scopes: p.Scopes, AccessUntil: now.Add(time.Hour), Until: now.Add(time.Hour)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	commit := func(id, turn string) events.Frame {
		t.Helper()
		ev := session.TransitionNotificationEvent{Profile: p.Profile, ChildSessionID: id, TurnUUID: turn, FromStatus: "running", ToStatus: "idle"}
		kind := "session.transition"
		if id == "launched" || id == "other" {
			kind = "session.finished"
		}
		f, err := bus.Commit(kind, id, ev)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	before := commit("sent", "before management")
	svc.now = func() time.Time { return time.UnixMilli(before.TS + 1) }
	for _, tc := range []struct {
		name, id string
		fail     bool
	}{
		{ToolLaunchSession, "launched", false}, {ToolSendMessage, "sent", false},
		{ToolSteerMessage, "steered", false}, {ToolQueueMessage, "queued", false},
		{ToolReadOutput, "read", false}, {ToolSendMessage, "failed", true}, {ToolSendMessage, "denied", true},
	} {
		args := toolArgs{"instance": p.instance(), "session": tc.id, "message": "Review this"}
		switch tc.name {
		case ToolLaunchSession:
			args = toolArgs{"instance": p.instance(), "title": "other", "tool": "claude", "path": project}
		case ToolReadOutput:
			args = toolArgs{"session": tc.id}
		}
		if tc.id == "denied" {
			args["instance"] = "wrong"
		}
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tc.name, "arguments": args}})
		w := grokRequest(g, "POST", MCPPath, string(raw), "token")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"isError":`+fmt.Sprint(tc.fail)) {
			t.Fatalf("%s: %d %s", tc.id, w.Code, w.Body)
		}
	}
	// Refresh and restart with the same grant. A title matching a launch or
	// a successful read must not count as management.
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {"test-client"}, "refresh_token": {"refresh"}}
	if w := grokRequest(g, "POST", "/token", form.Encode(), ""); w.Code != 200 {
		t.Fatalf("refresh failed: %d", w.Code)
	}
	g, err = NewGrokServer(svc, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, inst := range instances {
		commit(inst.ID, "after management")
	}
	var posts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Events []routineEvent }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		var ids []string
		for _, e := range body.Events {
			ids = append(ids, e.Session)
		}
		if !slices.Equal(ids, []string{"launched", "sent", "steered", "queued", "grouped"}) {
			t.Errorf("unexpected webhook sessions: %v", ids)
		}
		posts.Add(1)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err = g.follow(ctx, GrokRoutine{srv.URL, "key"}, srv.Client(), 25*time.Millisecond)
	if (err != nil && !errors.Is(err, context.DeadlineExceeded)) || posts.Load() != 1 {
		t.Fatalf("posts=%d err=%v", posts.Load(), err)
	}
	if err := g.State.Revoke(); err != nil {
		t.Fatal(err)
	}
	if err := g.State.update(func(d *grokDisk) error {
		d.Grant = grokGrant{Started: time.Now(), Until: now.Add(time.Hour)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// An in-flight request authenticated under the old grant finishes late.
	old := Record{Name: "grok-bot._test", Profile: p.Profile, Scopes: p.Scopes, CreatedAt: now}
	raw, _ := json.Marshal(toolArgs{"instance": p.instance(), "session": "sent", "message": "Review again"})
	if r := svc.Call(t.Context(), old, ToolSendMessage, raw, "grok-bot"); r.Err != nil {
		t.Fatal(r.Err)
	}
	last := commit("sent", "new pairing")
	resume, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	_ = g.follow(resume, GrokRoutine{srv.URL, "key"}, srv.Client(), 25*time.Millisecond)
	checkpoint, err := os.ReadFile(g.State.path + ".events")
	var progress routineProgress
	if err != nil || json.Unmarshal(checkpoint, &progress) != nil || progress.Cursor != last.Cursor || posts.Load() != 1 {
		t.Fatalf("new pairing must checkpoint ignored events without posting: cursor=%d want=%d posts=%d err=%v", progress.Cursor, last.Cursor, posts.Load(), err)
	}
}

func TestGrokRoutineRetryAndResume(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	g, _ := testGrok(t)
	storage, err := session.NewStorageWithProfile(g.policy.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	inst := session.NewInstance("grouped", t.TempDir())
	inst.ID, inst.GroupPath = "s2", "grok-bot-managed"
	if err := storage.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}
	dir, err := events.DirFor(g.policy.Profile)
	if err != nil {
		t.Fatal(err)
	}
	bus, err := events.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	now := time.Now()
	if err := g.State.update(func(d *grokDisk) error {
		d.Grant = grokGrant{Started: now, Until: now.Add(time.Hour)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ev := session.TransitionNotificationEvent{ChildSessionID: "s2", Profile: g.policy.Profile, FromStatus: "running", ToStatus: "waiting", DeadLetterReason: "orphan", DeliveryResult: "dropped_no_target", ChildTitle: "private", Text: "private", TurnUUID: "private"}
	var last events.Frame
	for _, reason := range []string{"orphan", "orphan", "self_conductor", "no_notify"} {
		ev.DeadLetterReason = reason
		last, err = bus.Commit("session.transition", ev.ChildSessionID, ev)
		if err != nil {
			t.Fatal(err)
		}
	}
	var posts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer test-key" || strings.Contains(string(raw), "private") || strings.Count(string(raw), `"session":"s2"`) != 1 || !strings.Contains(string(raw), g.policy.instance()) {
			t.Errorf("bad notification: %s", raw)
		}
		if posts.Add(1) == 1 {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	h := GrokRoutine{srv.URL, "test-key"}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if err = g.follow(ctx, h, srv.Client(), 25*time.Millisecond); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatal(err)
	}
	checkpoint := func() routineProgress {
		raw, err := os.ReadFile(g.State.path + ".events")
		if err != nil {
			t.Fatal(err)
		}
		var progress routineProgress
		if err = json.Unmarshal(raw, &progress); err != nil {
			t.Fatal(err)
		}
		return progress
	}
	if checkpoint().Cursor >= last.Cursor {
		t.Fatal("advanced past failed delivery")
	}
	retry, done := context.WithTimeout(ctx, 300*time.Millisecond)
	defer done()
	if err = g.follow(retry, h, srv.Client(), 25*time.Millisecond); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if posts.Load() != 2 || checkpoint().Cursor != last.Cursor {
		t.Fatal(posts.Load(), checkpoint())
	}
	ev.DeadLetterReason = "orphan"
	next, err := bus.Commit("session.transition", ev.ChildSessionID, ev)
	if err != nil {
		t.Fatal(err)
	}
	resume, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	_ = g.follow(resume, h, srv.Client(), 25*time.Millisecond)
	if posts.Load() != 2 || checkpoint().Cursor != next.Cursor {
		t.Fatal("repeated an acknowledged turn", posts.Load(), checkpoint())
	}
	ev.TurnUUID = "new-turn"
	moved, err := bus.Commit("session.transition", ev.ChildSessionID, ev)
	if err != nil {
		t.Fatal(err)
	}
	inst.GroupPath = "elsewhere"
	if err := storage.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}
	afterMove, cancelMove := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancelMove()
	_ = g.follow(afterMove, h, srv.Client(), 25*time.Millisecond)
	if posts.Load() != 2 || checkpoint().Cursor != moved.Cursor {
		t.Fatal("group opt-in persisted after moving out", posts.Load(), checkpoint())
	}
}
