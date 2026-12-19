package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Web-set text that the TUI draws must not carry terminal escapes: POST
// /api/sessions checks tool like PATCH does, and refuses control characters
// in projectPath and groupPath; POST .../move refuses them in groupPath.

var webHostile = []string{
	"x\u001b]52;c;ZXZpbA==\u0007y",
	"x\u001b[2;2Hy",
	"x\u009d52;c;x\u009cy",
	"x\u0007y",
	"x\ry",
	"x\u202ey",
}

func postCreate(t *testing.T, srv *Server, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := newLocalRequest(http.MethodPost, "/api/sessions", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

func newCreateTestServer(called *bool) *Server {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", WebMutations: true})
	srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}
	srv.mutator = &fakeMutator{
		createSessionFn: func(_, _, _, _, _, _, _ string) (string, error) {
			*called = true
			return "new-id", nil
		},
	}
	return srv
}

func TestSessionCreateRejectsUnsafeToolName(t *testing.T) {
	for _, tool := range append(append([]string{}, webHostile...), "a b", "claude\n", "../x", strings.Repeat("a", 65)) {
		called := false
		srv := newCreateTestServer(&called)
		rr := postCreate(t, srv, map[string]any{"title": "t", "tool": tool, "projectPath": "/tmp"})
		if rr.Code != http.StatusBadRequest || called {
			t.Fatalf("tool %q: status %d called=%v: %s", tool, rr.Code, called, rr.Body.String())
		}
	}
	for _, tool := range []string{"", "claude", "shell", "my-agy", "capture_tool", "a.b"} {
		called := false
		srv := newCreateTestServer(&called)
		rr := postCreate(t, srv, map[string]any{"title": "t", "tool": tool, "projectPath": "/tmp"})
		if rr.Code != http.StatusCreated || !called {
			t.Fatalf("tool %q refused: status %d: %s", tool, rr.Code, rr.Body.String())
		}
	}
}

func TestSessionCreateRejectsUnsafePaths(t *testing.T) {
	for _, p := range webHostile {
		for _, field := range []string{"projectPath", "groupPath"} {
			called := false
			srv := newCreateTestServer(&called)
			body := map[string]any{"title": "t", "tool": "claude", "projectPath": "/tmp", "groupPath": "work"}
			body[field] = "/tmp/" + p
			rr := postCreate(t, srv, body)
			if rr.Code != http.StatusBadRequest || called {
				t.Fatalf("%s %q: status %d called=%v: %s", field, p, rr.Code, called, rr.Body.String())
			}
		}
	}
}

// create_dir must not make a directory whose name holds an escape.
func TestSessionCreateDirRefusesUnsafePathBeforeMkdir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a\u001b]52;c;ZXZpbA==\u0007b")
	called := false
	srv := newCreateTestServer(&called)
	rr := postCreate(t, srv, map[string]any{"title": "t", "tool": "claude", "projectPath": dir, "createDir": true})
	if rr.Code != http.StatusBadRequest || called {
		t.Fatalf("status %d called=%v: %s", rr.Code, called, rr.Body.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory was created: %v", err)
	}
}

func TestSessionMoveRejectsUnsafeGroupPath(t *testing.T) {
	for _, p := range webHostile {
		called := false
		srv := newMoveTestServer(true, &fakeMutator{
			moveSessionFn: func(id, groupPath string) (string, bool, error) {
				called = true
				return groupPath, false, nil
			},
		})
		b, _ := json.Marshal(map[string]string{"groupPath": "work/" + p})
		rr := postMove(srv, "sess-001", string(b))
		if rr.Code != http.StatusBadRequest || called {
			t.Fatalf("groupPath %q: status %d called=%v: %s", p, rr.Code, called, rr.Body.String())
		}
	}
}

// A custom tool is any TOML key in the user's config, and the new-session
// dialog offers it (PickerToolNames), so create and PATCH must accept it by
// exact name even outside the identifier charset. A configured name that
// carries an escape is still refused, and so is an unconfigured odd name.
func TestSessionCreateAndPatchAcceptConfiguredCustomToolNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	custom := []string{"my tool", "Claude Code", "outil-é", "通义", "c++", "node@20", "gpt:5", "tool/2", "_x", "-x"}
	hostile := "x\u001b]52;c;ZXZpbA==\u0007y"
	var cfg strings.Builder
	for _, name := range append(append([]string{}, custom...), hostile) {
		key, _ := json.Marshal(name) // a JSON string is a valid TOML basic-string key
		cfg.WriteString("[tools." + string(key) + "]\ncommand = \"echo\"\n\n")
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(cfg.String()), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	for _, name := range custom {
		if session.GetToolDef(name) == nil {
			t.Fatalf("config did not define custom tool %q", name)
		}
	}

	patch := func(tool string) (int, bool) {
		srv := NewServer(Config{ListenAddr: "127.0.0.1:0", WebMutations: true})
		srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}
		called := false
		srv.mutator = &fakeMutator{
			updateSessionFn: func(string, map[string]string) ([]string, bool, error) {
				called = true
				return []string{"tool"}, false, nil
			},
		}
		b, _ := json.Marshal(map[string]string{"tool": tool})
		req := newLocalRequest(http.MethodPatch, "/api/sessions/sess-1", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		return rr.Code, called
	}

	for _, tool := range append(append([]string{}, custom...), "claude", "shell", "my-agy") {
		called := false
		srv := newCreateTestServer(&called)
		rr := postCreate(t, srv, map[string]any{"title": "t", "tool": tool, "projectPath": "/tmp"})
		if rr.Code != http.StatusCreated || !called {
			t.Errorf("create tool %q: status %d called=%v: %s", tool, rr.Code, called, rr.Body.String())
		}
		if code, called := patch(tool); code != http.StatusOK || !called {
			t.Errorf("patch tool %q: status %d called=%v", tool, code, called)
		}
	}
	for _, tool := range []string{hostile, "not configured", "c#", "x\u202ey"} {
		called := false
		srv := newCreateTestServer(&called)
		rr := postCreate(t, srv, map[string]any{"title": "t", "tool": tool, "projectPath": "/tmp"})
		if rr.Code != http.StatusBadRequest || called {
			t.Errorf("create tool %q: status %d called=%v", tool, rr.Code, called)
		}
		if code, called := patch(tool); code != http.StatusBadRequest || called {
			t.Errorf("patch tool %q: status %d called=%v", tool, code, called)
		}
	}
}
