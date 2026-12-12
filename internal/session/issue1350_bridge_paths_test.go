package session

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Regression for #1350: the conductor bridge hardcoded ~/.agent-deck, so on an
// XDG install the Go side wrote conductors/config under XDG while the bridge
// looked in the legacy dir and routing died. This executes the shipped
// bridge's path-resolution region in python3 and requires it to agree with the
// Go side (ConductorDir / GetUserConfigPath) in every XDG/legacy layout.
func TestRegression_Issue1350_BridgePathsAgreeWithGoResolver(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	const startMarker = "# --- issue #1350: XDG path resolution"
	const endMarker = "# --- end issue #1350 resolver ---"
	start := strings.Index(conductorBridgePy, startMarker)
	end := strings.Index(conductorBridgePy, endMarker)
	if start < 0 || end < start {
		t.Fatal("resolver region not found in embedded bridge")
	}
	region := conductorBridgePy[start : end+len(endMarker)]
	script := "import os, json\nfrom pathlib import Path\n" + region +
		"\nprint(json.dumps({'conductor': str(CONDUCTOR_DIR), 'config': str(CONFIG_PATH)}))\n"
	scriptPath := filepath.Join(t.TempDir(), "resolver.py")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}

	mk := func(t *testing.T, paths ...string) {
		t.Helper()
		for _, p := range paths {
			if filepath.Ext(p) == ".toml" {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("# cfg\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}

	tests := []struct {
		name  string
		setup func(t *testing.T, home string) (xdgData, xdgConfig string)
	}{
		{"fresh install with explicit XDG dirs", func(t *testing.T, home string) (string, string) {
			return filepath.Join(home, "xd"), filepath.Join(home, "xc")
		}},
		{"fresh install with default XDG dirs", func(t *testing.T, home string) (string, string) { return "", "" }},
		{"relative XDG values are ignored", func(t *testing.T, home string) (string, string) { return "rel/data", "rel/config" }},
		{"legacy-only install keeps legacy", func(t *testing.T, home string) (string, string) {
			mk(t, filepath.Join(home, ".agent-deck", "conductor"), filepath.Join(home, ".agent-deck", "config.toml"))
			return filepath.Join(home, "xd"), filepath.Join(home, "xc")
		}},
		{"XDG wins when both exist", func(t *testing.T, home string) (string, string) {
			xd, xc := filepath.Join(home, "xd"), filepath.Join(home, "xc")
			mk(t, filepath.Join(home, ".agent-deck", "conductor"), filepath.Join(home, ".agent-deck", "config.toml"),
				filepath.Join(xd, "agent-deck", "conductor"), filepath.Join(xc, "agent-deck", "config.toml"))
			return xd, xc
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			xd, xc := tc.setup(t, home)
			t.Setenv("HOME", home)
			t.Setenv("XDG_DATA_HOME", xd)
			t.Setenv("XDG_CONFIG_HOME", xc)
			t.Setenv("AGENT_DECK_CONDUCTOR_DIR", "")
			ClearUserConfigCache()
			t.Cleanup(ClearUserConfigCache)

			wantConductor, err := ConductorDir()
			if err != nil {
				t.Fatal(err)
			}
			wantConfig, err := GetUserConfigPath()
			if err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command(py, scriptPath)
			cmd.Env = []string{"HOME=" + home, "XDG_DATA_HOME=" + xd, "XDG_CONFIG_HOME=" + xc, "PATH=" + os.Getenv("PATH")}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("python: %v\n%s", err, out)
			}
			var got struct{ Conductor, Config string }
			if err := json.Unmarshal(out, &struct {
				C *string `json:"conductor"`
				F *string `json:"config"`
			}{&got.Conductor, &got.Config}); err != nil {
				t.Fatalf("bad output %q: %v", out, err)
			}
			if got.Conductor != wantConductor {
				t.Errorf("bridge CONDUCTOR_DIR = %q, Go ConductorDir = %q", got.Conductor, wantConductor)
			}
			if got.Config != wantConfig {
				t.Errorf("bridge CONFIG_PATH = %q, Go GetUserConfigPath = %q", got.Config, wantConfig)
			}
		})
	}
}
