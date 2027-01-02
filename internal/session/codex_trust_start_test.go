package session

import (
	"os"
	"os/exec"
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
// Start does. A folder Start would not trust must not become trusted this way,
// and a level Codex takes from the repository must stay the one that counts.
func TestCodexTrustSeededBeforeSpawn(t *testing.T) {
	starts := map[string]func(*Instance) error{
		"start":              func(i *Instance) error { return i.Start() },
		"start with message": func(i *Instance) error { return i.StartWithMessage("inspect the repository") },
		"restart":            func(i *Instance) error { return i.Restart() },
	}
	folder := func(t *testing.T) (string, string) { dir := t.TempDir(); return dir, dir }
	for name, tc := range map[string]struct {
		install string
		folders func(*testing.T) (project, marked string)
		level   string // trust level the user's Codex config has for marked
		want    string // trust level of project at spawn
	}{
		"allowed folder":             {InstallKindExisting, folder, "", codexTrustLevelTrusted},
		"folder not allowed":         {InstallKindNew, folder, "", ""},
		"marked untrusted":           {InstallKindExisting, folder, "untrusted", "untrusted"},
		"subfolder, untrusted root":  {InstallKindExisting, codexTrustSubfolder, "untrusted", ""},
		"linked worktree, untrusted": {InstallKindExisting, codexTrustWorktree, "untrusted", ""},
	} {
		for how, start := range starts {
			t.Run(name+"/"+how, func(t *testing.T) {
				defer SetInstallKindForTest(tc.install)()
				project, marked := tc.folders(t)
				if got := codexTrustAtSpawn(t, project, marked, tc.level, start); got != tc.want {
					t.Fatalf("trust_level at spawn = %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// codexTrustSubfolder returns a subfolder of a repository, and its root.
func codexTrustSubfolder(t *testing.T) (project, root string) {
	root = codexTrustRepo(t)
	project = filepath.Join(root, "pkg", "api")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	return project, root
}

// codexTrustWorktree returns a linked worktree, and its main repository's root.
func codexTrustWorktree(t *testing.T) (project, root string) {
	root = codexTrustRepo(t)
	project = filepath.Join(t.TempDir(), "linked")
	runCodexTrustGit(t, root, "worktree", "add", "-q", "-b", "linked", project)
	return project, root
}

func codexTrustRepo(t *testing.T) string {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runCodexTrustGit(t, root, "init", "-q")
	runCodexTrustGit(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first")
	return root
}

func runCodexTrustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func codexTrustAtSpawn(t *testing.T, project, marked, level string, start func(*Instance) error) string {
	t.Helper()
	skipIfNoTmuxBinary(t)
	home := withIsolatedHomeAndConfig(t, "")
	codexHome := filepath.Join(home, ".codex")
	config := "model = \"gpt-test\"\n"
	if level != "" {
		config += "[projects.\"" + marked + "\"]\ntrust_level = \"" + level + "\"\n"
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

func TestCodexConfigWithTrust_KeepsTheFile(t *testing.T) {
	const added = "trust_level = \"trusted\"\n"
	for name, tc := range map[string]struct{ dir, config, want string }{
		"empty file": {"/work/repo", "", "[projects.\"/work/repo\"]\n" + added},
		"comments and key order": {
			"/work/repo",
			"# mine\nsandbox_mode = \"read-only\" # keep\nmodel = \"gpt-test\"\n\n[projects.\"/other\"]\ntrust_level = \"untrusted\"",
			"# mine\nsandbox_mode = \"read-only\" # keep\nmodel = \"gpt-test\"\n\n[projects.\"/other\"]\ntrust_level = \"untrusted\"\n\n[projects.\"/work/repo\"]\n" + added,
		},
		"table without a level": {
			"/work/repo",
			"[projects.\"/work/repo\"] # mine\nnote = 1\n\n[tui]\ntheme = \"dark\"\n",
			"[projects.\"/work/repo\"] # mine\n" + added + "note = 1\n\n[tui]\ntheme = \"dark\"\n",
		},
		"literal key": {
			"/work/repo",
			"[projects.'/work/repo']\nnote = 1\n",
			"[projects.'/work/repo']\n" + added + "note = 1\n",
		},
		"projects in another table and in a string": {
			"/work/repo",
			"text = \"\"\"\nprojects = many\n\"\"\"\n[projects.\"/other\"]\ntrust_level = \"trusted\"\n[mcp_servers.x.env]\nprojects = \"a\"\n",
			"text = \"\"\"\nprojects = many\n\"\"\"\n[projects.\"/other\"]\ntrust_level = \"trusted\"\n[mcp_servers.x.env]\nprojects = \"a\"\n\n[projects.\"/work/repo\"]\n" + added,
		},
		"CRLF table without a level": {
			"/work/repo",
			"[projects.\"/work/repo\"]\r\nnote = 1\r\n",
			"[projects.\"/work/repo\"]\r\n" + added + "note = 1\r\n",
		},
		"path to escape": {
			"/work/a\"b\\c\u00e9\x01",
			"",
			"[projects.\"/work/a\\\"b\\\\c\u00e9\\u0001\"]\n" + added,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := codexConfigWithTrust([]byte(tc.config), tc.dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("config =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

func TestCodexConfigWithTrust_RefusesOtherLayouts(t *testing.T) {
	for name, config := range map[string]string{
		"inline projects":             "projects = { \"/other\" = { trust_level = \"trusted\" } }\n",
		"empty inline projects":       "projects = {}\n",
		"inline projects after a BOM": "\ufeffprojects = {}\n",
		"inline folder":               "[projects]\n\"/work/repo\" = { note = 1 }\n",
		"dotted folder":               "projects.\"/work/repo\".note = 1\n",
		"dotted inline folder":        "projects.\"/work/repo\" = { note = 1 }\n",
		"folder in projects":          "[projects]\n\"/work/repo\".note = 1\n",
		"header in a string":          "text = \"\"\"\n[projects.\"/work/repo\"]\n\"\"\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := codexConfigWithTrust([]byte(config), "/work/repo", nil); err == nil {
				t.Fatalf("config written:\n%s", got)
			}
		})
	}
}

// A level on any folder Codex looks at is the user's answer for the session
// folder too. Without one, only the session folder is trusted.
func TestPreAcceptCodexTrust_LevelFromRepository(t *testing.T) {
	for name, folders := range map[string]func(*testing.T) (string, string){
		"subfolder":       codexTrustSubfolder,
		"linked worktree": codexTrustWorktree,
		"worktree of a bare .git": func(t *testing.T) (string, string) {
			return codexTrustBareWorktree(t, ".git")
		},
		"worktree of a bare repository beside .git": func(t *testing.T) (string, string) {
			return codexTrustBareWorktree(t, "repo.git")
		},
		"symlink to folder": func(t *testing.T) (string, string) {
			target := codexTrustRepo(t)
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			return link, target
		},
	} {
		for _, level := range []string{"trusted", "untrusted", ""} {
			t.Run(name+"/level="+level, func(t *testing.T) {
				project, marked := folders(t)
				path := filepath.Join(t.TempDir(), "config.toml")
				config := "[projects.\"" + marked + "\"]\nnote = 1\n"
				want := config + "\n[projects.\"" + project + "\"]\ntrust_level = \"trusted\"\n"
				if level != "" {
					config += "trust_level = \"" + level + "\"\n"
					want = config
				}
				writeTestFile(t, path, config)
				if err := PreAcceptCodexTrust(path, project); err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != want {
					t.Fatalf("config =\n%s\nwant\n%s", got, want)
				}
			})
		}
	}
}

// codexTrustBareWorktree returns a worktree of the bare repository root/bare,
// and root.
func codexTrustBareWorktree(t *testing.T, bare string) (project, root string) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(root, bare)
	runCodexTrustGit(t, root, "clone", "-q", "--bare", codexTrustRepo(t), gitDir)
	if bare != ".git" {
		writeTestFile(t, filepath.Join(root, ".git"), "gitdir: ./"+bare+"\n")
	}
	project = filepath.Join(root, "feature")
	runCodexTrustGit(t, gitDir, "worktree", "add", "-q", "-b", "feature", project)
	return project, root
}

func TestPreAcceptCodexTrust_ProjectRootMarkers(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(root, "module")
	project := filepath.Join(module, "pkg")
	writeTestFile(t, filepath.Join(module, "go.mod"), "module m\n")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0o755); err != nil { // no HEAD: not a repository
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		config  string
		written bool
	}{
		"default markers":    {"", true},
		"configured markers": {"project_root_markers = [\"go.mod\"]\n", false},
		"no markers":         {"project_root_markers = []\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			config := tc.config + "[projects.\"" + module + "\"]\ntrust_level = \"untrusted\"\n"
			writeTestFile(t, path, config)
			if err := PreAcceptCodexTrust(path, project); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if written := string(got) != config; written != tc.written {
				t.Fatalf("written = %v, want %v; config:\n%s", written, tc.written, got)
			}
		})
	}
}

// Codex loads the project config of a linked worktree whose main repository is
// trusted, so the instructions in it must not be replaced by the user's.
func TestCodexEffectiveDeveloperInstructions_LinkedWorktree(t *testing.T) {
	project, root := codexTrustWorktree(t)
	writeTestFile(t, filepath.Join(project, ".codex", "config.toml"), "developer_instructions = \"PROJECT\"\n")
	rule := func(dir, level string) string {
		return "[projects.\"" + dir + "\"]\ntrust_level = \"" + level + "\"\n"
	}
	for name, tc := range map[string]struct{ rules, want string }{
		"main repository trusted":   {rule(root, "trusted"), "PROJECT"},
		"main repository untrusted": {rule(root, "untrusted"), "USER"},
		"worktree untrusted":        {rule(root, "trusted") + rule(project, "untrusted"), "USER"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			writeTestFile(t, filepath.Join(home, "config.toml"), "developer_instructions = \"USER\"\n"+tc.rules)
			if got, _ := codexEffectiveDeveloperInstructions(home, project); got != tc.want {
				t.Fatalf("instructions = %q, want %q", got, tc.want)
			}
		})
	}
}

// A project outside any repository has no main repository. The folder agent-deck
// runs in must not stand in for it.
func TestCodexEffectiveDeveloperInstructions_IgnoresWorkingDirectory(t *testing.T) {
	project, cwd, home := t.TempDir(), t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(project, ".codex", "config.toml"), "developer_instructions = \"PROJECT\"\n")
	writeTestFile(t, filepath.Join(home, "config.toml"),
		"developer_instructions = \"USER\"\n[projects.\""+realPathOrSelf(cwd)+"\"]\ntrust_level = \"trusted\"\n")
	t.Chdir(cwd)
	if got, _ := codexEffectiveDeveloperInstructions(home, project); got != "USER" {
		t.Fatalf("instructions = %q, want %q", got, "USER")
	}
}

// Codex takes no trust from the main repository for a copy of a worktree.
func TestPreAcceptCodexTrust_CopiedWorktree(t *testing.T) {
	linked, root := codexTrustWorktree(t)
	project := realPathOrSelf(t.TempDir())
	pointer, err := os.ReadFile(filepath.Join(linked, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(project, ".git"), string(pointer))
	path := filepath.Join(t.TempDir(), "config.toml")
	config := "[projects.\"" + root + "\"]\ntrust_level = \"trusted\"\n"
	writeTestFile(t, path, config)
	if err := PreAcceptCodexTrust(path, project); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := config + "\n[projects.\"" + project + "\"]\ntrust_level = \"trusted\"\n"; string(got) != want {
		t.Fatalf("config =\n%s\nwant\n%s", got, want)
	}
}

// Codex looks up the path it was started with before the repository.
func TestCodexEffectiveDeveloperInstructions_TrustedSymlink(t *testing.T) {
	target, root := codexTrustSubfolder(t)
	writeTestFile(t, filepath.Join(target, ".codex", "config.toml"), "developer_instructions = \"PROJECT\"\n")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.toml"), "developer_instructions = \"USER\"\n"+
		"[projects.\""+link+"\"]\ntrust_level = \"trusted\"\n[projects.\""+root+"\"]\ntrust_level = \"untrusted\"\n")
	if got, _ := codexEffectiveDeveloperInstructions(home, link); got != "PROJECT" {
		t.Fatalf("instructions = %q, want %q", got, "PROJECT")
	}
}
