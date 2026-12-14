package atomicfile

import (
	"os"
	"path/filepath"
	"testing"
)

func permOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// TestWritePrivate_Modes: a new file is 0600, an existing wider file is
// narrowed to 0600, an existing stricter file keeps its stricter mode.
func TestWritePrivate_Modes(t *testing.T) {
	cases := []struct {
		name     string
		existing os.FileMode // 0 = no file
		want     os.FileMode
	}{
		{"new", 0, 0o600},
		{"existing0644", 0o644, 0o600},
		{"existing0640", 0o640, 0o600},
		{"existing0600", 0o600, 0o600},
		{"existing0400", 0o400, 0o400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			if tc.existing != 0 {
				if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, tc.existing); err != nil {
					t.Fatal(err)
				}
			}
			if err := WritePrivate(path, []byte("new")); err != nil {
				t.Fatalf("WritePrivate: %v", err)
			}
			if got, _ := os.ReadFile(path); string(got) != "new" {
				t.Fatalf("data = %q, want new", got)
			}
			if got := permOf(t, path); got != tc.want {
				t.Fatalf("mode = %o, want %o", got, tc.want)
			}
		})
	}
}

// TestWritePrivate_ThroughSymlink: a symlink at path is preserved and its
// target gets the private mode.
func TestWritePrivate_ThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "settings.json")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := WritePrivate(link, []byte("new")); err != nil {
		t.Fatalf("WritePrivate: %v", err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink at %s was replaced (err %v)", link, err)
	}
	if got, _ := os.ReadFile(real); string(got) != "new" {
		t.Fatalf("target data = %q, want new", got)
	}
	if got := permOf(t, real); got != 0o600 {
		t.Fatalf("target mode = %o, want 600", got)
	}
}

// TestReplacePrivate_DoesNotFollowSymlink: ReplacePrivate replaces the link
// itself and leaves its old target alone.
func TestReplacePrivate_DoesNotFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "settings.json")
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	if err := ReplacePrivate(path, []byte("new")); err != nil {
		t.Fatalf("ReplacePrivate: %v", err)
	}
	if got, _ := os.ReadFile(other); string(got) != "other" {
		t.Fatalf("link target was written: %q", got)
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("path = %v (err %v), want a regular 0600 file", fi.Mode(), err)
	}
}

// TestWritePrivate_TempFileAlreadyFinalMode: just before the rename the temp
// file already has the final mode (never wider), so it is never visible with
// a looser mode.
func TestWritePrivate_TempFileAlreadyFinalMode(t *testing.T) {
	for _, existing := range []os.FileMode{0, 0o644, 0o400} {
		path := filepath.Join(t.TempDir(), "config.toml")
		want := os.FileMode(0o600)
		if existing != 0 {
			if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, existing); err != nil {
				t.Fatal(err)
			}
			want = existing & 0o600
		}
		var tmpMode os.FileMode
		var called bool
		hooks := &privateHooks{beforeRename: func(tmpPath, _ string) {
			called = true
			tmpMode = permOf(t, tmpPath)
		}}
		if err := writePrivate(path, []byte("new"), true, hooks); err != nil {
			t.Fatalf("writePrivate: %v", err)
		}
		if !called {
			t.Fatal("beforeRename hook not called")
		}
		if tmpMode != want {
			t.Fatalf("existing %o: temp mode before rename = %o, want %o", existing, tmpMode, want)
		}
		if got := permOf(t, path); got != want {
			t.Fatalf("existing %o: final mode = %o, want %o", existing, got, want)
		}
	}
}

// TestWritePrivate_TargetReplacedAfterModeDecision: Codex major 3. The target
// is removed, or replaced by a 0644 file, between the mode decision and the
// rename. The result must still be 0600, never 0644.
func TestWritePrivate_TargetReplacedAfterModeDecision(t *testing.T) {
	cases := []struct {
		name    string
		initial os.FileMode // 0 = no file at the mode decision
		swap    func(t *testing.T, target string)
	}{
		{"existing0600_replacedBy0644", 0o600, replaceWith0644},
		{"existing0600_removed", 0o600, func(t *testing.T, target string) {
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing_thenCreated0644", 0, replaceWith0644},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			if tc.initial != 0 {
				if err := os.WriteFile(path, []byte("old"), tc.initial); err != nil {
					t.Fatal(err)
				}
			}
			for _, hookName := range []string{"afterMode", "beforeRename"} {
				hooks := &privateHooks{}
				if hookName == "afterMode" {
					hooks.afterMode = func(target string, _ os.FileMode) { tc.swap(t, target) }
				} else {
					hooks.beforeRename = func(_, target string) { tc.swap(t, target) }
				}
				if err := writePrivate(path, []byte("new"), true, hooks); err != nil {
					t.Fatalf("%s: writePrivate: %v", hookName, err)
				}
				if got := permOf(t, path); got != 0o600 {
					t.Fatalf("%s: mode after target swap = %o, want 600", hookName, got)
				}
				// Reset for the next hook point.
				if tc.initial != 0 {
					if err := os.WriteFile(path, []byte("old"), tc.initial); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(path, tc.initial); err != nil {
						t.Fatal(err)
					}
				} else if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func replaceWith0644(t *testing.T, target string) {
	t.Helper()
	_ = os.Remove(target)
	if err := os.WriteFile(target, []byte("swapped"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A directory rename while the write is in progress must not send the
// commit or the directory sync to a different directory.
func TestWritePrivate_PinsParentDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "settings")
	moved := filepath.Join(root, "moved")
	hooks := &privateHooks{beforeRename: func(_, _ string) {
		if err := os.Rename(dir, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}}
	if err := writePrivate(filepath.Join(dir, "config"), []byte("new"), true, hooks); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(moved, "config")); err != nil || string(got) != "new" {
		t.Fatalf("original parent holds %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config")); !os.IsNotExist(err) {
		t.Fatalf("replacement parent touched, stat error %v", err)
	}
}
