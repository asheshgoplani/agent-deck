package session

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

// isolateConfigHomeXDG redirects XDG_CONFIG_HOME at the test's already-set HOME
// so XDG-aware config writes stay inside the same temp tree as HOME. Package
// TestMain clears XDG by default so ordinary HOME-only tests track HOME; this
// helper is for tests that write config through SaveUserConfig/CreateExampleConfig
// and should make that scope explicit. Call it AFTER setting HOME.
func isolateConfigHomeXDG(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(os.Getenv("HOME"), ".config"))
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
}

func TestDisplaySettings_GetIncludeCwdPrefix(t *testing.T) {
	var d DisplaySettings
	if !d.GetIncludeCwdPrefix() {
		t.Fatal("default GetIncludeCwdPrefix() = false, want true (preserve historical prefix)")
	}

	f := false
	d.IncludeCwdPrefix = &f
	if d.GetIncludeCwdPrefix() {
		t.Fatal("GetIncludeCwdPrefix() with explicit false = true, want false")
	}

	tr := true
	d.IncludeCwdPrefix = &tr
	if !d.GetIncludeCwdPrefix() {
		t.Fatal("GetIncludeCwdPrefix() with explicit true = false, want true")
	}
}

func TestDisplaySettings_IncludeCwdPrefix_TOML(t *testing.T) {
	var cfg UserConfig
	if _, err := toml.Decode("[display]\ninclude_cwd_prefix = false\n", &cfg); err != nil {
		t.Fatalf("toml decode: %v", err)
	}
	if cfg.Display.GetIncludeCwdPrefix() {
		t.Fatal("include_cwd_prefix=false in TOML did not disable the prefix")
	}
}

func TestUserConfig_DefaultPathTOML(t *testing.T) {
	var cfg UserConfig
	if _, err := toml.Decode(`default_path = "~/workspace"`+"\n", &cfg); err != nil {
		t.Fatalf("toml decode: %v", err)
	}
	if got, want := cfg.DefaultPath, "~/workspace"; got != want {
		t.Fatalf("DefaultPath = %q, want %q", got, want)
	}
}

func TestGetCodexCommand_DefaultAndConfig(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	if got := GetCodexCommand(); got != "codex" {
		t.Fatalf("GetCodexCommand() without config = %q, want codex", got)
	}

	cfg := &UserConfig{Codex: CodexSettings{Command: "codex-v2"}}
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	ClearUserConfigCache()

	if got := GetCodexCommand(); got != "codex-v2" {
		t.Fatalf("GetCodexCommand() with config = %q, want codex-v2", got)
	}
}

// TestLoadUserConfig_PicksUpExternalEdits is a regression test for the
// stale-cache bug that caused the innotrade conductor to ignore
// [conductors.<name>.claude].config_dir added to config.toml after the TUI
// process was already running.
//
// Root cause: LoadUserConfig cached UserConfig for process lifetime with no
// invalidation. A long-running TUI (started before the conductor block was
// appended) kept serving the pre-edit snapshot, so every session spawn
// resolved to ~/.claude instead of the per-conductor override.
//
// The fix: track config.toml's mtime in the cache and reload on change.
func TestLoadUserConfig_PicksUpExternalEdits(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()
	defer ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	if err := os.MkdirAll(agentDeckDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	configPath := filepath.Join(agentDeckDir, "config.toml")

	initial := `[conductors.innotrade.claude]
config_dir = "~/.claude-old"
`
	if err := os.WriteFile(configPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial: %v", err)
	}

	// First load populates the cache.
	cfg1, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	if got := cfg1.GetConductorClaudeConfigDir("innotrade"); got != filepath.Join(tempDir, ".claude-old") {
		t.Fatalf("first load: got %q, want %q", got, filepath.Join(tempDir, ".claude-old"))
	}

	// Rewrite config.toml externally (simulates user editing the file while
	// the TUI/web daemon is still running). Advance mtime to ensure the
	// stat-based invalidation can detect the change on filesystems with
	// 1-second mtime resolution.
	edited := `[conductors.innotrade.claude]
config_dir = "~/.claude-work"
`
	if err := os.WriteFile(configPath, []byte(edited), 0o600); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(configPath, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	// Second load — WITHOUT manual ClearUserConfigCache — must see the new
	// value. Stale-cache bug makes this return the old ~/.claude-old.
	cfg2, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	got := cfg2.GetConductorClaudeConfigDir("innotrade")
	want := filepath.Join(tempDir, ".claude-work")
	if got != want {
		t.Fatalf("second load after external edit: got %q, want %q (stale-cache bug — LoadUserConfig must invalidate on mtime change)", got, want)
	}
}

func TestUserConfig_ClaudeConfigDir(t *testing.T) {
	// Create temp config file
	tmpDir := t.TempDir()
	configContent := `
[claude]
config_dir = "~/.claude-work"

[tools.test]
command = "test"
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	// Test parsing
	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if config.Claude.ConfigDir != "~/.claude-work" {
		t.Errorf("Claude.ConfigDir = %s, want ~/.claude-work", config.Claude.ConfigDir)
	}
}

func TestUserConfig_ProfileClaudeConfigDir(t *testing.T) {
	tmpDir := t.TempDir()
	configContent := `
[claude]
config_dir = "~/.claude-global"

[profiles.work.claude]
config_dir = "~/.claude-work"

[profiles.personal.claude]
config_dir = "~/.claude-personal"
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	if _, err := toml.DecodeFile(configPath, &config); err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if got := config.GetProfileClaudeConfigDir("work"); got == "" {
		t.Fatal("GetProfileClaudeConfigDir(work) returned empty string")
	}

	if got, want := config.Profiles["work"].Claude.ConfigDir, "~/.claude-work"; got != want {
		t.Errorf("Profiles[work].Claude.ConfigDir = %q, want %q", got, want)
	}
	if got, want := config.Profiles["personal"].Claude.ConfigDir, "~/.claude-personal"; got != want {
		t.Errorf("Profiles[personal].Claude.ConfigDir = %q, want %q", got, want)
	}
	if got, want := config.Claude.ConfigDir, "~/.claude-global"; got != want {
		t.Errorf("Claude.ConfigDir = %q, want %q", got, want)
	}
}

func TestUserConfig_ProfileCodexConfigDir(t *testing.T) {
	tmpDir := t.TempDir()
	configContent := `
[codex]
config_dir = "~/.codex-global"

[profiles.work.codex]
config_dir = "~/.codex-work"

[profiles.personal.codex]
config_dir = "~/.codex-personal"
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	if _, err := toml.DecodeFile(configPath, &config); err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if got := config.GetProfileCodexConfigDir("work"); got == "" {
		t.Fatal("GetProfileCodexConfigDir(work) returned empty string")
	}

	if got, want := config.Profiles["work"].Codex.ConfigDir, "~/.codex-work"; got != want {
		t.Errorf("Profiles[work].Codex.ConfigDir = %q, want %q", got, want)
	}
	if got, want := config.Profiles["personal"].Codex.ConfigDir, "~/.codex-personal"; got != want {
		t.Errorf("Profiles[personal].Codex.ConfigDir = %q, want %q", got, want)
	}
	if got, want := config.Codex.ConfigDir, "~/.codex-global"; got != want {
		t.Errorf("Codex.ConfigDir = %q, want %q", got, want)
	}
}

func TestUserConfig_ClaudeConfigDirEmpty(t *testing.T) {
	// Test with no Claude section
	tmpDir := t.TempDir()
	configContent := `
[tools.test]
command = "test"
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if config.Claude.ConfigDir != "" {
		t.Errorf("Claude.ConfigDir = %s, want empty string", config.Claude.ConfigDir)
	}
}

func TestIsClaudeCommand(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    bool
	}{
		{name: "plain claude", command: "claude", want: true},
		{name: "absolute path", command: "/opt/homebrew/bin/claude", want: true},
		{name: "with args", command: "claude --continue", want: true},
		{name: "env prefix", command: "ANTHROPIC_BASE_URL=https://example.com claude --continue", want: true},
		{name: "quoted token", command: "'claude' --continue", want: true},
		{name: "env only", command: "ANTHROPIC_BASE_URL=https://example.com", want: false},
		{name: "different tool", command: "codex --model gpt-5", want: false},
		{name: "empty", command: "   ", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := isClaudeCommand(tc.command)
			if got != tc.want {
				t.Fatalf("isClaudeCommand(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}

func TestIsClaudeCompatible_CustomToolCommands(t *testing.T) {
	tmpDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tmpDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	agentDeckDir := filepath.Join(tmpDir, ".agent-deck")
	if err := os.MkdirAll(agentDeckDir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", agentDeckDir, err)
	}

	cfg := &UserConfig{
		Tools: map[string]ToolDef{
			"claude_path": {
				Command: "/opt/homebrew/bin/claude --resume",
			},
			"claude_env": {
				Command: "ANTHROPIC_BASE_URL=https://example.com claude --continue",
			},
			"claude_wrapper": {
				Command:        "claude-wrapper",
				CompatibleWith: "claude",
			},
			"other": {
				Command: "codex --model gpt-5",
			},
		},
	}

	if err := SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	ClearUserConfigCache()

	if !IsClaudeCompatible("claude") {
		t.Fatal("built-in claude should be Claude-compatible")
	}
	if !IsClaudeCompatible("claude_path") {
		t.Fatal("custom tool with Claude path should be Claude-compatible")
	}
	if !IsClaudeCompatible("claude_env") {
		t.Fatal("custom tool with env-prefixed Claude command should be Claude-compatible")
	}
	if !IsClaudeCompatible("claude_wrapper") {
		t.Fatal("custom tool with compatible_with=claude should be Claude-compatible")
	}
	if IsClaudeCompatible("other") {
		t.Fatal("non-Claude custom tool should not be Claude-compatible")
	}
}

func TestIsCodexCompatible_CustomToolCommands(t *testing.T) {
	tmpDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tmpDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	agentDeckDir := filepath.Join(tmpDir, ".agent-deck")
	if err := os.MkdirAll(agentDeckDir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", agentDeckDir, err)
	}

	cfg := &UserConfig{
		Tools: map[string]ToolDef{
			"my_codex_wrapper": {
				Command:        "codex-wrapper",
				CompatibleWith: "codex",
			},
			"my_codex_exact": {
				Command: "CODEX_HOME=/tmp/codex codex --model gpt-5",
			},
			"other": {
				Command: "codex-wrapper",
			},
		},
	}

	if err := SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	ClearUserConfigCache()

	if !IsCodexCompatible("codex") {
		t.Fatal("built-in codex should be Codex-compatible")
	}
	if !IsCodexCompatible("my_codex_wrapper") {
		t.Fatal("custom tool with compatible_with=codex should be Codex-compatible")
	}
	if !IsCodexCompatible("my_codex_exact") {
		t.Fatal("custom tool with env-prefixed exact codex command should be Codex-compatible")
	}
	if IsCodexCompatible("other") {
		t.Fatal("wrapper without compatible_with should not be Codex-compatible")
	}
}

func TestIsDevinCompatible_CustomToolCommands(t *testing.T) {
	tmpDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tmpDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	agentDeckDir := filepath.Join(tmpDir, ".agent-deck")
	if err := os.MkdirAll(agentDeckDir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", agentDeckDir, err)
	}

	cfg := &UserConfig{
		Tools: map[string]ToolDef{
			"my_devin_wrapper": {
				Command:        "devin-wrapper",
				CompatibleWith: "devin",
			},
			"my_devin_exact": {
				Command: "DEVIN_TOKEN=abc devin --profile work",
			},
			"other": {
				Command: "devin-wrapper",
			},
		},
	}

	if err := SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	ClearUserConfigCache()

	if !IsDevinCompatible("devin") {
		t.Fatal("built-in devin should be Devin-compatible")
	}
	if !IsDevinCompatible("my_devin_wrapper") {
		t.Fatal("custom tool with compatible_with=devin should be Devin-compatible")
	}
	if !IsDevinCompatible("my_devin_exact") {
		t.Fatal("custom tool with env-prefixed devin command should be Devin-compatible")
	}
	if IsDevinCompatible("other") {
		t.Fatal("wrapper without compatible_with should not be Devin-compatible")
	}
}

func TestCreateExampleConfigDocumentsCompatibleWith(t *testing.T) {
	tmpDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tmpDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	if err := CreateExampleConfig(); err != nil {
		t.Fatalf("CreateExampleConfig: %v", err)
	}

	// Read back from wherever CreateExampleConfig actually wrote (XDG-aware;
	// hardcoding the legacy ~/.agent-deck path breaks post-#1294 resolution).
	configPath, err := GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", configPath, err)
	}
	config := string(data)

	for _, want := range []string{
		`compatible_with - Built-in compatibility to mirror ("claude" or "codex")`,
		`compatible_with = "codex"`,
	} {
		if !strings.Contains(config, want) {
			t.Fatalf("example config missing %q", want)
		}
	}
}

func TestGlobalSearchConfig(t *testing.T) {
	// Create temp config with global search settings
	tmpDir := t.TempDir()
	configContent := `
[global_search]
enabled = true
tier = "auto"
memory_limit_mb = 150
recent_days = 60
index_rate_limit = 30
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	// Test parsing
	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if !config.GlobalSearch.GetEnabled() {
		t.Error("Expected GlobalSearch.Enabled to be true")
	}
	if config.GlobalSearch.Tier != "auto" {
		t.Errorf("Expected tier 'auto', got %q", config.GlobalSearch.Tier)
	}
	if config.GlobalSearch.MemoryLimitMB != 150 {
		t.Errorf("Expected MemoryLimitMB 150, got %d", config.GlobalSearch.MemoryLimitMB)
	}
	if config.GlobalSearch.RecentDays != 60 {
		t.Errorf("Expected RecentDays 60, got %d", config.GlobalSearch.RecentDays)
	}
	if config.GlobalSearch.IndexRateLimit != 30 {
		t.Errorf("Expected IndexRateLimit 30, got %d", config.GlobalSearch.IndexRateLimit)
	}
}

func TestGlobalSearchConfigDefaults(t *testing.T) {
	// Config without global_search section should parse with zero values
	// (defaults are applied by LoadUserConfig, not parsing)
	tmpDir := t.TempDir()
	configContent := `default_tool = "claude"`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	// When parsing directly without LoadUserConfig, pointer should be nil
	if config.GlobalSearch.Enabled != nil {
		t.Error("GlobalSearch.Enabled should be nil when not specified")
	}
	if config.GlobalSearch.MemoryLimitMB != 0 {
		t.Errorf("Expected default MemoryLimitMB 0 (zero value), got %d", config.GlobalSearch.MemoryLimitMB)
	}
}

func TestGlobalSearchConfigDisabled(t *testing.T) {
	// Test explicitly disabling global search
	tmpDir := t.TempDir()
	configContent := `
[global_search]
enabled = false
tier = "disabled"
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if config.GlobalSearch.GetEnabled() {
		t.Error("Expected GlobalSearch.Enabled to be false")
	}
	if config.GlobalSearch.Tier != "disabled" {
		t.Errorf("Expected tier 'disabled', got %q", config.GlobalSearch.Tier)
	}
}

func TestSaveUserConfig(t *testing.T) {
	// Setup: use temp directory
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	// Create agent-deck directory
	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	// Create config to save
	dangerousModeBool := true
	config := &UserConfig{
		DefaultTool: "claude",
		Claude: ClaudeSettings{
			DangerousMode: &dangerousModeBool,
			ConfigDir:     "~/.claude-work",
		},
		Logs: LogSettings{
			MaxSizeMB: 20,
			MaxLines:  5000,
		},
	}

	// Save it
	err := SaveUserConfig(config)
	if err != nil {
		t.Fatalf("SaveUserConfig failed: %v", err)
	}

	// Clear cache and reload
	ClearUserConfigCache()
	loaded, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig failed: %v", err)
	}

	// Verify values
	if loaded.DefaultTool != "claude" {
		t.Errorf("DefaultTool: got %q, want %q", loaded.DefaultTool, "claude")
	}
	if !loaded.Claude.GetDangerousMode() {
		t.Error("DangerousMode should be true")
	}
	if loaded.Claude.ConfigDir != "~/.claude-work" {
		t.Errorf("ConfigDir: got %q, want %q", loaded.Claude.ConfigDir, "~/.claude-work")
	}
	if loaded.Logs.MaxSizeMB != 20 {
		t.Errorf("MaxSizeMB: got %d, want %d", loaded.Logs.MaxSizeMB, 20)
	}
}

func TestClaudeExtraArgsConfigRoundTrip(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	config := &UserConfig{
		Claude: ClaudeSettings{
			ExtraArgs:       []string{"--agent", "reviewer", "--model", "opus"},
			UseChrome:       true,
			UseTeammateMode: true,
		},
	}
	if err := SaveUserConfig(config); err != nil {
		t.Fatalf("SaveUserConfig failed: %v", err)
	}

	loaded, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig failed: %v", err)
	}
	want := []string{"--agent", "reviewer", "--model", "opus"}
	if len(loaded.Claude.ExtraArgs) != len(want) {
		t.Fatalf("Claude.ExtraArgs = %v, want %v", loaded.Claude.ExtraArgs, want)
	}
	for i := range want {
		if loaded.Claude.ExtraArgs[i] != want[i] {
			t.Fatalf("Claude.ExtraArgs[%d] = %q, want %q", i, loaded.Claude.ExtraArgs[i], want[i])
		}
	}
	if !loaded.Claude.UseChrome {
		t.Fatal("Claude.UseChrome = false, want true")
	}
	if !loaded.Claude.UseTeammateMode {
		t.Fatal("Claude.UseTeammateMode = false, want true")
	}
}

func TestGetTheme_Default(t *testing.T) {
	// Setup: use temp directory with no config
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	theme := GetTheme()
	if theme != "dark" {
		t.Errorf("GetTheme: got %q, want %q", theme, "dark")
	}
}

func TestGetTheme_Light(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	// Create config with light theme
	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)
	config := &UserConfig{Theme: "light"}
	_ = SaveUserConfig(config)
	ClearUserConfigCache()

	theme := GetTheme()
	if theme != "light" {
		t.Errorf("GetTheme: got %q, want %q", theme, "light")
	}
}

func TestThemeColorOverrides(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("HOME", tempDir)
	isolateConfigHomeXDG(t)

	config := &UserConfig{ThemeColors: map[string]map[string]string{
		"dark": {"text": "#f0f0f0"},
	}}
	if err := SaveUserConfig(config); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	ClearUserConfigCache()

	if got := ThemeColorOverrides("dark")["text"]; got != "#f0f0f0" {
		t.Errorf("ThemeColorOverrides(dark)[text] = %q, want #f0f0f0", got)
	}
	if got := ThemeColorOverrides("light"); got != nil {
		t.Errorf("ThemeColorOverrides(light) = %v, want nil", got)
	}
}

func TestResolveTheme_COLORFGBGOverridesOS(t *testing.T) {
	// Setup: explicit "system" theme so ResolveTheme falls through to
	// auto-detection where COLORFGBG should be checked.
	tempDir := t.TempDir()
	t.Setenv("HOME", tempDir)
	isolateConfigHomeXDG(t)

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)
	config := &UserConfig{Theme: "system"}
	_ = SaveUserConfig(config)

	tests := []struct {
		name      string
		colorfgbg string
		want      string
	}{
		{"dark terminal (bg=0)", "15;0", "dark"},
		{"dark terminal (bg=1)", "15;1", "dark"},
		{"light terminal (bg=15)", "0;15", "light"},
		{"light terminal (bg=8)", "0;8", "light"},
		{"three-part dark", "12;7;0", "dark"},
		{"three-part light", "12;7;15", "light"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("COLORFGBG", tt.colorfgbg)
			ClearUserConfigCache()

			got := ResolveTheme()
			if got != tt.want {
				t.Errorf("ResolveTheme() with COLORFGBG=%q: got %q, want %q", tt.colorfgbg, got, tt.want)
			}
		})
	}
}

func TestWorktreeConfig(t *testing.T) {
	// Create temp config with worktree settings
	tmpDir := t.TempDir()
	configContent := `
[worktree]
default_location = "subdirectory"
default_enabled = true
auto_cleanup = false
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	// Test parsing
	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if config.Worktree.DefaultLocation != "subdirectory" {
		t.Errorf("Expected DefaultLocation 'subdirectory', got %q", config.Worktree.DefaultLocation)
	}
	if !config.Worktree.DefaultEnabled {
		t.Error("Expected DefaultEnabled to be true")
	}
	if config.Worktree.AutoCleanup != nil && *config.Worktree.AutoCleanup {
		t.Error("Expected AutoCleanup to be nil or false")
	}
}

func TestWorktreeConfigDefaults(t *testing.T) {
	// Config without worktree section should parse with zero values
	// (defaults are applied by GetWorktreeSettings, not parsing)
	tmpDir := t.TempDir()
	configContent := `default_tool = "claude"`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	// When parsing directly without GetWorktreeSettings, values should be zero
	if config.Worktree.DefaultLocation != "" {
		t.Errorf("Expected empty DefaultLocation (zero value), got %q", config.Worktree.DefaultLocation)
	}
	if config.Worktree.AutoCleanup != nil {
		t.Error("AutoCleanup should be nil when not specified")
	}
}

func TestGetWorktreeSettings(t *testing.T) {
	// Setup: use temp directory with no config
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	settings := GetWorktreeSettings()
	if settings.DefaultLocation != "subdirectory" {
		t.Errorf("GetWorktreeSettings DefaultLocation: got %q, want %q", settings.DefaultLocation, "subdirectory")
	}
	if !settings.GetAutoCleanup() {
		t.Error("GetWorktreeSettings AutoCleanup: should default to true")
	}
}

func TestGetWorktreeSettings_FromConfig(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	// Create config with custom worktree settings
	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)
	autoCleanupFalse := false
	config := &UserConfig{
		Worktree: WorktreeSettings{
			DefaultLocation: "subdirectory",
			DefaultEnabled:  true,
			AutoCleanup:     &autoCleanupFalse,
		},
	}
	_ = SaveUserConfig(config)
	ClearUserConfigCache()

	settings := GetWorktreeSettings()
	if settings.DefaultLocation != "subdirectory" {
		t.Errorf("GetWorktreeSettings DefaultLocation: got %q, want %q", settings.DefaultLocation, "subdirectory")
	}
	if !settings.DefaultEnabled {
		t.Error("GetWorktreeSettings DefaultEnabled: should be true from config")
	}
	if settings.GetAutoCleanup() {
		t.Error("GetWorktreeSettings AutoCleanup: should be false from config")
	}
}

func TestWorktreeSettings_Prefix_Default(t *testing.T) {
	settings := WorktreeSettings{}
	if got := settings.Prefix(); got != "feature/" {
		t.Errorf("Prefix() with nil BranchPrefix: got %q, want %q", got, "feature/")
	}
}

func TestWorktreeSettings_Prefix_Custom(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	settings := WorktreeSettings{BranchPrefix: strPtr("dev/")}
	if got := settings.Prefix(); got != "dev/" {
		t.Errorf("Prefix() with custom BranchPrefix: got %q, want %q", got, "dev/")
	}
}

func TestWorktreeSettings_Prefix_Empty(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	settings := WorktreeSettings{BranchPrefix: strPtr("")}
	if got := settings.Prefix(); got != "" {
		t.Errorf("Prefix() with empty BranchPrefix: got %q, want %q", got, "")
	}
}

func TestGetWorktreeSettings_BranchPrefix(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	// Create config with custom branch_prefix
	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)
	strPtr := func(s string) *string { return &s }
	config := &UserConfig{
		Worktree: WorktreeSettings{
			BranchPrefix: strPtr("custom/"),
		},
	}
	_ = SaveUserConfig(config)
	ClearUserConfigCache()

	settings := GetWorktreeSettings()
	if got := settings.Prefix(); got != "custom/" {
		t.Errorf("GetWorktreeSettings Prefix(): got %q, want %q", got, "custom/")
	}
}

func TestWorktreeSettings_Prefix_ExpandsEnvVars(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	t.Setenv("USER", "testuser")
	settings := WorktreeSettings{BranchPrefix: strPtr("$USER/")}
	if got := settings.Prefix(); got != "testuser/" {
		t.Errorf("Prefix() with $USER: got %q, want %q", got, "testuser/")
	}
}

func TestWorktreeSettings_ApplyBranchPrefix(t *testing.T) {
	strPtr := func(s string) *string { return &s }

	tests := []struct {
		name   string
		prefix *string
		branch string
		want   string
	}{
		{
			name:   "default prefix applied",
			prefix: nil,
			branch: "my-feature",
			want:   "feature/my-feature",
		},
		{
			name:   "custom prefix applied",
			prefix: strPtr("dev/"),
			branch: "my-feature",
			want:   "dev/my-feature",
		},
		{
			name:   "empty prefix means no prefix",
			prefix: strPtr(""),
			branch: "my-feature",
			want:   "my-feature",
		},
		{
			name:   "no double prefix when already present",
			prefix: strPtr("dev/"),
			branch: "dev/my-feature",
			want:   "dev/my-feature",
		},
		{
			name:   "no double prefix with default",
			prefix: nil,
			branch: "feature/my-feature",
			want:   "feature/my-feature",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := WorktreeSettings{BranchPrefix: tt.prefix}
			if got := settings.ApplyBranchPrefix(tt.branch); got != tt.want {
				t.Errorf("ApplyBranchPrefix(%q) = %q, want %q", tt.branch, got, tt.want)
			}
		})
	}
}

func TestWorktreeSettings_ApplyBranchPrefix_ExpandsEnvVars(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	t.Setenv("USER", "dani.fernandez")
	settings := WorktreeSettings{BranchPrefix: strPtr("$USER/")}

	// Applies expanded prefix
	if got := settings.ApplyBranchPrefix("my-feature"); got != "dani.fernandez/my-feature" {
		t.Errorf("ApplyBranchPrefix with $USER: got %q, want %q", got, "dani.fernandez/my-feature")
	}

	// No double prefix when already present (with expanded value)
	if got := settings.ApplyBranchPrefix("dani.fernandez/my-feature"); got != "dani.fernandez/my-feature" {
		t.Errorf("ApplyBranchPrefix already prefixed: got %q, want %q", got, "dani.fernandez/my-feature")
	}
}

// ============================================================================
// Preview Settings Tests
// ============================================================================

func TestPreviewSettings(t *testing.T) {
	// Create temp config
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")

	// Write config with preview settings
	content := `
[preview]
show_output = true
show_analytics = false
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if config.Preview.ShowOutput == nil || !*config.Preview.ShowOutput {
		t.Error("Expected Preview.ShowOutput to be true")
	}
	if config.Preview.ShowAnalytics == nil {
		t.Error("Expected Preview.ShowAnalytics to be set")
	} else if *config.Preview.ShowAnalytics {
		t.Error("Expected Preview.ShowAnalytics to be false")
	}
}

func TestPreviewSettingsDefaults(t *testing.T) {
	cfg := &UserConfig{}

	// Default: output ON, analytics OFF, notes OFF
	if !cfg.GetShowOutput() {
		t.Error("GetShowOutput should default to true")
	}
	if cfg.GetShowAnalytics() {
		t.Error("GetShowAnalytics should default to false")
	}
	if cfg.GetShowNotes() {
		t.Error("GetShowNotes should default to false")
	}
}

func TestPreviewSettingsExplicitTrue(t *testing.T) {
	// Test when analytics is explicitly set to true
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")

	content := `
[preview]
show_output = false
show_analytics = true
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if config.GetShowOutput() {
		t.Error("GetShowOutput should be false")
	}
	if !config.GetShowAnalytics() {
		t.Error("GetShowAnalytics should be true when explicitly set")
	}
}

func TestPreviewSettingsNotSet(t *testing.T) {
	// Test when preview section exists but analytics is not set
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")

	content := `
[preview]
show_output = true
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if !config.GetShowOutput() {
		t.Error("GetShowOutput should be true")
	}
	// When not set, ShowAnalytics should default to false
	if config.GetShowAnalytics() {
		t.Error("GetShowAnalytics should default to false when not set")
	}
	if config.GetShowNotes() {
		t.Error("GetShowNotes should default to false when not set")
	}
}

func TestPreviewSettingsShowNotesExplicitFalse(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")

	content := `
[preview]
show_notes = false
`
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if config.GetShowNotes() {
		t.Error("GetShowNotes should be false when explicitly disabled")
	}
}

func TestPreviewSettingsShowNotesExplicitTrue(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")

	content := `
[preview]
show_notes = true
`
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if !config.GetShowNotes() {
		t.Error("GetShowNotes should be true when explicitly enabled")
	}
}

func TestGetPreviewSettings(t *testing.T) {
	// Setup: use temp directory with no config
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	// With no config, should return defaults (output true, analytics false)
	settings := GetPreviewSettings()
	if !settings.GetShowOutput() {
		t.Error("GetPreviewSettings ShowOutput: should default to true")
	}
	if settings.GetShowAnalytics() {
		t.Error("GetPreviewSettings ShowAnalytics: should default to false")
	}
}

func TestGetPreviewSettings_FromConfig(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	// Create config with custom preview settings
	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	// Write config directly to test explicit false
	configPath := filepath.Join(agentDeckDir, "config.toml")
	content := `
[preview]
show_output = true
show_analytics = false
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetPreviewSettings()
	if !settings.GetShowOutput() {
		t.Error("GetPreviewSettings ShowOutput: should be true from config")
	}
	if settings.GetShowAnalytics() {
		t.Error("GetPreviewSettings ShowAnalytics: should be false from config")
	}
}

func TestPreviewSettingsNotesOutputSplitDefaultsAndClamp(t *testing.T) {
	settings := PreviewSettings{}
	if got := settings.GetNotesOutputSplit(); got != 0.33 {
		t.Fatalf("GetNotesOutputSplit default = %v, want 0.33", got)
	}

	settings.NotesOutputSplit = 0.05
	if got := settings.GetNotesOutputSplit(); got != 0.1 {
		t.Fatalf("GetNotesOutputSplit low clamp = %v, want 0.1", got)
	}

	settings.NotesOutputSplit = 0.95
	if got := settings.GetNotesOutputSplit(); got != 0.9 {
		t.Fatalf("GetNotesOutputSplit high clamp = %v, want 0.9", got)
	}

	settings.NotesOutputSplit = 0.4
	if got := settings.GetNotesOutputSplit(); got != 0.4 {
		t.Fatalf("GetNotesOutputSplit configured = %v, want 0.4", got)
	}
}

// TestInstanceSettingsAllowMultipleDefault is the #1246 regression guard.
// allow_multiple previously defaulted to TRUE, so two agent-deck instances
// could run against one profile and their reviver/restart loops tore down
// each other's live sessions. The safe default is single-instance per
// profile: GetAllowMultiple() must default to FALSE so the primary-election
// gate in main.go engages unless the user explicitly opts in.
func TestInstanceSettingsAllowMultipleDefault(t *testing.T) {
	settings := InstanceSettings{}
	if settings.GetAllowMultiple() {
		t.Fatal("GetAllowMultiple should default to false (single-instance per profile)")
	}
}

// TestInstanceSettingsAllowMultipleExplicit verifies that multi-instance
// remains available as an explicit opt-in (and that explicit false is
// honored), so existing users who rely on multi-pane workflows are not
// silently broken — they only need to set allow_multiple = true.
func TestInstanceSettingsAllowMultipleExplicit(t *testing.T) {
	enabled := true
	settings := InstanceSettings{AllowMultiple: &enabled}
	if !settings.GetAllowMultiple() {
		t.Fatal("GetAllowMultiple should return explicit true (opt-in to multi-instance)")
	}

	disabled := false
	settings.AllowMultiple = &disabled
	if settings.GetAllowMultiple() {
		t.Fatal("GetAllowMultiple should return explicit false")
	}
}

// TestUserConfigParseAllowMultiple verifies that an existing config with an
// explicit allow_multiple = true continues to parse and grant multi-instance,
// so the default flip does not break users who set the flag deliberately.
func TestUserConfigParseAllowMultiple(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")
	content := `
[instances]
allow_multiple = true
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	if _, err := toml.DecodeFile(configPath, &config); err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if !config.Instances.GetAllowMultiple() {
		t.Fatal("instances.allow_multiple = true should parse as true (opt-in preserved)")
	}
}

func TestInstanceSettingsFollowCwdOnAttach(t *testing.T) {
	settings := InstanceSettings{}
	if settings.GetFollowCwdOnAttach() {
		t.Fatal("GetFollowCwdOnAttach should default to false")
	}

	enabled := true
	settings.FollowCwdOnAttach = &enabled
	if !settings.GetFollowCwdOnAttach() {
		t.Fatal("GetFollowCwdOnAttach should return explicit true")
	}
}

func TestUserConfigParseFollowCwdOnAttach(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")
	content := `
[instances]
follow_cwd_on_attach = true
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	if _, err := toml.DecodeFile(configPath, &config); err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if !config.Instances.GetFollowCwdOnAttach() {
		t.Fatal("instances.follow_cwd_on_attach should parse as true")
	}
}

// ============================================================================
// Notifications Settings Tests
// ============================================================================

func TestNotificationsConfig_Defaults(t *testing.T) {
	// Test that default values are applied when section not present
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	// With no config file, GetNotificationsSettings should return defaults
	settings := GetNotificationsSettings()
	if !settings.GetEnabled() {
		t.Error("notifications should be enabled by default")
	}
	if settings.MaxShown != 6 {
		t.Errorf("max_shown should default to 6, got %d", settings.MaxShown)
	}
}

func TestNotificationsConfig_FromTOML(t *testing.T) {
	// Test parsing explicit TOML config
	tmpDir := t.TempDir()
	configContent := `
[notifications]
enabled = true
max_shown = 4
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if !config.Notifications.GetEnabled() {
		t.Error("Expected Notifications.Enabled to be true")
	}
	if config.Notifications.MaxShown != 4 {
		t.Errorf("Expected MaxShown 4, got %d", config.Notifications.MaxShown)
	}
}

func TestGetNotificationsSettings(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	// Create config with custom notification settings
	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	content := `
[notifications]
enabled = true
max_shown = 8
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetNotificationsSettings()
	if !settings.GetEnabled() {
		t.Error("GetNotificationsSettings Enabled: should be true from config")
	}
	if settings.MaxShown != 8 {
		t.Errorf("GetNotificationsSettings MaxShown: got %d, want 8", settings.MaxShown)
	}
}

func TestClaudeSettings_AllowDangerousMode_TOML(t *testing.T) {
	tmpDir := t.TempDir()
	configContent := `
[claude]
dangerous_mode = false
allow_dangerous_mode = true
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	_, err := toml.DecodeFile(configPath, &config)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if config.Claude.GetDangerousMode() {
		t.Error("Expected dangerous_mode false")
	}
	if !config.Claude.AllowDangerousMode {
		t.Error("Expected allow_dangerous_mode true")
	}
}

func TestClaudeSettings_AllowDangerousMode_Default(t *testing.T) {
	var config UserConfig
	if config.Claude.AllowDangerousMode {
		t.Error("allow_dangerous_mode should default to false")
	}
}

func TestGetNotificationsSettings_PartialConfig(t *testing.T) {
	// Test that missing fields get defaults
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	// Config with only enabled set, max_shown should get default
	configPath := filepath.Join(agentDeckDir, "config.toml")
	content := `
[notifications]
enabled = true
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetNotificationsSettings()
	if !settings.GetEnabled() {
		t.Error("GetNotificationsSettings Enabled: should be true")
	}
	if settings.MaxShown != 6 {
		t.Errorf("GetNotificationsSettings MaxShown: should default to 6, got %d", settings.MaxShown)
	}
}

func TestGetNotificationsSettings_ShowAll(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	// Test with show_all = true
	configPath := filepath.Join(agentDeckDir, "config.toml")
	content := `
[notifications]
enabled = true
max_shown = 6
show_all = true
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetNotificationsSettings()
	if !settings.ShowAll {
		t.Error("GetNotificationsSettings ShowAll: should be true from config")
	}

	// Test with show_all = false
	content = `
[notifications]
enabled = true
show_all = false
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings = GetNotificationsSettings()
	if settings.ShowAll {
		t.Error("GetNotificationsSettings ShowAll: should be false from config")
	}

	// Test default (show_all not specified)
	content = `
[notifications]
enabled = true
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings = GetNotificationsSettings()
	if settings.ShowAll {
		t.Error("GetNotificationsSettings ShowAll: should default to false (backward compatible)")
	}
}

func TestGetTmuxSettings_InjectStatusLine_Default(t *testing.T) {
	// Default (no config) should return true
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	// Empty config file
	configPath := filepath.Join(agentDeckDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(""), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTmuxSettings()
	if !settings.GetInjectStatusLine() {
		t.Error("GetInjectStatusLine should default to true when not set")
	}
}

func TestGetTmuxSettings_InjectStatusLine_False(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	configContent := `
[tmux]
inject_status_line = false
`
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTmuxSettings()
	if settings.GetInjectStatusLine() {
		t.Error("GetInjectStatusLine should be false when set to false")
	}
}

func TestGetTmuxSettings_InjectStatusLine_True(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	configContent := `
[tmux]
inject_status_line = true
`
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTmuxSettings()
	if !settings.GetInjectStatusLine() {
		t.Error("GetInjectStatusLine should be true when set to true")
	}
}

func TestGetTerminalSettings_ITermBadge_Default(t *testing.T) {
	// Default (no config) should return false — opt-in. Most users drive
	// the iTerm2 badge from their shell prompt, so silently overwriting it
	// every attach is too presumptuous a default.
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(""), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTerminalSettings()
	if settings.GetITermBadge() {
		t.Error("GetITermBadge should default to false (opt-in) when not set")
	}
}

func TestGetTerminalSettings_ITermBadge_False(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	configContent := `
[terminal]
iterm_badge = false
`
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTerminalSettings()
	if settings.GetITermBadge() {
		t.Error("GetITermBadge should be false when set to false")
	}
}

func TestGetTerminalSettings_ITermBadge_True(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	configContent := `
[terminal]
iterm_badge = true
`
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTerminalSettings()
	if !settings.GetITermBadge() {
		t.Error("GetITermBadge should be true when set to true")
	}
}

func TestGetTmuxSettings_Mouse_Default(t *testing.T) {
	// Default (no config) should return true — preserves pre-#730 behavior
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(""), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTmuxSettings()
	if !settings.GetMouse() {
		t.Error("GetMouse should default to true when not set")
	}
}

func TestGetTmuxSettings_Mouse_False(t *testing.T) {
	// Explicit false disables tmux mouse capture so VS Code Linux terminal
	// can select text natively (issue #730).
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	configContent := `
[tmux]
mouse = false
`
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTmuxSettings()
	if settings.GetMouse() {
		t.Error("GetMouse should be false when set to false")
	}
}

func TestGetTmuxSettings_Mouse_True(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	configContent := `
[tmux]
mouse = true
`
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTmuxSettings()
	if !settings.GetMouse() {
		t.Error("GetMouse should be true when set to true")
	}
}

func TestGetTmuxSettings_LaunchInUserScope_Default(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(""), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	// Phase 2 / Plan 02: LaunchInUserScope migrated from bool to *bool.
	// "Field absent" must decode to nil so GetLaunchInUserScope() can fall
	// back to isSystemdUserScopeAvailable(). The host-aware default value
	// itself is covered by TestPersistence_LinuxDefaultIsUserScope (TEST-03)
	// and TestPersistence_MacOSDefaultIsDirect (TEST-04); this test only
	// pins the decoder contract.
	settings := GetTmuxSettings()
	if settings.LaunchInUserScope != nil {
		t.Errorf("LaunchInUserScope should be nil when not set in config; got non-nil pointing to %v", *settings.LaunchInUserScope)
	}
}

func TestGetTmuxSettings_LaunchInUserScope_True(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	configPath := filepath.Join(agentDeckDir, "config.toml")
	configContent := `
[tmux]
launch_in_user_scope = true
`
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}
	ClearUserConfigCache()

	settings := GetTmuxSettings()
	if !settings.GetLaunchInUserScope() {
		t.Error("GetLaunchInUserScope should be true when set to true")
	}
}

func TestUserConfig_GroupClaudeConfigDir(t *testing.T) {
	tmpDir := t.TempDir()
	configContent := `
[claude]
config_dir = "~/.claude-global"

[groups."team-a".claude]
config_dir = "~/.claude-team-a"

[groups."team-b".claude]
config_dir = "~/.claude-team-b"
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	if _, err := toml.DecodeFile(configPath, &config); err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if got := config.GetGroupClaudeConfigDir("team-a"); got == "" {
		t.Fatal("GetGroupClaudeConfigDir(team-a) returned empty string")
	}

	if got, want := config.Groups["team-a"].Claude.ConfigDir, "~/.claude-team-a"; got != want {
		t.Errorf("Groups[team-a].Claude.ConfigDir = %q, want %q", got, want)
	}
	if got, want := config.Groups["team-b"].Claude.ConfigDir, "~/.claude-team-b"; got != want {
		t.Errorf("Groups[team-b].Claude.ConfigDir = %q, want %q", got, want)
	}
}

func TestUserConfig_GroupClaudeConfigDir_Empty(t *testing.T) {
	var config UserConfig
	if got := config.GetGroupClaudeConfigDir("nonexistent"); got != "" {
		t.Errorf("GetGroupClaudeConfigDir(nonexistent) = %q, want empty", got)
	}
	if got := config.GetGroupClaudeConfigDir(""); got != "" {
		t.Errorf("GetGroupClaudeConfigDir('') = %q, want empty", got)
	}
}

func TestUserConfig_GroupClaudeConfigDir_NestedPath(t *testing.T) {
	tmpDir := t.TempDir()
	configContent := `
[groups."projects/team-a".claude]
config_dir = "~/.claude-team-a"
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	if _, err := toml.DecodeFile(configPath, &config); err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if got, want := config.Groups["projects/team-a"].Claude.ConfigDir, "~/.claude-team-a"; got != want {
		t.Errorf("Groups[projects/team-a].Claude.ConfigDir = %q, want %q", got, want)
	}
}

func TestUserConfig_GroupClaudeEnvFile(t *testing.T) {
	tmpDir := t.TempDir()
	configContent := `
[claude]
env_file = "~/.claude-global.env"

[groups."team-a".claude]
env_file = "~/.claude-team-a.env"

[groups."team-b".claude]
config_dir = "~/.claude-team-b"
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	if _, err := toml.DecodeFile(configPath, &config); err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	// Group with env_file set
	if got, want := config.GetGroupClaudeEnvFile("team-a"), "~/.claude-team-a.env"; got != want {
		t.Errorf("GetGroupClaudeEnvFile(team-a) = %q, want %q", got, want)
	}

	// Group without env_file (only config_dir)
	if got := config.GetGroupClaudeEnvFile("team-b"); got != "" {
		t.Errorf("GetGroupClaudeEnvFile(team-b) = %q, want empty", got)
	}

	// Nonexistent group
	if got := config.GetGroupClaudeEnvFile("unknown"); got != "" {
		t.Errorf("GetGroupClaudeEnvFile(unknown) = %q, want empty", got)
	}

	// Empty group path
	if got := config.GetGroupClaudeEnvFile(""); got != "" {
		t.Errorf("GetGroupClaudeEnvFile('') = %q, want empty", got)
	}
}

func TestWatcherSettingsDefaults(t *testing.T) {
	// Zero-value WatcherSettings (as if no [watcher] section in config.toml)
	var ws WatcherSettings

	if got := ws.GetMaxEventsPerWatcher(); got != 500 {
		t.Errorf("GetMaxEventsPerWatcher() default = %d, want 500", got)
	}
	if got := ws.GetMaxSilenceMinutes(); got != 60 {
		t.Errorf("GetMaxSilenceMinutes() default = %d, want 60", got)
	}
	if got := ws.GetHealthCheckIntervalSeconds(); got != 30 {
		t.Errorf("GetHealthCheckIntervalSeconds() default = %d, want 30", got)
	}

	// Explicitly set values override defaults
	ws = WatcherSettings{
		MaxEventsPerWatcher:        1000,
		MaxSilenceMinutes:          120,
		HealthCheckIntervalSeconds: 15,
	}
	if got := ws.GetMaxEventsPerWatcher(); got != 1000 {
		t.Errorf("GetMaxEventsPerWatcher() override = %d, want 1000", got)
	}
	if got := ws.GetMaxSilenceMinutes(); got != 120 {
		t.Errorf("GetMaxSilenceMinutes() override = %d, want 120", got)
	}
	if got := ws.GetHealthCheckIntervalSeconds(); got != 15 {
		t.Errorf("GetHealthCheckIntervalSeconds() override = %d, want 15", got)
	}
}

func TestWatcherSettingsFromEmptyConfig(t *testing.T) {
	// Simulate loading a config.toml with no [watcher] section
	var cfg UserConfig
	ws := cfg.Watcher

	if got := ws.GetMaxEventsPerWatcher(); got != 500 {
		t.Errorf("empty config: GetMaxEventsPerWatcher() = %d, want 500", got)
	}
	if got := ws.GetMaxSilenceMinutes(); got != 60 {
		t.Errorf("empty config: GetMaxSilenceMinutes() = %d, want 60", got)
	}
	if got := ws.GetHealthCheckIntervalSeconds(); got != 30 {
		t.Errorf("empty config: GetHealthCheckIntervalSeconds() = %d, want 30", got)
	}
}

func TestWatcherAlertsSettingsDefaults(t *testing.T) {
	ClearUserConfigCache()

	// Zero-value WatcherAlertsSettings (as if no [watcher.alerts] section in config.toml)
	var as WatcherAlertsSettings

	if got := as.GetDebounceMinutes(); got != 15 {
		t.Errorf("GetDebounceMinutes() default = %d, want 15", got)
	}
	if as.Enabled {
		t.Error("Enabled default should be false")
	}
	if len(as.Channels) != 0 {
		t.Errorf("Channels default should be empty, got %v", as.Channels)
	}

	// Explicit override values override defaults
	as = WatcherAlertsSettings{
		Enabled:         true,
		DebounceMinutes: 30,
		Channels:        []string{"telegram", "slack"},
	}
	if got := as.GetDebounceMinutes(); got != 30 {
		t.Errorf("GetDebounceMinutes() override = %d, want 30", got)
	}
	if !as.Enabled {
		t.Error("Enabled override should be true")
	}
	if len(as.Channels) != 2 || as.Channels[0] != "telegram" || as.Channels[1] != "slack" {
		t.Errorf("Channels override = %v, want [telegram slack]", as.Channels)
	}

	// Empty-config path: accessing via a zero-value UserConfig
	var cfg UserConfig
	if got := cfg.Watcher.Alerts.GetDebounceMinutes(); got != 15 {
		t.Errorf("empty config: cfg.Watcher.Alerts.GetDebounceMinutes() = %d, want 15", got)
	}
}

// TestDetachKey_ConfigurableViaToml exercises issue #434: the PTY-attach
// detach byte is configurable from config.toml via BOTH [hotkeys].detach
// (the canonical source) and [tmux].detach_key (the alias requested in #434,
// kept in lockstep so users who think of detach as a tmux concern find it).
//
// Precedence (documented in TmuxSettings.DetachKey): explicit [hotkeys].detach
// always wins; [tmux].detach_key applies only when [hotkeys].detach is absent
// (so adding the alias NEVER changes behavior for a user who already set the
// hotkey). Empty config preserves the built-in Ctrl+Q default.
func TestDetachKey_ConfigurableViaToml(t *testing.T) {
	cases := []struct {
		name       string
		toml       string
		wantDetach string // "" means the key must be absent from the overrides
	}{
		{
			name:       "empty_config_no_override",
			toml:       ``,
			wantDetach: "",
		},
		{
			name: "hotkeys_detach_alone",
			toml: `[hotkeys]
detach = "ctrl+d"
`,
			wantDetach: "ctrl+d",
		},
		{
			name: "tmux_detach_key_alone_acts_as_alias",
			toml: `[tmux]
detach_key = "ctrl+d"
`,
			wantDetach: "ctrl+d",
		},
		{
			name: "hotkeys_wins_over_tmux_when_both_set",
			toml: `[hotkeys]
detach = "ctrl+b"

[tmux]
detach_key = "ctrl+d"
`,
			wantDetach: "ctrl+b",
		},
		{
			name: "tmux_detach_key_whitespace_trimmed",
			toml: `[tmux]
detach_key = "  ctrl+d  "
`,
			wantDetach: "ctrl+d",
		},
		{
			name: "empty_tmux_detach_key_is_ignored",
			toml: `[tmux]
detach_key = ""
`,
			wantDetach: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			originalHome := os.Getenv("HOME")
			os.Setenv("HOME", tempDir)
			defer os.Setenv("HOME", originalHome)
			ClearUserConfigCache()
			defer ClearUserConfigCache()

			agentDeckDir := filepath.Join(tempDir, ".agent-deck")
			if err := os.MkdirAll(agentDeckDir, 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			configPath := filepath.Join(agentDeckDir, "config.toml")
			if err := os.WriteFile(configPath, []byte(tc.toml), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}

			overrides := GetHotkeyOverrides()
			got, present := overrides["detach"]

			if tc.wantDetach == "" {
				if present && got != "" {
					t.Fatalf("detach override: unexpected value %q present, wanted absent", got)
				}
				return
			}
			if !present {
				t.Fatalf("detach override: missing in result, wanted %q", tc.wantDetach)
			}
			if got != tc.wantDetach {
				t.Fatalf("detach override: got %q, want %q", got, tc.wantDetach)
			}
		})
	}
}

func TestUserConfig_TransitionEventsDefault(t *testing.T) {
	tmpDir := t.TempDir()
	configContent := `
[notifications]
enabled = true
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	if _, err := toml.DecodeFile(configPath, &config); err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	// When not set, TransitionEvents should be nil (defaults to true via getter)
	if config.Notifications.TransitionEvents != nil {
		t.Errorf("TransitionEvents should be nil when not set, got %v", *config.Notifications.TransitionEvents)
	}
	if !config.Notifications.GetTransitionEventsEnabled() {
		t.Error("GetTransitionEventsEnabled() should return true when nil")
	}
}

func TestUserConfig_TransitionEventsExplicitFalse(t *testing.T) {
	tmpDir := t.TempDir()
	configContent := `
[notifications]
enabled = true
transition_events = false
`
	configPath := filepath.Join(tmpDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write config file: %v", err)
	}

	var config UserConfig
	if _, err := toml.DecodeFile(configPath, &config); err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if config.Notifications.TransitionEvents == nil {
		t.Fatal("TransitionEvents should not be nil when explicitly set")
	}
	if *config.Notifications.TransitionEvents != false {
		t.Error("TransitionEvents should be false when explicitly set to false")
	}
	if config.Notifications.GetTransitionEventsEnabled() {
		t.Error("GetTransitionEventsEnabled() should return false when explicitly false")
	}
}

// TestGetActiveFilterExcludes verifies the % filter's exclude-set resolution:
// the default ({error, stopped}) matches the original upstream hardcoded
// behavior so existing users see no behavior change unless they opt in.
// Setting active_filter_excludes = ["error"] is the documented way to keep
// stopped/closed sessions visible — the regression fix for users who found
// the upstream default too aggressive.
func TestGetActiveFilterExcludes(t *testing.T) {
	defaultSet := map[Status]bool{StatusError: true, StatusStopped: true}

	tests := []struct {
		name string
		in   []string
		want map[Status]bool
	}{
		{"nil falls back to default (error + stopped)", nil, defaultSet},
		{"empty list falls back to default", []string{}, defaultSet},
		{"opt-in: error only (keeps stopped visible)",
			[]string{"error"},
			map[Status]bool{StatusError: true}},
		{"all valid: error + stopped (matches default explicitly)",
			[]string{"error", "stopped"},
			map[Status]bool{StatusError: true, StatusStopped: true}},
		{"all valid: aggressive exclude includes idle",
			[]string{"error", "stopped", "idle"},
			map[Status]bool{StatusError: true, StatusStopped: true, StatusIdle: true}},
		{"unknown values dropped silently, valid kept",
			[]string{"error", "bogus"},
			map[Status]bool{StatusError: true}},
		{"all unknown falls back to default",
			[]string{"bogus", "garbage"},
			defaultSet},
		{"duplicates collapse",
			[]string{"error", "error", "stopped"},
			map[Status]bool{StatusError: true, StatusStopped: true}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := DisplaySettings{ActiveFilterExcludes: tt.in}
			got := d.GetActiveFilterExcludes()
			if len(got) != len(tt.want) {
				t.Fatalf("GetActiveFilterExcludes(%v) size = %d, want %d (got=%v)",
					tt.in, len(got), len(tt.want), got)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("GetActiveFilterExcludes(%v)[%q] = %v, want %v",
						tt.in, k, got[k], v)
				}
			}
		})
	}
}

// TestGetActiveFilterExcludes_TomlRoundtrip verifies the TOML tag wires up
// correctly and survives marshal/unmarshal.
func TestGetActiveFilterExcludes_TomlRoundtrip(t *testing.T) {
	const cfg = `
[display]
active_filter_excludes = ["error", "stopped"]
`
	var c UserConfig
	if _, err := toml.Decode(cfg, &c); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := c.Display.GetActiveFilterExcludes()
	if !got[StatusError] || !got[StatusStopped] {
		t.Errorf("expected {error,stopped} excluded, got %v", got)
	}
	if got[StatusRunning] {
		t.Errorf("running should not be excluded, got %v", got)
	}
}

// TestUISettings_GetFooter covers the [ui] footer style knob (TUI UX
// initiative, item 1). Unset/unknown values fall back to the "full" default
// (today's verbose bar — default-preserving); curated/compact/minimal are
// opt-in. Known values are normalized case-insensitively.
func TestUISettings_GetFooter(t *testing.T) {
	cases := []struct {
		name string
		ui   UISettings
		want string
	}{
		{"unset uses full default (preserve today's look)", UISettings{}, FooterFull},
		{"explicit curated (opt-in)", UISettings{Footer: "curated"}, FooterCurated},
		{"full", UISettings{Footer: "full"}, FooterFull},
		{"compact", UISettings{Footer: "compact"}, FooterCompact},
		{"minimal", UISettings{Footer: "minimal"}, FooterMinimal},
		{"case-insensitive", UISettings{Footer: "FULL"}, FooterFull},
		{"trimmed", UISettings{Footer: "  minimal  "}, FooterMinimal},
		{"unknown falls back to full", UISettings{Footer: "bogus"}, FooterFull},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ui.GetFooter(); got != tc.want {
				t.Fatalf("GetFooter() on %+v = %q, want %q", tc.ui, got, tc.want)
			}
		})
	}
}

// TestUISettings_GetFooter_DefaultIsFull is the focused default-preserving
// guarantee for PR #1289: with no config, the footer is the historic verbose
// "full" bar, so nobody's UI changes without an explicit opt-in.
func TestUISettings_GetFooter_DefaultIsFull(t *testing.T) {
	if got := (UISettings{}).GetFooter(); got != FooterFull {
		t.Fatalf("default GetFooter() = %q, want %q (must preserve today's verbose bar)", got, FooterFull)
	}
	if DefaultFooter != FooterFull {
		t.Fatalf("DefaultFooter = %q, want %q", DefaultFooter, FooterFull)
	}
}

// TestUISettings_GetFooter_TomlRoundtrip verifies the toml tag wires up.
func TestUISettings_GetFooter_TomlRoundtrip(t *testing.T) {
	const cfg = `
[ui]
footer = "full"
`
	var c UserConfig
	if _, err := toml.Decode(cfg, &c); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := c.UI.GetFooter(); got != FooterFull {
		t.Errorf("GetFooter() = %q, want %q", got, FooterFull)
	}
}

// TestSaveUserConfig_OmitsZeroValueFields verifies that SaveUserConfig does not
// bloat config.toml with zero-value fields the user never set (issue #1360).
// TestUserConfig_GroupDefaults_Decode verifies that [group_defaults].max_concurrent
// decodes into a *int that distinguishes unset (nil) from explicit 0 and N.
func TestUserConfig_GroupDefaults_Decode(t *testing.T) {
	zero := 0
	four := 4
	cases := []struct {
		name string
		toml string
		want *int
	}{
		{name: "unset", toml: "", want: nil},
		{name: "explicit zero", toml: "[group_defaults]\nmax_concurrent = 0\n", want: &zero},
		{name: "explicit N", toml: "[group_defaults]\nmax_concurrent = 4\n", want: &four},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cfg UserConfig
			if _, err := toml.Decode(tc.toml, &cfg); err != nil {
				t.Fatalf("toml.Decode: %v", err)
			}
			got := cfg.GroupDefaults.MaxConcurrent
			switch {
			case tc.want == nil && got != nil:
				t.Errorf("expected nil MaxConcurrent, got *%d", *got)
			case tc.want != nil && got == nil:
				t.Errorf("expected *%d MaxConcurrent, got nil", *tc.want)
			case tc.want != nil && got != nil && *got != *tc.want:
				t.Errorf("expected MaxConcurrent=%d, got %d", *tc.want, *got)
			}
		})
	}
}

// TestUserConfig_GroupDefaults_RoundTripZeroSurvives verifies that an explicit
// 0 (unlimited) survives encode+decode. The [group_defaults] section has content
// (max_concurrent = 0), so stripEmptyTOMLSections does NOT remove it, and the
// *int field (with omitempty, NOT omitzero) keeps *0 through the round-trip.
func TestUserConfig_GroupDefaults_RoundTripZeroSurvives(t *testing.T) {
	zero := 0
	cfg := &UserConfig{}
	cfg.GroupDefaults.MaxConcurrent = &zero

	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !strings.Contains(buf.String(), "max_concurrent = 0") {
		t.Fatalf("encoded TOML missing max_concurrent = 0:\n%s", buf.String())
	}

	var decoded UserConfig
	if _, err := toml.Decode(buf.String(), &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.GroupDefaults.MaxConcurrent == nil {
		t.Fatal("round-trip lost max_concurrent (got nil, expected *0)")
	}
	if *decoded.GroupDefaults.MaxConcurrent != 0 {
		t.Errorf("round-trip changed max_concurrent: expected 0, got %d", *decoded.GroupDefaults.MaxConcurrent)
	}
}

func TestSaveUserConfig_OmitsZeroValueFields(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	branchPrefix := ""
	dangerousFalse := false
	config := &UserConfig{
		DefaultTool: "claude",
		Theme:       "dark",
		Claude: ClaudeSettings{
			DangerousMode:      &dangerousFalse,
			AllowDangerousMode: false,
		},
		Worktree: WorktreeSettings{
			BranchPrefix: &branchPrefix,
		},
		Updates: UpdateSettings{
			AutoUpdate: false,
		},
		Feedback: FeedbackSettings{
			Disabled: true,
		},
		UI: UISettings{
			HiddenTools: []string{"codex", "copilot"},
		},
	}

	if err := SaveUserConfig(config); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}

	configPath, err := GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}

	content := string(raw)

	// Zero-value sections that were never set must NOT appear.
	for _, absent := range []string{
		"[gemini]",
		"[opencode]",
		"[codex]",
		"[copilot]",
		"[crush]",
		"[hermes]",
		"[global_search]",
		"[recall]",
		"[logs]",
		"[mcp_pool]",
		"[conductor]",
		"[group_defaults]",
		"[docker]",
		"[openclaw]",
		"[costs]",
		"[system_stats]",
		"[watcher]",
		"[terminal]",
		"[web]",
		"[notifications]",
		"[maintenance]",
		"[status]",
		"[display]",
		"[instances]",
		"[shell]",
		"[fork]",
		"[selfheal]",
	} {
		if strings.Contains(content, absent) {
			t.Errorf("config.toml should not contain zero-value section %q", absent)
		}
	}

	// Fields that ARE set must be present.
	for _, present := range []string{
		`default_tool = "claude"`,
		"[feedback]",
		"disabled = true",
		"[worktree]",
		`branch_prefix = ""`,
		"[ui]",
		"hidden_tools",
	} {
		if !strings.Contains(content, present) {
			t.Errorf("config.toml should contain %q", present)
		}
	}

	// The file must be compact — under 50 lines for a minimal config.
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if len(lines) > 50 {
		t.Errorf("config.toml is %d lines; expected under 50 for a minimal config.\nContent:\n%s", len(lines), content)
	}
}

// TestSaveUserConfig_ZeroValueConfigProducesNoSections saves a completely empty
// UserConfig and asserts NO section headers appear. This catches new struct fields
// that lack omitempty/omitzero without needing to maintain a deny-list.
func TestSaveUserConfig_ZeroValueConfigProducesNoSections(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	if err := SaveUserConfig(&UserConfig{}); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}

	configPath, err := GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}

	content := strings.TrimSpace(string(raw))

	// A zero-value UserConfig should produce at most the file header comment — no
	// section headers. Any [section] means a field leaks its zero value.
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) > 0 && trimmed[0] == '[' {
			t.Errorf("zero-value UserConfig produced section header: %s\nFull content:\n%s", trimmed, content)
		}
	}
}

// TestSaveUserConfig_LoadMutateSavePreservesExistingFields simulates the
// persistClaudeDialogDefaults path: load existing config, mutate a few fields,
// save. The existing user settings must survive the round-trip without bloat.
func TestSaveUserConfig_LoadMutateSavePreservesExistingFields(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	// Write a minimal config (what a dotfile user would have).
	initial := `default_tool = "claude"
theme = "dark"

[claude]
  dangerous_mode = false
  allow_dangerous_mode = false

[worktree]
  branch_prefix = ""

[updates]
  check_enabled = false

[feedback]
  disabled = true

[ui]
  hidden_tools = ["codex", "copilot"]
`
	configPath, err := GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(configPath, []byte(initial), 0600); err != nil {
		t.Fatalf("write initial config: %v", err)
	}
	ClearUserConfigCache()

	// Simulate persistClaudeDialogDefaults: load, mutate, save.
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig: %v", err)
	}
	skipPerms := false
	cfg.Claude.DangerousMode = &skipPerms
	cfg.Claude.AllowDangerousMode = false
	cfg.Claude.AutoMode = false
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}

	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	content := string(raw)

	// The file must NOT have bloated with zero-value sections.
	for _, absent := range []string{
		"[gemini]",
		"[opencode]",
		"[codex]",
		"[copilot]",
		"[conductor]",
		"[docker]",
	} {
		if strings.Contains(content, absent) {
			t.Errorf("after load-mutate-save, config.toml should not contain %q\nContent:\n%s", absent, content)
		}
	}

	// Existing settings must be preserved.
	for _, present := range []string{
		`default_tool = "claude"`,
		"[feedback]",
		"disabled = true",
		"[worktree]",
		`branch_prefix = ""`,
		"[ui]",
		"hidden_tools",
		"[updates]",
		"check_enabled = false",
	} {
		if !strings.Contains(content, present) {
			t.Errorf("after load-mutate-save, config.toml should contain %q\nContent:\n%s", present, content)
		}
	}
}

// TestSaveUserConfig_PreservesPointerFalse verifies that *bool fields set to
// explicit false survive the save round-trip (they must not be stripped by
// omitempty since nil and *false have different semantics).
func TestSaveUserConfig_PreservesPointerFalse(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	dangerousFalse := false
	config := &UserConfig{
		Claude: ClaudeSettings{
			DangerousMode: &dangerousFalse,
		},
	}

	if err := SaveUserConfig(config); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}

	ClearUserConfigCache()
	loaded, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig: %v", err)
	}

	if loaded.Claude.DangerousMode == nil {
		t.Fatal("DangerousMode should be non-nil (*false), got nil")
	}
	if *loaded.Claude.DangerousMode {
		t.Fatal("DangerousMode should be *false, got *true")
	}
}

func TestSaveUserConfig_PreservesDefaultTrueBoolsSetToFalse(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	_ = os.MkdirAll(agentDeckDir, 0700)

	explicitFalse := false
	config := &UserConfig{
		MCPPool: MCPPoolSettings{
			Enabled:        true,
			AutoStart:      &explicitFalse,
			ShutdownOnExit: &explicitFalse,
			FallbackStdio:  &explicitFalse,
			ShowStatus:     &explicitFalse,
		},
		Logs: LogSettings{
			DebugCompress: &explicitFalse,
		},
		GlobalSearch: GlobalSearchSettings{
			Enabled: &explicitFalse,
		},
	}

	if err := SaveUserConfig(config); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}

	ClearUserConfigCache()
	loaded, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig: %v", err)
	}

	if loaded.MCPPool.GetAutoStart() {
		t.Error("MCPPool.AutoStart: expected false after round-trip, got true")
	}
	if loaded.MCPPool.GetShutdownOnExit() {
		t.Error("MCPPool.ShutdownOnExit: expected false after round-trip, got true")
	}
	if loaded.MCPPool.GetFallbackStdio() {
		t.Error("MCPPool.FallbackStdio: expected false after round-trip, got true")
	}
	if loaded.MCPPool.GetShowStatus() {
		t.Error("MCPPool.ShowStatus: expected false after round-trip, got true")
	}
	if loaded.Logs.GetDebugCompress() {
		t.Error("Logs.DebugCompress: expected false after round-trip, got true")
	}
	if loaded.GlobalSearch.GetEnabled() {
		t.Error("GlobalSearch.Enabled: expected false after round-trip, got true")
	}
}

func TestUserConfig_GetGroupSort(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "creation"},
		{"creation", "creation"},
		{"actionable", "actionable"},
		{"garbage", "creation"},
		{"ACTIONABLE", "creation"}, // case-sensitive; only exact "actionable" opts in
	}
	for _, c := range cases {
		cfg := &UserConfig{GroupSort: c.in}
		if got := cfg.GetGroupSort(); got != c.want {
			t.Errorf("GetGroupSort(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestLoadUserConfig_SetsGroupSortMode(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	ClearUserConfigCache()
	defer ClearUserConfigCache()
	t.Cleanup(func() { SetGroupSortMode("creation") })

	agentDeckDir := filepath.Join(tempDir, ".agent-deck")
	if err := os.MkdirAll(agentDeckDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	configPath := filepath.Join(agentDeckDir, "config.toml")
	if err := os.WriteFile(configPath, []byte("group_sort = \"actionable\"\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if _, err := LoadUserConfig(); err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := currentGroupSortMode(); got != "actionable" {
		t.Fatalf("LoadUserConfig did not apply group_sort: mode = %q, want actionable", got)
	}
}

// TestSaveUserConfig_OmitsUnsetGroupSort guards the minimal-config guarantee
// (issue #1383 / #1360): an unset GroupSort must NOT be written, so a
// load→mutate→save round-trip never injects group_sort = "" into a
// previously-minimal config. A set value must still survive the round-trip.
func TestSaveUserConfig_OmitsUnsetGroupSort(t *testing.T) {
	tempDir := t.TempDir()
	originalHome := os.Getenv("HOME")
	os.Setenv("HOME", tempDir)
	defer os.Setenv("HOME", originalHome)
	isolateConfigHomeXDG(t)

	configPath, err := GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}

	// Unset GroupSort must be omitted entirely.
	if err := SaveUserConfig(&UserConfig{DefaultTool: "claude"}); err != nil {
		t.Fatalf("SaveUserConfig (unset): %v", err)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	if strings.Contains(string(raw), "group_sort") {
		t.Errorf("config.toml must not contain group_sort when unset; got:\n%s", raw)
	}

	// A set GroupSort must round-trip back out.
	if err := SaveUserConfig(&UserConfig{DefaultTool: "claude", GroupSort: "actionable"}); err != nil {
		t.Fatalf("SaveUserConfig (set): %v", err)
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	if !strings.Contains(string(raw), `group_sort = "actionable"`) {
		t.Errorf("config.toml must contain a set group_sort; got:\n%s", raw)
	}
}

// #2153: the Keychain seed for sandboxes is opt-in and off by default.
func TestDockerSettings_SeedCredentialsFromKeychain(t *testing.T) {
	var cfg UserConfig
	if _, err := toml.Decode("[docker]\nauto_cleanup = true\n", &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Docker.SeedCredentialsFromKeychain {
		t.Error("seed_credentials_from_keychain must default to false")
	}

	cfg = UserConfig{}
	if _, err := toml.Decode("[docker]\nseed_credentials_from_keychain = true\n", &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Docker.SeedCredentialsFromKeychain {
		t.Error("seed_credentials_from_keychain = true must be honoured")
	}
}
