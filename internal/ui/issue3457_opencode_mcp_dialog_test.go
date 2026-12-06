package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3457: the MCP Manager (`m`) on an OpenCode session fell into the
// Claude branch: it showed <project>/.mcp.json as attached and wrote to
// .mcp.json and Claude's global config, neither of which OpenCode reads.

func setupOpenCodeDialog3457(t *testing.T) (home, proj string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	if err := os.MkdirAll(filepath.Join(home, ".agent-deck"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &session.UserConfig{MCPs: map[string]session.MCPDef{
		"mempalace":  {Command: "mempalace"},
		"notion":     {Command: "notion-mcp"},
		"figma":      {Command: "figma-mcp"},
		"claudeonly": {Command: "claude-only"},
	}}
	if err := session.SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()

	proj = filepath.Join(home, "proj")
	globalDir := filepath.Join(home, ".config", "opencode")
	for _, d := range []string{proj, globalDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write3457(t, filepath.Join(globalDir, "opencode.json"), `{"mcp":{"mempalace":{"type":"local","command":["mempalace"]}}}`)
	write3457(t, filepath.Join(proj, "opencode.json"), `{"theme":"dark","mcp":{"notion":{"type":"local","command":["notion-mcp"]}}}`)
	// A Claude .mcp.json in the same project must not be shown as OpenCode's.
	write3457(t, filepath.Join(proj, ".mcp.json"), `{"mcpServers":{"claudeonly":{"command":"claude-only"}}}`)
	session.InvalidateProjectMCPIntegrationsCache(proj)
	session.ClearAllOpenCodeMCPInfoCache()
	t.Cleanup(func() {
		session.InvalidateProjectMCPIntegrationsCache(proj)
		session.ClearAllOpenCodeMCPInfoCache()
	})
	return home, proj
}

func write3457(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func itemNames3457(items []MCPItem) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.Name)
	}
	sort.Strings(out)
	return out
}

func openCodeMCPNames3457(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		MCP map[string]json.RawMessage `json:"mcp"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for name := range root.MCP {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func TestIssue3457_MCPDialog_OpenCodeShowsOpenCodeJSON(t *testing.T) {
	_, proj := setupOpenCodeDialog3457(t)
	d := NewMCPDialog()
	if err := d.Show(proj, "sid", "opencode"); err != nil {
		t.Fatal(err)
	}
	if got := itemNames3457(d.localAttached); !reflect.DeepEqual(got, []string{"notion"}) {
		t.Fatalf("LOCAL attached = %v, want [notion] from <project>/opencode.json", got)
	}
	if got := itemNames3457(d.globalAttached); !reflect.DeepEqual(got, []string{"mempalace"}) {
		t.Fatalf("GLOBAL attached = %v, want [mempalace] from ~/.config/opencode/opencode.json", got)
	}
	// LOCAL <-> GLOBAL only: OpenCode has no Claude USER scope.
	d.scope = MCPScopeGlobal
	_, _ = d.Update(tea.KeyMsg{Type: tea.KeyTab})
	if d.scope != MCPScopeLocal {
		t.Fatalf("Tab from GLOBAL = %v, want LOCAL (no USER scope for OpenCode)", d.scope)
	}
	if view := d.View(); !strings.Contains(view, "opencode.json") {
		t.Fatalf("dialog does not say it writes opencode.json:\n%s", view)
	}
}

func TestIssue3457_MCPDialog_OpenCodeApplyWritesOpenCodeJSON(t *testing.T) {
	home, proj := setupOpenCodeDialog3457(t)
	d := NewMCPDialog()
	if err := d.Show(proj, "sid", "opencode"); err != nil {
		t.Fatal(err)
	}
	d.localAttached = append(d.localAttached, MCPItem{Name: "figma"})
	d.localChanged = true
	d.globalAttached = append(d.globalAttached, MCPItem{Name: "notion"})
	d.globalChanged = true
	if err := d.Apply(); err != nil {
		t.Fatal(err)
	}

	if got := openCodeMCPNames3457(t, filepath.Join(proj, "opencode.json")); !reflect.DeepEqual(got, []string{"figma", "notion"}) {
		t.Fatalf("project opencode.json mcp = %v, want [figma notion]", got)
	}
	globalPath := filepath.Join(home, ".config", "opencode", "opencode.json")
	if got := openCodeMCPNames3457(t, globalPath); !reflect.DeepEqual(got, []string{"mempalace", "notion"}) {
		t.Fatalf("global opencode.json mcp = %v, want [mempalace notion]", got)
	}
	// Nothing outside the two opencode.json files (and the catalog) may
	// gain the attached names: not .mcp.json, not Claude's config wherever
	// CLAUDE_CONFIG_DIR puts it.
	assertOnlyOpenCodeFilesMention3457(t, home, "figma",
		filepath.Join(proj, "opencode.json"))
	assertOnlyOpenCodeFilesMention3457(t, home, "notion",
		filepath.Join(proj, "opencode.json"), globalPath)
}

func assertOnlyOpenCodeFilesMention3457(t *testing.T, home, name string, allowed ...string) {
	t.Helper()
	allowed = append(allowed, filepath.Join(home, ".agent-deck", "config.toml"))
	err := filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		for _, a := range allowed {
			if path == a {
				return nil
			}
		}
		data, readErr := os.ReadFile(path)
		if readErr == nil && strings.Contains(string(data), `"`+name+`"`) {
			t.Errorf("%s was written to %s, which OpenCode does not read", name, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A session whose OpenCode launcher is v2 must keep the native mcp.servers
// format: Apply goes through the session's own writers when Home sets them.
func TestIssue3457_MCPDialog_UsesSessionWriters(t *testing.T) {
	_, proj := setupOpenCodeDialog3457(t)
	d := NewMCPDialog()
	if err := d.Show(proj, "sid", "opencode"); err != nil {
		t.Fatal(err)
	}
	var local, global []string
	d.SetWriters(
		func(names []string) error { local = names; return nil },
		func(names []string) error { global = names; return nil },
	)
	d.localAttached = append(d.localAttached, MCPItem{Name: "figma"})
	d.localChanged = true
	d.globalChanged = true
	if err := d.Apply(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(local, []string{"notion", "figma"}) || !reflect.DeepEqual(global, []string{"mempalace"}) {
		t.Fatalf("session writers got local=%v global=%v", local, global)
	}
}

// Pressing m on an OpenCode v2 session must wire the session's writers so
// Apply keeps the native mcp.servers format.
func TestIssue3457_HomeMKey_OpenCodeV2KeepsNativeFormat(t *testing.T) {
	_, proj := setupOpenCodeDialog3457(t)
	inst := &session.Instance{ID: "oc-v2", Title: "oc", Tool: "opencode", Command: "opencode2", ProjectPath: proj}
	home := newTestHomeWithItems(100, 30, []session.Item{{Type: session.ItemTypeSession, Session: inst}})
	home.cursor = 0
	model, _ := home.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	h := model.(*Home)
	if !h.mcpDialog.IsVisible() {
		t.Fatalf("m did not open the MCP dialog: %v", h.err)
	}
	h.mcpDialog.localAttached = append(h.mcpDialog.localAttached, MCPItem{Name: "figma"})
	h.mcpDialog.localChanged = true
	if err := h.mcpDialog.Apply(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(proj, "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		MCP struct {
			Servers map[string]json.RawMessage `json:"servers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	if _, ok := root.MCP.Servers["figma"]; !ok {
		t.Fatalf("v2 session apply did not write native mcp.servers: %s", data)
	}
}

// The OpenCode preview lists opencode.json MCPs, as Cursor's does.
func TestIssue3457_PreviewShowsOpenCodeMCPs(t *testing.T) {
	_, proj := setupOpenCodeDialog3457(t)
	inst := &session.Instance{ID: "oc-prev", Title: "oc", Tool: "opencode", ProjectPath: proj}
	home := newTestHomeWithItems(120, 40, []session.Item{{Type: session.ItemTypeSession, Session: inst}})
	home.cursor = 0
	out := ansi.Strip(home.renderPreviewPane(120, 40))
	for _, want := range []string{"mempalace (g)", "notion (l)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("OpenCode preview missing %q:\n%s", want, out)
		}
	}
}
