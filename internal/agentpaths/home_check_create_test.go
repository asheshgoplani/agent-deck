//go:build unix

package agentpaths

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// treeSnapshot lists every path under root (links not followed) with its
// mode, so a test can tell that a refused check created nothing.
func treeSnapshot(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, p+" "+info.Mode().String())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func wantSameTree(t *testing.T, root string, before []string) {
	t.Helper()
	after := treeSnapshot(t, root)
	if strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Errorf("a refused home check changed the tree under %s:\nbefore:\n  %s\nafter:\n  %s",
			root, strings.Join(before, "\n  "), strings.Join(after, "\n  "))
	}
}

func createLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// A missing home reached through a symlink must be judged where it would
// really be made BEFORE it is made: os.MkdirAll follows the links, so a
// home refused after the fact would already sit in a folder others can
// write (or, on macOS, carry the ACL it inherited there), and whoever can
// write that folder would decide where it lands. Refused means nothing is
// created anywhere.
func TestHomeCheck_RefusedMissingHomeBehindLinkCreatesNothing(t *testing.T) {
	type tree struct{ root, safe, gw, real string }
	shapes := map[string]func(t *testing.T, tr tree) string{
		// safe/L -> gw: the round-7 shape.
		"link into writable dir": func(t *testing.T, tr tree) string {
			createLink(t, tr.gw, filepath.Join(tr.safe, "L"))
			return filepath.Join(tr.safe, "L", "deck")
		},
		"link into writable dir, several missing levels": func(t *testing.T, tr tree) string {
			createLink(t, "../gw", filepath.Join(tr.safe, "L"))
			return filepath.Join(tr.safe, "L", "a", "b", "deck")
		},
		// safe/P -> ../gw/cur, gw/cur -> ../real: the writer of gw owns cur.
		"chain through writable dir": func(t *testing.T, tr tree) string {
			createLink(t, "../real", filepath.Join(tr.gw, "cur"))
			createLink(t, "../gw/cur", filepath.Join(tr.safe, "P"))
			return filepath.Join(tr.safe, "P", "new", "deck")
		},
		"absolute chain through writable dir": func(t *testing.T, tr tree) string {
			createLink(t, tr.real, filepath.Join(tr.gw, "cur"))
			createLink(t, filepath.Join(tr.gw, "cur"), filepath.Join(tr.safe, "P"))
			return filepath.Join(tr.safe, "P", "new", "deck")
		},
		// safe/P -> ../gw/sub/../../real: gw is walked through and left.
		"dotdot through writable dir": func(t *testing.T, tr tree) string {
			createLink(t, "../gw/sub/../../real", filepath.Join(tr.safe, "P"))
			return filepath.Join(tr.safe, "P", "new", "deck")
		},
		// The writer of gw already pointed cur somewhere of its choosing.
		"chain repointed by the writer": func(t *testing.T, tr tree) string {
			elsewhere := mkdirMode(t, filepath.Join(tr.root, "elsewhere"), 0o700)
			createLink(t, elsewhere, filepath.Join(tr.gw, "cur"))
			createLink(t, "../gw/cur", filepath.Join(tr.safe, "P"))
			return filepath.Join(tr.safe, "P", "new", "deck")
		},
	}
	for name, shape := range shapes {
		for _, m := range []os.FileMode{0o770, 0o777, 0o775 | os.ModeSticky} {
			t.Run(name+" "+m.String(), func(t *testing.T) {
				setupHome(t)
				root := t.TempDir()
				tr := tree{root: root}
				tr.safe = mkdirMode(t, filepath.Join(root, "safe"), 0o700)
				tr.gw = mkdirMode(t, filepath.Join(root, "gw"), m)
				mkdirMode(t, filepath.Join(tr.gw, "sub"), 0o700)
				tr.real = mkdirMode(t, filepath.Join(root, "real"), 0o700)
				home := shape(t, tr)
				before := treeSnapshot(t, root)
				wantHomeRefused(t, home, "writable by group or others")
				wantSameTree(t, root, before)
			})
		}
	}
}

// The deepest existing part of a missing home is judged as a folder on the
// way, with its ancestors, before anything is made: a file there, or a
// writable folder above it, is refused and nothing is created.
func TestHomeCheck_MissingHomeParentJudgedBeforeCreate(t *testing.T) {
	t.Run("deepest existing part is a file behind a link", func(t *testing.T) {
		setupHome(t)
		root := t.TempDir()
		safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
		writeMode(t, filepath.Join(root, "f"), "x", 0o600)
		createLink(t, "../f", filepath.Join(safe, "L"))
		before := treeSnapshot(t, root)
		t.Setenv(HomeEnv, filepath.Join(safe, "L", "deck"))
		if err := ValidateHome(); err == nil {
			t.Fatal("ValidateHome() accepted a home under a file")
		}
		wantSameTree(t, root, before)
	})
	t.Run("dangling link", func(t *testing.T) {
		setupHome(t)
		root := t.TempDir()
		safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
		mkdirMode(t, filepath.Join(root, "gw"), 0o777)
		createLink(t, "../gw/missing", filepath.Join(safe, "L"))
		before := treeSnapshot(t, root)
		t.Setenv(HomeEnv, filepath.Join(safe, "L", "deck"))
		if err := ValidateHome(); err == nil {
			t.Fatal("ValidateHome() accepted a home behind a dangling link")
		}
		wantSameTree(t, root, before)
	})
	t.Run("writable dir above the link target", func(t *testing.T) {
		setupHome(t)
		root := t.TempDir()
		safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
		gw := mkdirMode(t, filepath.Join(root, "gw"), 0o777)
		mkdirMode(t, filepath.Join(gw, "inner"), 0o700)
		createLink(t, "../gw/inner", filepath.Join(safe, "L"))
		before := treeSnapshot(t, root)
		wantHomeRefused(t, filepath.Join(safe, "L", "deck"), "writable by group or others")
		wantSameTree(t, root, before)
	})
}

// The normal cases still work: a missing home, literal or through a private
// link chain, is created 0700 (every missing level) and accepted.
func TestHomeCheck_MissingHomeCreatedPrivate(t *testing.T) {
	wantCreated := func(t *testing.T, base string, levels ...string) {
		t.Helper()
		p := base
		for _, l := range levels {
			p = filepath.Join(p, l)
			fi, err := os.Lstat(p)
			if err != nil {
				t.Fatalf("%s not created: %v", p, err)
			}
			if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
				t.Errorf("%s created with mode %v, want a 0700 directory", p, fi.Mode())
			}
		}
	}
	t.Run("literal path", func(t *testing.T) {
		setupHome(t)
		root := mkdirMode(t, filepath.Join(t.TempDir(), "r"), 0o700)
		wantHomeAccepted(t, filepath.Join(root, "a", "b", "deck"))
		wantCreated(t, root, "a", "b", "deck")
	})
	t.Run("private link", func(t *testing.T) {
		setupHome(t)
		root := t.TempDir()
		safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
		real := mkdirMode(t, filepath.Join(root, "real"), 0o700)
		createLink(t, "../real", filepath.Join(safe, "L"))
		wantHomeAccepted(t, filepath.Join(safe, "L", "new", "deck"))
		wantCreated(t, real, "new", "deck")
	})
	t.Run("private chain with dotdot", func(t *testing.T) {
		setupHome(t)
		root := t.TempDir()
		safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
		mid := mkdirMode(t, filepath.Join(root, "mid"), 0o700)
		mkdirMode(t, filepath.Join(mid, "sub"), 0o700)
		real := mkdirMode(t, filepath.Join(root, "real"), 0o700)
		createLink(t, "../real", filepath.Join(mid, "cur"))
		createLink(t, "../mid/sub/../cur", filepath.Join(safe, "P"))
		wantHomeAccepted(t, filepath.Join(safe, "P", "deck"))
		wantCreated(t, real, "deck")
	})
	t.Run("usable after creation", func(t *testing.T) {
		setupHome(t)
		root := mkdirMode(t, filepath.Join(t.TempDir(), "r"), 0o700)
		home := filepath.Join(root, "deck")
		wantHomeAccepted(t, home)
		writeMode(t, filepath.Join(home, homeConfigFileName), "", 0o600)
		f, err := OpenHomeFile(homeConfigFileName)
		if err != nil {
			t.Fatalf("OpenHomeFile on a created home: %v", err)
		}
		_ = f.Close()
	})
}

// What was created is judged again before it is accepted: a change made in
// the window after the mkdir (here by the test seam) is refused.
func TestHomeCheck_CreatedHomeRecheckedAfterCreate(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, home string)
		want   string
	}{
		"home made world-writable": {
			change: func(t *testing.T, home string) {
				if err := os.Chmod(home, 0o777); err != nil {
					t.Fatal(err)
				}
			},
			want: "world-writable",
		},
		"created parent made group-writable": {
			change: func(t *testing.T, home string) {
				if err := os.Chmod(filepath.Dir(home), 0o770); err != nil {
					t.Fatal(err)
				}
			},
			want: "writable by group or others",
		},
	} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			root := mkdirMode(t, filepath.Join(t.TempDir(), "r"), 0o700)
			home := filepath.Join(root, "new", "deck")
			afterHomeCreateHook = func(dir string) {
				if dir == home {
					tc.change(t, home)
				}
			}
			t.Cleanup(func() {
				afterHomeCreateHook = nil
				_ = os.Chmod(filepath.Dir(home), 0o700)
				_ = os.Chmod(home, 0o700)
			})
			t.Setenv(HomeEnv, home)
			if err := ValidateHome(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ValidateHome() = %v; want an error naming %q", err, tc.want)
			}
		})
	}
}
