package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/BurntSushi/toml"
)

func TestPreAcceptCodexWorkspaceTrust_SeedsHostConfig(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	// An install from before the FX-8 safe defaults (auto_trust_folders on);
	// the new-install side is in folder_trust_policy_test.go.
	defer SetInstallKindForTest(InstallKindExisting)()
	codexHome := filepath.Join(tmpHome, ".codex")
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatalf("mkdir codex home: %v", err)
	}
	projectDir := filepath.Join(tmpHome, "my-repo")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	inst := NewInstance("codex-trust", projectDir)
	inst.Tool = "codex"
	inst.Command = "codex"

	inst.preAcceptCodexWorkspaceTrust()

	configPath := GetCodexConfigPath(codexHome)
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read %s: %v", configPath, err)
	}
	cfg := map[string]any{}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	projects, ok := cfg["projects"].(map[string]any)
	if !ok {
		t.Fatalf("projects key missing or wrong type: %T", cfg["projects"])
	}
	absProject, err := filepath.Abs(projectDir)
	if err != nil {
		t.Fatalf("abs project: %v", err)
	}
	entry, ok := projects[absProject].(map[string]any)
	if !ok {
		t.Fatalf("no trust entry for project dir %q in %s", absProject, configPath)
	}
	if entry["trust_level"] != codexTrustLevelTrusted {
		t.Fatalf("trust_level = %v, want %s", entry["trust_level"], codexTrustLevelTrusted)
	}
}

func TestPreAcceptCodexWorkspaceTrust_SkipsSandbox(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	projectDir := filepath.Join(tmpHome, "sandbox-repo")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	inst := NewInstance("codex-sandbox", projectDir)
	inst.Tool = "codex"
	inst.Command = "codex"
	inst.Sandbox = &SandboxConfig{Enabled: true, Image: "example/sandbox:latest"}

	inst.preAcceptCodexWorkspaceTrust()

	configPath := GetCodexConfigPath(filepath.Join(tmpHome, ".codex"))
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("sandbox preAccept should not write host config, stat err=%v", err)
	}
}

// The fake codex copies the config it starts with: a session started with a
// message, or restarted before it ever ran, must find its folder trusted, as
// Start does. A folder Start would not trust must not become trusted this way.
func TestCodexTrustSeededBeforeSpawn(t *testing.T) {
	starts := map[string]func(*Instance) error{
		"start":              func(i *Instance) error { return i.Start() },
		"start with message": func(i *Instance) error { return i.StartWithMessage("inspect the repository") },
		"restart":            func(i *Instance) error { return i.Restart() },
	}
	for name, tc := range map[string]struct {
		install string
		marked  string // trust level the user's Codex config already has
		want    string
	}{
		"allowed folder":     {InstallKindExisting, "", codexTrustLevelTrusted},
		"folder not allowed": {InstallKindNew, "", ""},
		"marked untrusted":   {InstallKindExisting, "untrusted", "untrusted"},
	} {
		for how, start := range starts {
			t.Run(name+"/"+how, func(t *testing.T) {
				defer SetInstallKindForTest(tc.install)()
				if got := codexTrustAtSpawn(t, tc.marked, start); got != tc.want {
					t.Fatalf("trust_level at spawn = %q, want %q", got, tc.want)
				}
			})
		}
	}
}

func codexTrustAtSpawn(t *testing.T, marked string, start func(*Instance) error) string {
	t.Helper()
	skipIfNoTmuxBinary(t)
	home := withIsolatedHomeAndConfig(t, "")
	project := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	config := "model = \"gpt-test\"\n"
	if marked != "" {
		config += "[projects.\"" + project + "\"]\ntrust_level = \"" + marked + "\"\n"
	}
	writeTestFile(t, GetCodexConfigPath(codexHome), config)
	t.Setenv("CODEX_HOME", codexHome)

	atSpawn := filepath.Join(home, "config-at-spawn.toml")
	fakeCodex := filepath.Join(home, "bin", "codex")
	writeTestFile(t, fakeCodex, "#!/bin/sh\ncp "+shellescape.Quote(GetCodexConfigPath(codexHome))+" "+shellescape.Quote(atSpawn)+"\nexec sleep 60\n")
	if err := os.Chmod(fakeCodex, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Codex.Command = fakeCodex
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}

	title := uniqueShellTestTitle("CodexTrustAtSpawn")
	inst := NewInstanceWithTool(title, project, "codex")
	inst.Command = "codex"
	t.Cleanup(codexDetections.Wait)
	t.Cleanup(func() { stopShellTestInstance(t, inst, title) })
	if err := start(inst); err != nil {
		t.Fatal(err)
	}

	var got struct {
		Projects map[string]struct {
			TrustLevel string `toml:"trust_level"`
		} `toml:"projects"`
	}
	if err := toml.Unmarshal([]byte(waitForFileContent(t, atSpawn, 10*time.Second)), &got); err != nil {
		t.Fatal(err)
	}
	return got.Projects[project].TrustLevel
}

func TestPreAcceptCodexWorkspaceTrust_LeavesConfigAlone(t *testing.T) {
	const untrusted = "[projects.\"/work/repo\"]\ntrust_level = \"untrusted\"\n"
	for name, tc := range map[string]struct{ config, sshHost string }{
		"folder marked untrusted": {config: untrusted},
		"SSH session":             {config: "model = \"gpt-test\"\n", sshHost: "build.example"},
	} {
		t.Run(name, func(t *testing.T) {
			home := withIsolatedHomeAndConfig(t, "")
			defer SetInstallKindForTest(InstallKindExisting)()
			t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
			path := GetCodexConfigPath(filepath.Join(home, ".codex"))
			writeTestFile(t, path, tc.config)
			inst := NewInstanceWithTool("trust", "/work/repo", "codex")
			inst.SSHHost = tc.sshHost
			inst.preAcceptCodexWorkspaceTrust()
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.config {
				t.Fatalf("config changed to:\n%s", got)
			}
		})
	}
}
