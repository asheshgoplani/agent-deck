package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// Regression for #202: `session show --json` for a Claude session (conductors
// are Claude sessions) put the MCPInfo.Local method value, a func, into the
// JSON map. json.Marshal refused it ("unsupported type: func() []string"), so
// the command failed instead of printing the session whenever its project had
// MCPs. The whole command is run through the real binary so the wiring in the
// show handler is covered, not just a helper.
func TestRegression_Issue202_SessionShowJSONWithMCPs(t *testing.T) {
	cases := []struct {
		name      string
		localMCPs []string
	}{
		{"one_local_mcp", []string{"probe-local"}},
		{"several_local_mcps", []string{"alpha", "beta", "gamma"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			project := filepath.Join(home, "proj")
			if err := os.MkdirAll(project, 0o755); err != nil {
				t.Fatal(err)
			}
			servers := map[string]any{}
			for _, n := range tc.localMCPs {
				servers[n] = map[string]any{"command": "echo"}
			}
			cfg, _ := json.Marshal(map[string]any{"mcpServers": servers})
			if err := os.WriteFile(filepath.Join(project, ".mcp.json"), cfg, 0o644); err != nil {
				t.Fatal(err)
			}

			if _, stderr, code := runAgentDeck(t, home, "add", project, "-t", "mcp-probe", "-c", "claude", "--no-parent"); code != 0 {
				t.Fatalf("add exit %d: %s", code, stderr)
			}

			stdout, stderr, code := runAgentDeck(t, home, "session", "show", "--json", "mcp-probe")
			if code != 0 {
				t.Fatalf("session show --json exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			var got struct {
				Tool string `json:"tool"`
				MCPs *struct {
					Local []string `json:"local"`
				} `json:"mcps"`
			}
			if err := json.Unmarshal([]byte(stdout), &got); err != nil {
				t.Fatalf("session show --json is not a JSON object: %v\n%s\nstderr: %s", err, stdout, stderr)
			}
			if got.MCPs == nil {
				t.Fatalf("session show --json has no mcps for a project with .mcp.json:\n%s", stdout)
			}
			want := append([]string(nil), tc.localMCPs...)
			sort.Strings(want)
			local := append([]string(nil), got.MCPs.Local...)
			sort.Strings(local)
			if !reflect.DeepEqual(local, want) {
				t.Errorf("mcps.local = %q, want %q", local, want)
			}
		})
	}
}
