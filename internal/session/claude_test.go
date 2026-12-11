package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGetClaudeConfigDir_Default(t *testing.T) {
	// Unset env var to test default/config behavior
	os.Unsetenv("CLAUDE_CONFIG_DIR")

	dir := GetClaudeConfigDir()
	home, _ := os.UserHomeDir()
	defaultPath := filepath.Join(home, ".claude")

	// If user config exists with claude.config_dir, that takes precedence
	// Otherwise, default to ~/.claude
	userConfig, _ := LoadUserConfig()
	if userConfig != nil && userConfig.Claude.ConfigDir != "" {
		// Config exists, just verify we get a valid path
		if dir == "" {
			t.Error("GetClaudeConfigDir() returned empty string")
		}
	} else {
		// No config, should return default
		if dir != defaultPath {
			t.Errorf("GetClaudeConfigDir() = %s, want %s", dir, defaultPath)
		}
	}
}

func TestGetClaudeConfigDir_EnvOverride(t *testing.T) {
	os.Setenv("CLAUDE_CONFIG_DIR", "/custom/path")
	defer os.Unsetenv("CLAUDE_CONFIG_DIR")

	dir := GetClaudeConfigDir()
	if dir != "/custom/path" {
		t.Errorf("GetClaudeConfigDir() = %s, want /custom/path", dir)
	}
}

func TestGetClaudeConfigDir_ProfileOverride(t *testing.T) {
	tmpHome := t.TempDir()
	origHome := os.Getenv("HOME")
	origProfile := os.Getenv("AGENTDECK_PROFILE")
	origClaudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	defer func() {
		_ = os.Setenv("HOME", origHome)
		if origProfile != "" {
			_ = os.Setenv("AGENTDECK_PROFILE", origProfile)
		} else {
			_ = os.Unsetenv("AGENTDECK_PROFILE")
		}
		if origClaudeDir != "" {
			_ = os.Setenv("CLAUDE_CONFIG_DIR", origClaudeDir)
		} else {
			_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
		}
		ClearUserConfigCache()
	}()

	_ = os.Setenv("HOME", tmpHome)
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	_ = os.Setenv("AGENTDECK_PROFILE", "work")
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tmpHome, ".agent-deck")
	if err := os.MkdirAll(agentDeckDir, 0700); err != nil {
		t.Fatalf("failed to create agent-deck dir: %v", err)
	}
	configContent := `
[claude]
config_dir = "~/.claude-global"

[profiles.work.claude]
config_dir = "~/.claude-work"
`
	if err := os.WriteFile(filepath.Join(agentDeckDir, "config.toml"), []byte(configContent), 0600); err != nil {
		t.Fatalf("failed to write config.toml: %v", err)
	}

	got := GetClaudeConfigDir()
	want := filepath.Join(tmpHome, ".claude-work")
	if got != want {
		t.Errorf("GetClaudeConfigDir() = %s, want %s", got, want)
	}

	// Unknown profile should fall back to global [claude].config_dir
	_ = os.Setenv("AGENTDECK_PROFILE", "unknown")
	ClearUserConfigCache()
	got = GetClaudeConfigDir()
	want = filepath.Join(tmpHome, ".claude-global")
	if got != want {
		t.Errorf("GetClaudeConfigDir() fallback = %s, want %s", got, want)
	}

	// Explicit CLAUDE_CONFIG_DIR should always win
	_ = os.Setenv("CLAUDE_CONFIG_DIR", "/override")
	got = GetClaudeConfigDir()
	if got != "/override" {
		t.Errorf("GetClaudeConfigDir() env override = %s, want /override", got)
	}
}

func TestIsClaudeConfigDirExplicit_ProfileOverride(t *testing.T) {
	tmpHome := t.TempDir()
	origHome := os.Getenv("HOME")
	origProfile := os.Getenv("AGENTDECK_PROFILE")
	origClaudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	defer func() {
		_ = os.Setenv("HOME", origHome)
		if origProfile != "" {
			_ = os.Setenv("AGENTDECK_PROFILE", origProfile)
		} else {
			_ = os.Unsetenv("AGENTDECK_PROFILE")
		}
		if origClaudeDir != "" {
			_ = os.Setenv("CLAUDE_CONFIG_DIR", origClaudeDir)
		} else {
			_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
		}
		ClearUserConfigCache()
	}()

	_ = os.Setenv("HOME", tmpHome)
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	_ = os.Setenv("AGENTDECK_PROFILE", "work")
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tmpHome, ".agent-deck")
	if err := os.MkdirAll(agentDeckDir, 0700); err != nil {
		t.Fatalf("failed to create agent-deck dir: %v", err)
	}
	configContent := `
[profiles.work.claude]
config_dir = "~/.claude-work"
`
	if err := os.WriteFile(filepath.Join(agentDeckDir, "config.toml"), []byte(configContent), 0600); err != nil {
		t.Fatalf("failed to write config.toml: %v", err)
	}

	if !IsClaudeConfigDirExplicit() {
		t.Fatal("IsClaudeConfigDirExplicit() = false, want true for profile override")
	}
}

func TestGetMCPInfo_Empty(t *testing.T) {
	// Use isolated config dir to avoid picking up real global MCPs
	oldConfigDir := os.Getenv("CLAUDE_CONFIG_DIR")
	os.Setenv("CLAUDE_CONFIG_DIR", "/nonexistent/config/dir")
	defer func() {
		if oldConfigDir != "" {
			os.Setenv("CLAUDE_CONFIG_DIR", oldConfigDir)
		} else {
			os.Unsetenv("CLAUDE_CONFIG_DIR")
		}
	}()

	// Test with non-existent path - should return empty MCPInfo, no panic
	info := GetMCPInfo("/nonexistent/path/that/does/not/exist")

	if info == nil {
		t.Fatal("GetMCPInfo returned nil for non-existent path")
	}
	if info.HasAny() {
		t.Error("Expected empty MCPInfo for non-existent path")
	}
	if info.Total() != 0 {
		t.Errorf("Expected Total()=0, got %d", info.Total())
	}
}

func TestMCPInfo_HasAny(t *testing.T) {
	tests := []struct {
		name     string
		info     MCPInfo
		expected bool
	}{
		{"empty", MCPInfo{}, false},
		{"global only", MCPInfo{Global: []string{"server1"}}, true},
		{"project only", MCPInfo{Project: []string{"server1"}}, true},
		{"local only", MCPInfo{LocalMCPs: []LocalMCP{{Name: "server1", SourcePath: "/test"}}}, true},
		{"all", MCPInfo{Global: []string{"a"}, Project: []string{"b"}, LocalMCPs: []LocalMCP{{Name: "c", SourcePath: "/test"}}}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.info.HasAny(); got != tt.expected {
				t.Errorf("HasAny() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestMCPInfo_Total(t *testing.T) {
	info := MCPInfo{
		Global:  []string{"a", "b"},
		Project: []string{"c"},
		LocalMCPs: []LocalMCP{
			{Name: "d", SourcePath: "/test"},
			{Name: "e", SourcePath: "/test"},
			{Name: "f", SourcePath: "/test"},
		},
	}
	if got := info.Total(); got != 6 {
		t.Errorf("Total() = %d, want 6", got)
	}
}

func TestClearMCPCache_ClearsParentDirectories(t *testing.T) {
	// Setup: Create nested directory structure
	baseDir := t.TempDir()
	childDir := filepath.Join(baseDir, "child", "grandchild")
	if err := os.MkdirAll(childDir, 0755); err != nil {
		t.Fatalf("failed to create dirs: %v", err)
	}

	// Populate cache for parent directory by calling GetMCPInfo
	// (This will cache the parent path)
	_ = GetMCPInfo(baseDir)

	// Now clear cache for child directory
	ClearMCPCache(childDir)

	// The parent cache should also be cleared
	// We verify by checking internal cache state
	mcpInfoCacheMu.RLock()
	_, parentCached := mcpInfoCache[baseDir]
	mcpInfoCacheMu.RUnlock()

	if parentCached {
		t.Error("parent directory cache should be cleared but wasn't")
	}
}

func TestConvertToClaudeDirName(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "simple path",
			input:    "/Users/test/project",
			expected: "-Users-test-project",
		},
		{
			name:     "path with space",
			input:    "/Users/test/My Project",
			expected: "-Users-test-My-Project",
		},
		{
			name:     "path with exclamation mark",
			input:    "/Users/test/!Contributions",
			expected: "-Users-test--Contributions",
		},
		{
			name:     "path with multiple special chars",
			input:    "/Users/test/Code cloud/!Dir",
			expected: "-Users-test-Code-cloud--Dir",
		},
		{
			name:     "real world example",
			input:    "/Users/master/Dropbox/LLM x AWST/project",
			expected: "-Users-master-Dropbox-LLM-x-AWST-project",
		},
		{
			name:     "path with dots",
			input:    "/Users/test/.hidden/file.txt",
			expected: "-Users-test--hidden-file-txt",
		},
		{
			name:     "path with parentheses",
			input:    "/Users/test/(backup)/data",
			expected: "-Users-test--backup--data",
		},
		{
			name:     "preserves existing hyphens",
			input:    "/Users/test/my-project-name",
			expected: "-Users-test-my-project-name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ConvertToClaudeDirName(tt.input)
			if got != tt.expected {
				t.Errorf("ConvertToClaudeDirName(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestGetClaudeConfigDirForGroup_GroupWins(t *testing.T) {
	tmpHome := t.TempDir()
	origHome := os.Getenv("HOME")
	origProfile := os.Getenv("AGENTDECK_PROFILE")
	origClaudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	defer func() {
		_ = os.Setenv("HOME", origHome)
		if origProfile != "" {
			_ = os.Setenv("AGENTDECK_PROFILE", origProfile)
		} else {
			_ = os.Unsetenv("AGENTDECK_PROFILE")
		}
		if origClaudeDir != "" {
			_ = os.Setenv("CLAUDE_CONFIG_DIR", origClaudeDir)
		} else {
			_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
		}
		ClearUserConfigCache()
	}()

	_ = os.Setenv("HOME", tmpHome)
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	_ = os.Setenv("AGENTDECK_PROFILE", "work")
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tmpHome, ".agent-deck")
	if err := os.MkdirAll(agentDeckDir, 0700); err != nil {
		t.Fatalf("failed to create agent-deck dir: %v", err)
	}
	configContent := `
[claude]
config_dir = "~/.claude-global"

[profiles.work.claude]
config_dir = "~/.claude-work"

[groups."team-a".claude]
config_dir = "~/.claude-team-a"
`
	if err := os.WriteFile(filepath.Join(agentDeckDir, "config.toml"), []byte(configContent), 0600); err != nil {
		t.Fatalf("failed to write config.toml: %v", err)
	}

	// Group override should win over profile and global
	got := GetClaudeConfigDirForGroup("team-a")
	want := filepath.Join(tmpHome, ".claude-team-a")
	if got != want {
		t.Errorf("GetClaudeConfigDirForGroup(team-a) = %s, want %s", got, want)
	}

	// Unknown group falls through to profile
	got = GetClaudeConfigDirForGroup("unknown")
	want = filepath.Join(tmpHome, ".claude-work")
	if got != want {
		t.Errorf("GetClaudeConfigDirForGroup(unknown) = %s, want %s", got, want)
	}

	// Empty group falls through to profile
	got = GetClaudeConfigDirForGroup("")
	want = filepath.Join(tmpHome, ".claude-work")
	if got != want {
		t.Errorf("GetClaudeConfigDirForGroup('') = %s, want %s", got, want)
	}

	// #1508: a group config_dir beats ambient CLAUDE_CONFIG_DIR — a
	// config.toml-scoped override is strictly more specific than a shell-wide
	// env var, so a grouped child stays on its group's account.
	_ = os.Setenv("CLAUDE_CONFIG_DIR", "/env-override")
	got = GetClaudeConfigDirForGroup("team-a")
	if want := filepath.Join(tmpHome, ".claude-team-a"); got != want {
		t.Errorf("GetClaudeConfigDirForGroup(team-a) with env = %s, want %s", got, want)
	}

	// #1508: env still wins when the group has no config_dir to assert.
	got = GetClaudeConfigDirForGroup("unknown")
	if got != "/env-override" {
		t.Errorf("GetClaudeConfigDirForGroup(unknown) with env = %s, want /env-override", got)
	}
}

func TestIsClaudeConfigDirExplicitForGroup(t *testing.T) {
	tmpHome := t.TempDir()
	origHome := os.Getenv("HOME")
	origProfile := os.Getenv("AGENTDECK_PROFILE")
	origClaudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	defer func() {
		_ = os.Setenv("HOME", origHome)
		if origProfile != "" {
			_ = os.Setenv("AGENTDECK_PROFILE", origProfile)
		} else {
			_ = os.Unsetenv("AGENTDECK_PROFILE")
		}
		if origClaudeDir != "" {
			_ = os.Setenv("CLAUDE_CONFIG_DIR", origClaudeDir)
		} else {
			_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
		}
		ClearUserConfigCache()
	}()

	_ = os.Setenv("HOME", tmpHome)
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	_ = os.Unsetenv("AGENTDECK_PROFILE")
	ClearUserConfigCache()

	agentDeckDir := filepath.Join(tmpHome, ".agent-deck")
	if err := os.MkdirAll(agentDeckDir, 0700); err != nil {
		t.Fatalf("failed to create agent-deck dir: %v", err)
	}

	configContent := `
[groups."team-a".claude]
config_dir = "~/.claude-team-a"
`
	if err := os.WriteFile(filepath.Join(agentDeckDir, "config.toml"), []byte(configContent), 0600); err != nil {
		t.Fatalf("failed to write config.toml: %v", err)
	}

	if !IsClaudeConfigDirExplicitForGroup("team-a") {
		t.Fatal("IsClaudeConfigDirExplicitForGroup(team-a) = false, want true")
	}

	if IsClaudeConfigDirExplicitForGroup("unknown") {
		t.Fatal("IsClaudeConfigDirExplicitForGroup(unknown) = true, want false")
	}

	if IsClaudeConfigDirExplicitForGroup("") {
		t.Fatal("IsClaudeConfigDirExplicitForGroup('') = true, want false")
	}
}
