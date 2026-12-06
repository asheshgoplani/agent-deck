package session

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// Issue #3457: OpenCode was added to the MCP write paths, but the session read
// path (Instance.GetMCPInfo) returned nil for it. `mcp attached` then showed
// nothing, and `mcp attach --global` built its new list from that empty read,
// so the merge dropped every catalog server already attached globally.

func setupIssue3457OpenCode(t *testing.T) (globalPath, proj string) {
	t.Helper()
	tmp := t.TempDir()
	globalDir := filepath.Join(tmp, "config", "opencode")
	proj = filepath.Join(tmp, "proj")
	for _, d := range []string{globalDir, proj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	opencodeMCPConfigDirOverride = globalDir
	t.Cleanup(func() { opencodeMCPConfigDirOverride = "" })
	cfg := &UserConfig{MCPs: map[string]MCPDef{
		"mempalace": {Command: "mempalace", Args: []string{"serve"}},
		"figma":     {URL: "https://figma.invalid/mcp", Transport: "http"},
		"notion":    {Command: "notion-mcp"},
	}}
	t.Cleanup(resetUserConfigCache(t, cfg))

	globalPath = filepath.Join(globalDir, "opencode.json")
	writeFile3457(t, globalPath, `{"mcp":{"servers":{"mempalace":{"type":"local","command":["mempalace","serve"]}}}}`)
	writeFile3457(t, filepath.Join(proj, "opencode.json"), `{"mcp":{"notion":{"type":"local","command":["notion-mcp"]},"gmail":{"type":"remote","url":"https://gmail.invalid"}}}`)
	t.Cleanup(func() {
		ClearOpenCodeMCPCache(proj)
		ClearAllOpenCodeMCPInfoCache()
	})
	ClearOpenCodeMCPCache(proj)
	return globalPath, proj
}

func writeFile3457(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestIssue3457_InstanceGetMCPInfo_OpenCodeReadsOpenCodeJSON(t *testing.T) {
	_, proj := setupIssue3457OpenCode(t)
	for _, tool := range []string{"opencode", "opencode2"} {
		t.Run(tool, func(t *testing.T) {
			inst := &Instance{Tool: tool, ProjectPath: proj}
			info := inst.GetMCPInfo()
			if info == nil {
				t.Fatalf("GetMCPInfo() = nil for %s; mcp attached shows nothing", tool)
			}
			if !reflect.DeepEqual(info.Global, []string{"mempalace"}) {
				t.Fatalf("Global = %v, want [mempalace] from ~/.config/opencode/opencode.json", info.Global)
			}
			local := info.Local()
			sort.Strings(local)
			if !reflect.DeepEqual(local, []string{"gmail", "notion"}) {
				t.Fatalf("Local = %v, want [gmail notion] from <project>/opencode.json", local)
			}
		})
	}
}

// The CLI global attach path: newGlobal = GetMCPInfo().Global + name.
func TestIssue3457_GlobalAttachKeepsAttachedCatalogServers(t *testing.T) {
	globalPath, proj := setupIssue3457OpenCode(t)
	inst := &Instance{Tool: "opencode", ProjectPath: proj}
	info := inst.GetMCPInfo()
	if info == nil {
		info = &MCPInfo{}
	}
	newGlobal := append(append([]string{}, info.Global...), "figma")
	if err := WriteGlobalMCPConfigForTool(inst.Tool, newGlobal); err != nil {
		t.Fatal(err)
	}
	_, mcp := readOpenCodeMCPMap(t, globalPath)
	servers, _ := mcp["servers"].(map[string]any)
	var got []string
	for name := range servers {
		got = append(got, name)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"figma", "mempalace"}) {
		t.Fatalf("mcp.servers after global attach = %v, want [figma mempalace]", got)
	}
}

// The CLI global detach path reads the same list: a catalog server attached
// globally must be found so it can be detached.
func TestIssue3457_GlobalDetachFindsAttachedCatalogServer(t *testing.T) {
	_, proj := setupIssue3457OpenCode(t)
	inst := &Instance{Tool: "opencode", ProjectPath: proj}
	info := inst.GetMCPInfo()
	if info == nil || !containsString3457(info.Global, "mempalace") {
		t.Fatalf("global list %v does not contain mempalace; detach --global would say it is not attached", info)
	}
}

// Every tool the MCP manager accepts must have a session read path, or the
// CLI/TUI read-modify-write starts from an empty list (the #3457 class).
func TestIssue3457_EveryMCPManagerToolHasMCPInfoReader(t *testing.T) {
	_, proj := setupIssue3457OpenCode(t)
	for _, tool := range []string{"claude", "codex", "gemini", "cursor", "opencode", "opencode2"} {
		if !ToolSupportsMCPManager(tool) {
			t.Fatalf("precondition: %s should support the MCP manager", tool)
		}
		inst := &Instance{Tool: tool, ProjectPath: proj}
		if inst.GetMCPInfo() == nil {
			t.Errorf("%s: ToolSupportsMCPManager is true but GetMCPInfo() is nil", tool)
		}
	}
}

func TestIssue3457_CaptureLoadedMCPs_OpenCode(t *testing.T) {
	_, proj := setupIssue3457OpenCode(t)
	inst := &Instance{Tool: "opencode", ProjectPath: proj}
	inst.CaptureLoadedMCPs()
	got := append([]string{}, inst.LoadedMCPNames...)
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"gmail", "mempalace", "notion"}) {
		t.Fatalf("LoadedMCPNames = %v, want [gmail mempalace notion]", got)
	}
}

func containsString3457(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
