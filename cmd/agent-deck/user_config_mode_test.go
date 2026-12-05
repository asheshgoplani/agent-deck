package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Codex major 1: the Codex hook writers (installCodexHooks, writeCodexConfig
// via codex-hooks uninstall) rewrite ~/.codex/config.toml, which can hold
// provider settings and tokens. A new file is 0600; an existing file ends at
// (its mode & 0600): 0644 becomes 0600, a stricter mode is kept.

func cmdFilePerm(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func seedWithMode(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestCodexHooksInstall_NewConfigIs0600(t *testing.T) {
	for _, policy := range []codexHooksInstallPolicy{codexHooksInstallOrUpgrade, codexHooksInstallMissingOnly} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if _, err := installCodexHooks(path, policy); err != nil {
			t.Fatalf("installCodexHooks(policy %v): %v", policy, err)
		}
		if got := cmdFilePerm(t, path); got != 0o600 {
			t.Fatalf("installCodexHooks(policy %v) created config.toml with mode %04o, want 0600", policy, got)
		}
	}
}

func TestWriteCodexConfig_NewFileIs0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codex", "config.toml")
	writeCodexConfig(path, "model = \"gpt-5\"\n")
	if got := cmdFilePerm(t, path); got != 0o600 {
		t.Fatalf("writeCodexConfig created config.toml with mode %04o, want 0600", got)
	}
}

func TestCodexHooksInstallUninstall_ExistingModeCappedAt0600(t *testing.T) {
	for _, tc := range []struct{ existing, want os.FileMode }{
		{0o644, 0o600}, {0o640, 0o600}, {0o600, 0o600},
	} {
		t.Run(tc.existing.String(), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
			path := getCodexConfigPath()
			seedWithMode(t, path, "model = \"gpt-5\"\n", tc.existing)
			if _, err := installCodexHooks(path, codexHooksInstallOrUpgrade); err != nil {
				t.Fatalf("installCodexHooks: %v", err)
			}
			data, _ := os.ReadFile(path)
			if !strings.Contains(string(data), codexNotifyMarkerBegin) {
				t.Fatalf("install did not add the hook: %q", data)
			}
			if got := cmdFilePerm(t, path); got != tc.want {
				t.Fatalf("install rewrote a %04o config.toml with mode %04o, want %04o", tc.existing, got, tc.want)
			}
			if err := os.Chmod(path, tc.existing); err != nil {
				t.Fatal(err)
			}
			handleCodexHooksUninstall()
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), codexNotifyMarkerBegin) || !strings.Contains(string(data), "model = \"gpt-5\"") {
				t.Fatalf("uninstall did not remove the hook: %q", data)
			}
			if got := cmdFilePerm(t, path); got != tc.want {
				t.Fatalf("uninstall rewrote a %04o config.toml with mode %04o, want %04o", tc.existing, got, tc.want)
			}
		})
	}
}

func TestDisableTelegramGlobally_SettingsCappedAt0600(t *testing.T) {
	for _, tc := range []struct{ existing, want os.FileMode }{{0o644, 0o600}, {0o600, 0o600}} {
		t.Run(tc.existing.String(), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "settings.json")
			seedWithMode(t, path, `{"enabledPlugins":{"`+telegramPluginKey+`":true}}`, tc.existing)
			changed, err := disableTelegramGlobally(dir)
			if err != nil || !changed {
				t.Fatalf("disableTelegramGlobally: changed=%v err=%v", changed, err)
			}
			if got := cmdFilePerm(t, path); got != tc.want {
				t.Fatalf("settings.json %04o rewritten with mode %04o, want %04o", tc.existing, got, tc.want)
			}
		})
	}
}
