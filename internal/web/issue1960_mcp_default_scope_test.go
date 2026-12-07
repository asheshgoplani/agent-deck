package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// newIssue1960Server serves one session of the given tool against the REAL
// MCP manager, so a scope the tool does not have is refused by the store
// exactly as in production (the 500 the issue reported), not by a fake.
func newIssue1960Server(t *testing.T, tool, project string) *Server {
	t.Helper()
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", WebMutations: true})
	srv.menuData = &fakeMenuDataLoader{
		snapshot: &MenuSnapshot{
			Items: []MenuItem{
				{Type: MenuItemTypeSession, Session: &MenuSession{
					ID: "sess-1960", Title: "issue1960", Tool: tool,
					Status: session.StatusRunning, ProjectPath: project,
				}},
			},
		},
	}
	srv.SetMCPManager(NewDefaultMCPManager())
	return srv
}

func issue1960Do(t *testing.T, srv *Server, method, path string) (int, map[string]string) {
	t.Helper()
	req := newLocalRequest(method, path, nil)
	req.Header.Set("Origin", "http://"+req.Host)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var body map[string]string
	_ = json.NewDecoder(rr.Body).Decode(&body)
	if rr.Code != http.StatusOK {
		t.Logf("%s %s -> %d %v", method, path, rr.Code, body)
	}
	return rr.Code, body
}

// Regression for #1960: bodyless MCP attach/detach hardcoded scope "local",
// a store Codex and Gemini do not have, so every such call was a guaranteed 500.
//
// For every MCP-capable tool, against the real stores: a bodyless attach lands
// in the tool's own default scope, a bodyless detach of the attached server
// succeeds in that scope, and a bodyless detach of a server that is attached
// nowhere (the detect-scope fallback) also uses the tool's default scope
// instead of failing.
func TestRegression_Issue1960_BodylessMCPMutationsUseToolDefaultScope(t *testing.T) {
	tools := make([]string, 0, len(toolScopeMatrix))
	for tool := range toolScopeMatrix {
		tools = append(tools, tool)
	}
	sort.Strings(tools)

	for _, tool := range tools {
		want := toolScopeMatrix[tool][0]
		t.Run(tool, func(t *testing.T) {
			mcpStoreEnv(t)
			project := t.TempDir()
			srv := newIssue1960Server(t, tool, project)
			const path = "/api/sessions/sess-1960/mcps/alpha"

			code, body := issue1960Do(t, srv, http.MethodPost, path)
			if code != http.StatusOK {
				t.Fatalf("bodyless attach for %s: status %d, want 200 (%v)", tool, code, body)
			}
			if body["scope"] != want {
				t.Errorf("bodyless attach for %s used scope %q, want %q", tool, body["scope"], want)
			}
			attached, err := NewDefaultMCPManager().ListAttached(MCPTarget{Tool: tool, ProjectPath: project})
			if err != nil {
				t.Fatalf("ListAttached: %v", err)
			}
			if !slices.Contains(attached[want], "alpha") {
				t.Fatalf("after attach, scope %q for %s = %v, want alpha", want, tool, attached[want])
			}

			code, body = issue1960Do(t, srv, http.MethodDelete, path)
			if code != http.StatusOK {
				t.Fatalf("bodyless detach of attached server for %s: status %d, want 200 (%v)", tool, code, body)
			}
			if body["scope"] != want {
				t.Errorf("detach for %s used scope %q, want %q", tool, body["scope"], want)
			}

			// Now attached nowhere: detectAttachedScope finds nothing and the
			// handler must fall back to the tool's default, not "local".
			code, body = issue1960Do(t, srv, http.MethodDelete, path)
			if code != http.StatusOK {
				t.Fatalf("bodyless detach of unattached server for %s: status %d, want 200 (%v)", tool, code, body)
			}
			if body["scope"] != want {
				t.Errorf("fallback detach for %s used scope %q, want %q", tool, body["scope"], want)
			}
		})
	}
}
