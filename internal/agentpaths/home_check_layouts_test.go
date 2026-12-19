//go:build unix

package agentpaths

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// groupWriteLayouts are the three objects the group-write rule covers; each
// builds a home whose one group-writable object is named by the
// returned path, and the refusal text to expect.
var groupWriteLayouts = map[string]func(t *testing.T) (home, groupWritable, want string){
	"home 0775": func(t *testing.T) (string, string, string) {
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o775)
		return home, home, "group-writable"
	},
	"config.toml 0664": func(t *testing.T) (string, string, string) {
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		cfg := writeMode(t, filepath.Join(home, "config.toml"), "", 0o664)
		return home, cfg, "config.toml"
	},
	"ancestor 0775": func(t *testing.T) (string, string, string) {
		parent := mkdirMode(t, filepath.Join(t.TempDir(), "work"), 0o775)
		return mkdirMode(t, filepath.Join(parent, "deck"), 0o700), parent, "without the sticky bit"
	},
}

// Group write is refused whatever the group: no file or service proves a
// group holds nobody but this user, so the group is never looked up.
// (A "private group" read from /etc/group and /etc/passwd used to be
// excused; that code and its account fakes are gone.)
func TestHomeCheck_RefusesGroupWriteWhateverTheGroup(t *testing.T) {
	for layout, build := range groupWriteLayouts {
		t.Run(layout, func(t *testing.T) {
			setupHome(t)
			home, obj, want := build(t)
			wantHomeRefused(t, home, want)
			wantHomeRefused(t, home, "chmod g-w "+shellArg(obj))
		})
	}
}

// World write is refused for the home, config.toml and an ancestor, and the
// fix names go-w on the very path.
func TestHomeCheck_RefusesWorldWrite(t *testing.T) {
	t.Run("home 0777", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o777)
		wantHomeRefused(t, home, "world-writable")
		wantHomeRefused(t, home, "chmod go-w "+shellArg(home))
	})
	t.Run("config.toml 0666", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		cfg := writeMode(t, filepath.Join(home, "config.toml"), "", 0o666)
		wantHomeRefused(t, home, "world-writable")
		wantHomeRefused(t, home, "chmod go-w "+shellArg(cfg))
	})
	t.Run("ancestor 0777", func(t *testing.T) {
		setupHome(t)
		parent := mkdirMode(t, filepath.Join(t.TempDir(), "work"), 0o777)
		home := mkdirMode(t, filepath.Join(parent, "deck"), 0o700)
		wantHomeRefused(t, home, "without the sticky bit")
		wantHomeRefused(t, home, "chmod go-w "+shellArg(parent))
	})
}

// A home reached through a chain of symlinks: safe/deck -> shared/cur ->
// real. "shared" is world-writable without the sticky bit, so anyone could
// rename "cur" away and put their own link there. The directory holding an
// intermediate link is on the way to the home like any other.
func TestHomeCheck_SymlinkChainThroughUnsafeDir(t *testing.T) {
	chain := func(t *testing.T, target string) (link string) {
		root := t.TempDir()
		safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
		shared := mkdirMode(t, filepath.Join(root, "shared"), 0o777)
		if err := os.Symlink(target, filepath.Join(shared, "cur")); err != nil {
			t.Fatal(err)
		}
		link = filepath.Join(safe, "link")
		if err := os.Symlink(filepath.Join(shared, "cur"), link); err != nil {
			t.Fatal(err)
		}
		return link
	}
	t.Run("home", func(t *testing.T) {
		setupHome(t)
		real := mkdirMode(t, filepath.Join(t.TempDir(), "real"), 0o700)
		wantHomeRefused(t, chain(t, real), "without the sticky bit")
	})
	t.Run("config.toml", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		real := writeMode(t, filepath.Join(t.TempDir(), "config.toml"), "", 0o600)
		if err := os.Rename(chain(t, real), filepath.Join(home, "config.toml")); err != nil {
			t.Fatal(err)
		}
		wantHomeRefused(t, home, "without the sticky bit")
	})
	t.Run("safe chain accepted", func(t *testing.T) {
		setupHome(t)
		root := t.TempDir()
		mkdirMode(t, filepath.Join(root, "real"), 0o700)
		mid := mkdirMode(t, filepath.Join(root, "mid"), 0o755)
		if err := os.Symlink("../real", filepath.Join(mid, "cur")); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "link")
		if err := os.Symlink(filepath.Join(mid, "cur"), link); err != nil {
			t.Fatal(err)
		}
		wantHomeAccepted(t, link)
	})
	t.Run("loop refused", func(t *testing.T) {
		setupHome(t)
		root := t.TempDir()
		a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
		if err := os.Symlink(b, a); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(a, b); err != nil {
			t.Fatal(err)
		}
		t.Setenv(HomeEnv, a)
		if _, err := ConfigDir(); err == nil {
			t.Fatal("ConfigDir() accepted a symlink loop")
		}
	})
}

// Layouts that must keep working, and the umask-002 ones that are refused.
func TestHomeCheck_NormalHomes(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		parentMode, homeMode os.FileMode
		create               bool
		wantOK               bool
	}{
		{"parent 0755 home 0700", 0o755, 0o700, true, true},
		{"parent 0755 home 0755", 0o755, 0o755, true, true},
		{"parent 0750 home 0750", 0o750, 0o750, true, true},
		{"parent 0700 home missing", 0o700, 0, false, true},
		{"group-writable parent 0775", 0o775, 0o700, true, false},
		{"group-writable home 0775", 0o755, 0o775, true, false},
		{"own sticky 1777 parent", 0o777 | os.ModeSticky, 0o700, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupHome(t)
			parent := filepath.Join(t.TempDir(), "p")
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(parent, "a", "deck")
			if tc.create {
				home = mkdirMode(t, filepath.Join(parent, "deck"), tc.homeMode)
			}
			mkdirMode(t, parent, tc.parentMode)
			t.Setenv(HomeEnv, home)
			_, err := ConfigDir()
			if (err == nil) != tc.wantOK {
				t.Fatalf("accepted=%t (err %v), want %t", err == nil, err, tc.wantOK)
			}
			if !tc.create && err == nil {
				for _, d := range []string{filepath.Dir(home), home} {
					fi, serr := os.Stat(d)
					if serr != nil || fi.Mode().Perm() != 0o700 {
						t.Errorf("%s created with mode %v (err %v), want 0700", d, fi.Mode().Perm(), serr)
					}
				}
			}
			if tc.create && err == nil {
				if fi, _ := os.Stat(home); fi.Mode().Perm() != tc.homeMode.Perm() {
					t.Errorf("check changed home mode to %04o", fi.Mode().Perm())
				}
			}
		})
	}
}

// A control character in the home would reach help, doctor and every other
// message raw; such a home is refused, and the message escapes it.
func TestHomeCheck_RefusesControlCharacter(t *testing.T) {
	for name, leaf := range map[string]string{
		"newline": "de\nck", "escape": "de\x1b[2Jck", "tab": "de\tck", "del": "de\x7fck", "C1": "de\u0085ck",
	} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			missingParent := filepath.Join(t.TempDir(), leaf)
			for _, home := range []string{
				mkdirMode(t, filepath.Join(t.TempDir(), leaf), 0o700),
				filepath.Join(missingParent, "missing"),
			} {
				_, err := checkHomeDir(home)
				if err == nil {
					t.Fatalf("checkHomeDir(%q) accepted a home with a control character", home)
				}
				msg := err.Error()
				if !strings.Contains(msg, "control character") || !strings.Contains(msg, DisplayPath(home)) {
					t.Errorf("checkHomeDir(%q) = %q; want it to name the control character and %s", home, msg, DisplayPath(home))
				}
				if strings.ContainsFunc(msg, func(r rune) bool { return r < 0x20 || r == 0x7f || r == 0x85 }) {
					t.Errorf("checkHomeDir(%q) error is not escaped: %q", home, msg)
				}
			}
			if _, err := os.Lstat(missingParent); !os.IsNotExist(err) {
				t.Errorf("a refused home was created anyway: lstat err = %v", err)
			}
		})
	}
}

// Round-3 review (Fable 3): the directory HOLDING an intermediate link is
// checked even when the previous link names that directory itself and the
// link in it leaves it (absolute target, or a relative one starting with
// ".."). home = safe/L/cur; safe/L -> shared (0777, no sticky);
// shared/cur -> real.
func TestHomeCheck_SymlinkHolderDirChecked(t *testing.T) {
	for name, rel := range map[string]bool{"absolute target": false, "dotdot target": true} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			root := t.TempDir()
			safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
			shared := mkdirMode(t, filepath.Join(root, "shared"), 0o777)
			real := mkdirMode(t, filepath.Join(root, "real"), 0o700)
			target := real
			if rel {
				target = "../real"
			}
			if err := os.Symlink(target, filepath.Join(shared, "cur")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(shared, filepath.Join(safe, "L")); err != nil {
				t.Fatal(err)
			}
			wantHomeRefused(t, filepath.Join(safe, "L", "cur"), "without the sticky bit")
		})
	}
}

// Round-3 review (Claude 2), kept after the private-group exception went:
// a refusal names chmod g-w for group write and go-w for world write, and
// no longer talks about private groups.
func TestHomeCheck_WriteRefusalNamesTheFix(t *testing.T) {
	refusal := func(t *testing.T, home string) string {
		t.Helper()
		t.Setenv(HomeEnv, home)
		err := ValidateHome()
		if err == nil {
			t.Fatalf("ValidateHome(%s) = nil; want a refusal", home)
		}
		return err.Error()
	}
	layouts := map[string]func(t *testing.T, mode os.FileMode) string{
		"home": func(t *testing.T, mode os.FileMode) string {
			return mkdirMode(t, filepath.Join(t.TempDir(), "deck"), mode)
		},
		"config.toml": func(t *testing.T, mode os.FileMode) string {
			home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
			writeMode(t, filepath.Join(home, "config.toml"), "", mode&0o666)
			return home
		},
		"ancestor": func(t *testing.T, mode os.FileMode) string {
			parent := mkdirMode(t, filepath.Join(t.TempDir(), "work"), mode)
			return mkdirMode(t, filepath.Join(parent, "deck"), 0o700)
		},
	}
	for name, build := range layouts {
		for mode, verb := range map[os.FileMode]string{0o757: "chmod go-w ", 0o775: "chmod g-w "} {
			t.Run(name+" "+strconv.FormatUint(uint64(mode), 8), func(t *testing.T) {
				setupHome(t)
				msg := refusal(t, build(t, mode))
				if !strings.Contains(msg, verb) {
					t.Errorf("refusal lacks %q: %s", verb, msg)
				}
				if strings.Contains(msg, "private group") {
					t.Errorf("refusal still mentions the private group: %s", msg)
				}
			})
		}
	}
}
