package session

import (
	"os"
	"path/filepath"
	"testing"
)

// agent-deck rewrites the user's agent config files (settings.json with hooks,
// hooks.json, config.toml). They used to be written with a fixed 0644, which
// made a new file world-readable and widened a private 0600 file on every
// install or uninstall. Every writer now goes through atomicfile.WritePrivate:
// a new file is 0600, an existing file ends at (its mode & 0600), so 0644
// becomes 0600 and a stricter 0400 stays 0400.

type userConfigWriter struct {
	name string
	file string
	// seed is existing content the writer changes; "" means use the matching
	// installer's output (for Remove* writers).
	seed    string
	run     func(dir string) (bool, error)
	newFile bool
}

func userConfigWriters() []userConfigWriter {
	return []userConfigWriter{
		{name: "InjectClaudeHooks", file: "settings.json", seed: `{"model": "x"}`, newFile: true, run: InjectClaudeHooks},
		{name: "RemoveClaudeHooks", file: "settings.json", run: RemoveClaudeHooks},
		{name: "InjectGeminiHooks", file: "settings.json", seed: `{"model": "x"}`, newFile: true, run: InjectGeminiHooks},
		{name: "RemoveGeminiHooks", file: "settings.json", run: RemoveGeminiHooks},
		{name: "InjectCursorHooks", file: "hooks.json", seed: `{"version": 1}`, newFile: true, run: InjectCursorHooks},
		{name: "RemoveCursorHooks", file: "hooks.json", run: RemoveCursorHooks},
		{name: "InstallUsageFeed", file: "settings.json", seed: `{"model": "x"}`, newFile: true,
			run: func(dir string) (bool, error) { return InstallUsageFeed(dir, "default") }},
		{name: "RemoveUsageFeed", file: "settings.json", run: RemoveUsageFeed},
		{name: "ensureClaudeKeepsHistory", file: "settings.json", seed: `{"model": "x"}`, newFile: true, run: ensureClaudeKeepsHistory},
		{name: "InjectKimiHooks", file: "config.toml", seed: "default_model = \"x\"\n", newFile: true, run: InjectKimiHooks},
	}
}

func installedUserConfigSeed(t *testing.T, name string) []byte {
	t.Helper()
	installers := map[string]func(string) (bool, error){
		"RemoveClaudeHooks": InjectClaudeHooks,
		"RemoveGeminiHooks": InjectGeminiHooks,
		"RemoveCursorHooks": InjectCursorHooks,
		"RemoveUsageFeed":   func(dir string) (bool, error) { return InstallUsageFeed(dir, "default") },
	}
	install, ok := installers[name]
	if !ok {
		t.Fatalf("no installer for %s", name)
	}
	dir := t.TempDir()
	if _, err := install(dir); err != nil {
		t.Fatalf("seed for %s: %v", name, err)
	}
	file := "settings.json"
	if name == "RemoveCursorHooks" {
		file = "hooks.json"
	}
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatalf("read seed for %s: %v", name, err)
	}
	return data
}

func userConfigPerm(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

func writeWithMode(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestUserConfigWriters_ExistingModeCappedAt0600(t *testing.T) {
	for _, w := range userConfigWriters() {
		for _, tc := range []struct{ existing, want os.FileMode }{
			{0o644, 0o600}, {0o640, 0o600}, {0o600, 0o600}, {0o400, 0o400},
		} {
			t.Run(w.name+"/"+tc.existing.String(), func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, w.file)
				seed := []byte(w.seed)
				if w.seed == "" {
					seed = installedUserConfigSeed(t, w.name)
				}
				writeWithMode(t, path, seed, tc.existing)
				changed, err := w.run(dir)
				if err != nil || !changed {
					t.Fatalf("%s: changed=%v err=%v, want a write", w.name, changed, err)
				}
				if got := userConfigPerm(t, path); got != tc.want {
					t.Fatalf("%s rewrote a %04o %s with mode %04o, want %04o", w.name, tc.existing, w.file, got, tc.want)
				}
			})
		}
	}
}

func TestUserConfigWriters_NewFileIs0600(t *testing.T) {
	for _, w := range userConfigWriters() {
		if !w.newFile {
			continue
		}
		t.Run(w.name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := w.run(dir); err != nil {
				t.Fatalf("%s: %v", w.name, err)
			}
			if got := userConfigPerm(t, filepath.Join(dir, w.file)); got != 0o600 {
				t.Fatalf("%s created %s with mode %04o, want 0600", w.name, w.file, got)
			}
		})
	}
}

// Codex major 2: the heal backup is a new file holding settings.json content,
// so it is 0600 even when the source settings.json is 0644.
func TestBackupSettingsOnce_NewBackupIs0600(t *testing.T) {
	for _, mode := range []os.FileMode{0o644, 0o640, 0o600} {
		t.Run(mode.String(), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "settings.json")
			writeWithMode(t, path, []byte(`{"model": "x"}`), mode)
			if err := backupSettingsOnce(dir); err != nil {
				t.Fatalf("backupSettingsOnce: %v", err)
			}
			backups, _ := filepath.Glob(filepath.Join(dir, healBackupPrefix+"*"))
			if len(backups) != 1 {
				t.Fatalf("want one backup, got %v", backups)
			}
			if got := userConfigPerm(t, backups[0]); got != 0o600 {
				t.Fatalf("backup of a %04o settings.json has mode %04o, want 0600", mode, got)
			}
			if got := userConfigPerm(t, path); got != mode {
				t.Fatalf("source settings.json mode changed to %04o, want %04o", got, mode)
			}
		})
	}
}

func TestConductorClaudeSettings_Mode0600(t *testing.T) {
	t.Run("new", func(t *testing.T) {
		dir := t.TempDir()
		if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
			t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
		}
		if got := userConfigPerm(t, filepath.Join(dir, ".claude", "settings.json")); got != 0o600 {
			t.Fatalf("new conductor settings.json has mode %04o, want 0600", got)
		}
	})
	for _, tc := range []struct{ existing, want os.FileMode }{{0o644, 0o600}, {0o600, 0o600}} {
		t.Run("existing-"+tc.existing.String(), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ".claude", "settings.json")
			writeWithMode(t, path, []byte(`{"model": "x"}`), tc.existing)
			if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
				t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
			}
			if got := userConfigPerm(t, path); got != tc.want {
				t.Fatalf("existing %04o conductor settings.json now %04o, want %04o", tc.existing, got, tc.want)
			}
		})
	}
}

// The multi-repo parent settings.json carries the child repos' permission
// rules: 0600, also when an older agent-deck left it 0644. The generated
// CLAUDE.md stays 0644.
func TestWriteMultiRepoParentSettings_Is0600(t *testing.T) {
	parent := t.TempDir()
	writeWithMode(t, filepath.Join(parent, "proj", ".claude", "settings.json"),
		[]byte(`{"permissions":{"deny":["Bash(rm -rf *)"]}}`), 0o600)
	out := filepath.Join(parent, ".claude", "settings.json")
	if err := WriteMultiRepoParentSettings(parent, []string{"proj"}); err != nil {
		t.Fatalf("WriteMultiRepoParentSettings: %v", err)
	}
	if got := userConfigPerm(t, out); got != 0o600 {
		t.Fatalf("new parent settings.json has mode %04o, want 0600", got)
	}
	if err := os.Chmod(out, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteMultiRepoParentSettings(parent, []string{"proj"}); err != nil {
		t.Fatalf("WriteMultiRepoParentSettings rewrite: %v", err)
	}
	if got := userConfigPerm(t, out); got != 0o600 {
		t.Fatalf("rewritten parent settings.json has mode %04o, want 0600", got)
	}
	if err := WriteMultiRepoParentClaudeMD(parent, []string{"proj"}); err != nil {
		t.Fatalf("WriteMultiRepoParentClaudeMD: %v", err)
	}
	if got := userConfigPerm(t, filepath.Join(parent, ".claude", "CLAUDE.md")); got != 0o644 {
		t.Fatalf("parent CLAUDE.md has mode %04o, want 0644", got)
	}
}

// Round-2 Codex finding: backupConfigFile (config.toml.bak, written before an
// in-place config.toml edit) must not copy a permissive source mode or keep a
// permissive old .bak. It goes through safeio.Backup, which creates the temp
// 0600 and renames it over <path>.bak; this pins that.
func TestBackupConfigFile_BackupIs0600(t *testing.T) {
	for _, tc := range []struct {
		name          string
		src, existing os.FileMode // existing == 0: no previous .bak
	}{
		{"src0644", 0o644, 0},
		{"src0640", 0o640, 0},
		{"src0600", 0o600, 0},
		{"src0644_oldBak0644", 0o644, 0o644},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			writeWithMode(t, path, []byte("[codex]\nyolo_mode = true\n"), tc.src)
			if tc.existing != 0 {
				writeWithMode(t, path+".bak", []byte("old"), tc.existing)
			}
			if err := backupConfigFile(path); err != nil {
				t.Fatalf("backupConfigFile: %v", err)
			}
			if got := userConfigPerm(t, path+".bak"); got != 0o600 {
				t.Fatalf("config.toml.bak of a %04o config.toml has mode %04o, want 0600", tc.src, got)
			}
			if got := userConfigPerm(t, path); got != tc.src {
				t.Fatalf("backup changed the source mode to %04o, want %04o", got, tc.src)
			}
		})
	}
}

// Writers that already used a fixed 0600 now also keep a stricter mode: a
// 0400 file stays 0400 instead of being widened to 0600, and 0644 becomes
// 0600. One case per call site so a revert of any one of them to
// atomicfile.WriteFile(..., 0o600) is caught.
func TestAlreadyPrivateWriters_KeepStricterMode(t *testing.T) {
	writers := []struct {
		name, file, seed string
		run              func(dir string) error
	}{
		{"updateClaudeJSONLocked", ".claude.json", `{"projects": {}}`, func(dir string) error {
			return updateClaudeJSONLocked(filepath.Join(dir, ".claude.json"), func(m map[string]any) { m["x"] = true })
		}},
		{"PreAcceptCodexTrust", "config.toml", "model = \"x\"\n", func(dir string) error {
			return PreAcceptCodexTrust(filepath.Join(dir, "config.toml"), filepath.Join(dir, "proj"))
		}},
		{"WriteCodexMCPConfig", "config.toml", "model = \"x\"\n", func(dir string) error {
			return WriteCodexMCPConfig(dir, nil)
		}},
		{"InjectHermesHooks", "config.yaml", "model: x\n", func(dir string) error {
			changed, err := InjectHermesHooks(dir)
			if err == nil && !changed {
				t.Fatalf("InjectHermesHooks did not write")
			}
			return err
		}},
	}
	for _, w := range writers {
		for _, tc := range []struct{ existing, want os.FileMode }{
			{0o400, 0o400}, {0o644, 0o600},
		} {
			t.Run(w.name+"/"+tc.existing.String(), func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, w.file)
				writeWithMode(t, path, []byte(w.seed), tc.existing)
				if err := w.run(dir); err != nil {
					t.Fatalf("%s: %v", w.name, err)
				}
				if got := userConfigPerm(t, path); got != tc.want {
					t.Fatalf("%s rewrote a %04o %s with mode %04o, want %04o", w.name, tc.existing, w.file, got, tc.want)
				}
			})
		}
	}
}
