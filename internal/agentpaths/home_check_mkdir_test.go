//go:build unix

package agentpaths

import (
	"os"
	"path/filepath"
	"testing"
)

// The missing levels of a home are created one at a time, each in the
// opened level above: a name that appears at any level in the window is
// never followed nor created in. What appeared is judged from the top: a
// link or a folder others can write is refused, a private folder (a second
// agent-deck creating the same home) is accepted.
func TestHomeCheck_LevelAppearingWhileCreatedIsJudged(t *testing.T) {
	for name, tc := range map[string]struct {
		level  string // the level that appears, under safe
		plant  func(t *testing.T, p, gw string)
		accept bool
	}{
		"link at the first level": {
			level: "a",
			plant: func(t *testing.T, p, gw string) { createLink(t, gw, p) },
		},
		"link at a deeper level": {
			level: "a/b",
			plant: func(t *testing.T, p, gw string) { createLink(t, gw, p) },
		},
		"world-writable folder": {
			level: "a",
			plant: func(t *testing.T, p, _ string) { mkdirMode(t, p, 0o777) },
		},
		"private folder (a second creator)": {
			level:  "a/b",
			plant:  func(t *testing.T, p, _ string) { mkdirMode(t, p, 0o700) },
			accept: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			root := t.TempDir()
			safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
			gw := mkdirMode(t, filepath.Join(root, "gw"), 0o777)
			home := filepath.Join(safe, "a", "b", "deck")
			at := filepath.Join(safe, tc.level)
			calls := 0
			beforeHomeMkdirHook = func(parent, name string) {
				calls++
				if filepath.Join(parent, name) == at {
					if _, err := os.Lstat(at); err != nil {
						tc.plant(t, at, gw)
					}
				}
			}
			t.Cleanup(func() { beforeHomeMkdirHook = nil })
			if tc.accept {
				wantHomeAccepted(t, home)
				if fi, err := os.Lstat(home); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
					t.Errorf("home = %v, %v; want a 0700 directory", fi, err)
				}
				return
			}
			t.Setenv(HomeEnv, home)
			if err := ValidateHome(); err == nil {
				t.Errorf("ValidateHome() accepted %s with %s planted at %s", home, name, at)
			}
			if calls == 0 {
				t.Fatal("the mkdir hook never ran")
			}
			wantEmptyDir(t, gw)
			if fi, err := os.Lstat(at); err == nil && fi.IsDir() {
				wantEmptyDir(t, at)
			}
		})
	}
}
