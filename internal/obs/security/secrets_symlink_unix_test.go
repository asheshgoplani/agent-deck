//go:build unix

package security

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A secret file that is a symlink resolving out of home and the agent-deck
// roots is not stat'ed or followed, but it is not silent either: it is a
// warn signal under the in-root name, with a fixed note and no part of the
// target path.
func TestSecretFilesSymlinkOutOfRootsIsASignal(t *testing.T) {
	for _, c := range []struct {
		name string
		link func(home, adDir string) string // where the link is made
		key  string
	}{
		{"ssh private key", func(home, _ string) string { return filepath.Join(home, ".ssh", "id_ed25519") }, "~/.ssh/id_ed25519"},
		{"codex auth", func(home, _ string) string { return filepath.Join(home, ".codex", "auth.json") }, "~/.codex/auth.json"},
		{"claude credentials", func(home, _ string) string { return filepath.Join(home, ".claude", ".credentials.json") }, "~/.claude/.credentials.json"},
		{"agent-deck config", func(_, adDir string) string { return filepath.Join(adDir, "config.toml") }, "<agent-deck>/config.toml"},
		{"agent-deck state.db", func(_, adDir string) string { return filepath.Join(adDir, "profiles", "default", "state.db") }, "<agent-deck>/profiles/default/state.db"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			adDir := filepath.Join(root, "agent-deck")
			outside := filepath.Join(root, "elsewhere-SECRETDIR", "target-SECRETNAME")
			writeFile(t, outside, "TOP-SECRET-CONTENT", 0o600)
			link := c.link(home, adDir)
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(adDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			got, err := SecretFiles(Env{Home: home, ConfigDirs: []string{adDir}})
			if err != nil {
				t.Fatalf("SecretFiles: %v", err)
			}
			s, ok := byKey(got)["secret_file_link|"+c.key]
			if !ok {
				t.Fatalf("link out of the roots must be a signal, got %v", keysOf(got))
			}
			if s.Severity != SeverityWarn {
				t.Errorf("severity: want warn, got %s", s.Severity)
			}
			blob, _ := json.Marshal(got)
			if !strings.Contains(string(blob), `"symlink outside home"`) {
				t.Errorf("signal must carry the fixed note, got %s", blob)
			}
			for _, leak := range []string{"SECRETDIR", "SECRETNAME", "TOP-SECRET-CONTENT", root} {
				if strings.Contains(string(blob), leak) {
					t.Errorf("signal leaks %q: %s", leak, blob)
				}
			}
		})
	}
}

// A dangling link or a link inside the roots is not a link signal.
func TestSecretFilesSymlinkInsideRootsIsNotALinkSignal(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "keys", "real"), "x", 0o600)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "keys", "real"), filepath.Join(home, ".ssh", "id_in")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "missing"), filepath.Join(home, ".ssh", "id_dangling")); err != nil {
		t.Fatal(err)
	}
	got, err := SecretFiles(Env{Home: home})
	if err != nil || len(got) != 0 {
		t.Fatalf("want no signals and no error, got %v, %v", keysOf(got), err)
	}
}
