package session_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestKimiHookLifecyclePreservesConfigText(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")
	original := []byte(`# API key lives in env
telemetry = false
default_model = "kimi-code/k3" # keep this model note

[providers."managed:kimi-code"]
api_key = "test-credential-sentinel" # do not reformat
type = "kimi"

[[hooks]]
event = "Notification"
command = "notify-send Kimi" # user hook, not agent-deck

[ui]
theme = "dark"
`)
	if err := os.WriteFile(configPath, original, 0o600); err != nil {
		t.Fatal(err)
	}

	installed, err := session.InjectKimiHooks(dir)
	if err != nil || !installed {
		t.Fatalf("InjectKimiHooks = %v, %v", installed, err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), string(original)) {
		t.Fatalf("install changed existing config text:\n%s", data)
	}

	removed, err := session.RemoveKimiHooks(dir)
	if err != nil || !removed {
		t.Fatalf("RemoveKimiHooks = %v, %v", removed, err)
	}
	data, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(original) {
		t.Fatalf("uninstall did not restore original config bytes:\n got:\n%s\nwant:\n%s", data, original)
	}
}

func TestKimiHookLifecycleRestoresMissingTrailingNewline(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")
	original := []byte(`default_model = "kimi-code/k3"`)
	if err := os.WriteFile(configPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if installed, err := session.InjectKimiHooks(dir); err != nil || !installed {
		t.Fatalf("InjectKimiHooks = %v, %v", installed, err)
	}
	if removed, err := session.RemoveKimiHooks(dir); err != nil || !removed {
		t.Fatalf("RemoveKimiHooks = %v, %v", removed, err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(original) {
		t.Fatalf("uninstall did not restore missing trailing newline: got %q, want %q", data, original)
	}
}

func TestKimiHookUninstallPreservesLineBoundaryWithoutBlankSeparator(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prefix string
	}{
		{name: "comment", prefix: "# my hooks\n"},
		{name: "value", prefix: "answer = 42\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.toml")
			owned := "[[hooks]]\nevent = \"SessionStart\"\ncommand = \"agent-deck hook-handler\"\n"
			original := []byte(tc.prefix + owned + "[mcp]\nenabled = true\n")
			if err := os.WriteFile(configPath, original, 0o600); err != nil {
				t.Fatal(err)
			}

			if removed, err := session.RemoveKimiHooks(dir); err != nil || !removed {
				t.Fatalf("RemoveKimiHooks = %v, %v", removed, err)
			}
			data, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.prefix + "[mcp]\nenabled = true\n"
			if string(data) != want {
				t.Fatalf("uninstall joined adjacent TOML lines: got %q, want %q", data, want)
			}
		})
	}
}

func TestKimiHookUninstallTrailingOwnedRun(t *testing.T) {
	owned := "[[hooks]]\nevent = \"SessionStart\"\ncommand = \"agent-deck hook-handler\"\n"
	for _, tc := range []struct {
		name     string
		original string
		want     string
	}{
		{
			name:     "retained table between hooks",
			original: "# keep\n" + owned + "[mcp]\nenabled = true\n\n" + owned,
			want:     "# keep\n[mcp]\nenabled = true\n",
		},
		{
			name:     "adjacent appended blocks",
			original: "# keep\n\n" + owned + "\n" + owned,
			want:     "# keep\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.toml")
			if err := os.WriteFile(configPath, []byte(tc.original), 0o600); err != nil {
				t.Fatal(err)
			}
			if removed, err := session.RemoveKimiHooks(dir); err != nil || !removed {
				t.Fatalf("RemoveKimiHooks = %v, %v", removed, err)
			}
			data, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tc.want {
				t.Fatalf("uninstall changed retained TOML layout: got %q, want %q", data, tc.want)
			}
		})
	}
}

func TestKimiHookUninstallPreservesBlankLineBeforeUserHook(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")
	original := []byte(`[[hooks]]
event = "SessionStart"
command = "agent-deck hook-handler"

[[hooks]]
event = "Notification"
command = "notify-send Kimi"
`)
	if err := os.WriteFile(configPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if removed, err := session.RemoveKimiHooks(dir); err != nil || !removed {
		t.Fatalf("RemoveKimiHooks = %v, %v", removed, err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n[[hooks]]\nevent = \"Notification\"\ncommand = \"notify-send Kimi\"\n"
	if string(data) != want {
		t.Fatalf("uninstall removed the user hook's preceding blank line:\n got %q\nwant %q", data, want)
	}
}

func TestKimiHookLifecyclePreservesMultilineCommandStrings(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delimiter string
	}{
		{name: "literal", delimiter: "'''"},
		{name: "basic", delimiter: `"""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.toml")
			original := []byte("[[hooks]]\nevent = \"Notification\"\ncommand = " + tc.delimiter + "\nprintf first\n[[hooks]]\n[x]\nprintf last\n" + tc.delimiter + "\n")
			if err := os.WriteFile(configPath, original, 0o600); err != nil {
				t.Fatal(err)
			}
			if installed, err := session.InjectKimiHooks(dir); err != nil || !installed {
				t.Fatalf("InjectKimiHooks = %v, %v", installed, err)
			}
			data, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(data), string(original)) {
				t.Fatalf("install changed multiline user command:\n got %q\nwant prefix %q", data, original)
			}
			if removed, err := session.RemoveKimiHooks(dir); err != nil || !removed {
				t.Fatalf("RemoveKimiHooks = %v, %v", removed, err)
			}
			data, err = os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != string(original) {
				t.Fatalf("uninstall did not restore multiline user command:\n got %q\nwant %q", data, original)
			}
		})
	}
}

func TestKimiHookLifecyclePreservesCRLF(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")
	original := []byte("default_model = \"kimi-code/k3\"\r\n\r\n[[hooks]]\r\nevent = \"Notification\"\r\ncommand = \"notify-send Kimi\"\r\n")
	if err := os.WriteFile(configPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if installed, err := session.InjectKimiHooks(dir); err != nil || !installed {
		t.Fatalf("InjectKimiHooks = %v, %v", installed, err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, original) {
		t.Fatalf("install changed CRLF user content: got %q", data)
	}
	appended := data[len(original):]
	if bareLF := bytes.Contains(bytes.ReplaceAll(appended, []byte("\r\n"), nil), []byte("\n")); bareLF {
		t.Fatalf("managed hooks contain non-CRLF line endings: %q", appended)
	}
	if !bytes.Contains(appended, []byte("\r\n[[hooks]]\r\n")) {
		t.Fatalf("managed hooks do not use CRLF: %q", appended)
	}
	if removed, err := session.RemoveKimiHooks(dir); err != nil || !removed {
		t.Fatalf("RemoveKimiHooks = %v, %v", removed, err)
	}
	data, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, original) {
		t.Fatalf("uninstall did not restore CRLF user content:\n got %q\nwant %q", data, original)
	}
}

func TestKimiHookLifecyclePreservesConfigAndOnlyRemovesOwnedCommands(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")
	original := []byte(`default_model = "kimi-code/k3"
telemetry = false

[providers."managed:kimi-code"]
type = "kimi"
base_url = "https://api.kimi.com/coding/v1"
api_key = "test-credential-sentinel"

[models."kimi-code/k3"]
provider = "managed:kimi-code"
model = "k3"
max_context_size = 1048576
capabilities = ["thinking", "tool_use"]

[[hooks]]
event = "PreToolUse"
command = "/opt/wrap agent-deck hook-handler --debug"
matcher = "Bash"
timeout = 5

[[hooks]]
event = "Notification"
command = "notify-send Kimi"
`)
	if err := os.WriteFile(configPath, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(configPath, 0o644); err != nil {
		t.Fatal(err)
	}

	installed, err := session.InjectKimiHooks(dir)
	if err != nil || !installed {
		t.Fatalf("first install = %v, %v", installed, err)
	}
	installed, err = session.InjectKimiHooks(dir)
	if err != nil || installed {
		t.Fatalf("second install = %v, %v; want idempotent no-op", installed, err)
	}
	if got := len(readKimiHookEntries(t, dir)); got != len(session.KimiHookEventsForInstall())+2 {
		t.Fatalf("idempotent install produced %d entries", got)
	}

	removed, err := session.RemoveKimiHooks(dir)
	if err != nil || !removed {
		t.Fatalf("RemoveKimiHooks = %v, %v", removed, err)
	}
	entries := readKimiHookEntries(t, dir)
	if len(entries) != 2 || entries[0].Command != "/opt/wrap agent-deck hook-handler --debug" || entries[1].Command != "notify-send Kimi" {
		t.Fatalf("uninstall did not preserve exactly the unrelated hooks: %+v", entries)
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := toml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse preserved config: %v", err)
	}
	if cfg["default_model"] != "kimi-code/k3" || cfg["telemetry"] != false {
		t.Errorf("top-level settings changed: %+v", cfg)
	}
	providers, _ := cfg["providers"].(map[string]any)
	provider, _ := providers["managed:kimi-code"].(map[string]any)
	if provider["api_key"] != "test-credential-sentinel" || provider["base_url"] != "https://api.kimi.com/coding/v1" {
		t.Errorf("provider settings changed: %+v", provider)
	}
	models, _ := cfg["models"].(map[string]any)
	model, _ := models["kimi-code/k3"].(map[string]any)
	if model["max_context_size"] != int64(1048576) {
		t.Errorf("model settings changed: %+v", model)
	}
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	// qa3: the 0644 file is narrowed to 0600, never kept world-readable.
	if info.Mode().Perm() != 0o600 {
		t.Errorf("config permissions = %04o, want 0600 (0644 capped)", info.Mode().Perm())
	}
}
