//go:build unix

package agentpaths

import (
	"os"
	"path/filepath"
	"testing"
)

func dotDotSymlink(t *testing.T, target, link string) string {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// A symlink target that walks INTO a directory and back out with "..":
//
//	safe/deck -> ../gw/sub/../../real/deck
//
// The kernel walks through gw and gw/sub. Whoever can write gw can put a
// link in place of sub, and "sub/../.." then lands somewhere else, so gw is
// on the way to the home like any other directory and must be judged.
func TestHomeCheck_DotDotThroughWritableDirRefused(t *testing.T) {
	for _, m := range []os.FileMode{0o770, 0o775, 0o777, 0o775 | os.ModeSticky} {
		t.Run("home link "+m.String(), func(t *testing.T) {
			setupHome(t)
			root := t.TempDir()
			safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
			gw := mkdirMode(t, filepath.Join(root, "gw"), m)
			mkdirMode(t, filepath.Join(gw, "sub"), 0o700)
			mkdirMode(t, filepath.Join(root, "real", "deck"), 0o700)
			link := dotDotSymlink(t, "../gw/sub/../../real/deck", filepath.Join(safe, "deck"))
			wantHomeRefused(t, link, "writable by group or others")
		})
		t.Run("home link, writable dir above the one left "+m.String(), func(t *testing.T) {
			// gw/a/b/.. : b is private but gw (above it) is not, so b can
			// be replaced through gw/a's parent chain.
			setupHome(t)
			root := t.TempDir()
			safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
			gw := mkdirMode(t, filepath.Join(root, "gw"), m)
			mkdirMode(t, filepath.Join(gw, "a", "b"), 0o700)
			mkdirMode(t, filepath.Join(root, "real", "deck"), 0o700)
			link := dotDotSymlink(t, "../gw/a/b/../../../real/deck", filepath.Join(safe, "deck"))
			wantHomeRefused(t, link, "writable by group or others")
		})
		t.Run("absolute target "+m.String(), func(t *testing.T) {
			setupHome(t)
			root := t.TempDir()
			safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
			gw := mkdirMode(t, filepath.Join(root, "gw"), m)
			mkdirMode(t, filepath.Join(gw, "sub"), 0o700)
			mkdirMode(t, filepath.Join(root, "real", "deck"), 0o700)
			link := dotDotSymlink(t, filepath.Join(gw, "sub")+"/../../real/deck", filepath.Join(safe, "deck"))
			wantHomeRefused(t, link, "writable by group or others")
		})
		t.Run("config.toml link "+m.String(), func(t *testing.T) {
			setupHome(t)
			root := t.TempDir()
			home := mkdirMode(t, filepath.Join(root, "deck"), 0o700)
			gw := mkdirMode(t, filepath.Join(root, "gw"), m)
			mkdirMode(t, filepath.Join(gw, "sub"), 0o700)
			mkdirMode(t, filepath.Join(root, "real"), 0o700)
			writeMode(t, filepath.Join(root, "real", "cfg"), "", 0o600)
			dotDotSymlink(t, "../gw/sub/../../real/cfg", filepath.Join(home, "config.toml"))
			wantHomeRefused(t, home, "writable by group or others")
		})
	}
	// The same walks through directories nobody else can write are fine.
	t.Run("control: dot-dot through a private dir", func(t *testing.T) {
		setupHome(t)
		root := t.TempDir()
		safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
		mkdirMode(t, filepath.Join(root, "priv", "sub"), 0o700)
		mkdirMode(t, filepath.Join(root, "real", "deck"), 0o700)
		wantHomeAccepted(t, dotDotSymlink(t, "../priv/sub/../../real/deck", filepath.Join(safe, "deck")))
	})
	t.Run("control: config.toml link through a private dir", func(t *testing.T) {
		setupHome(t)
		root := t.TempDir()
		home := mkdirMode(t, filepath.Join(root, "deck"), 0o700)
		mkdirMode(t, filepath.Join(root, "priv", "sub"), 0o700)
		mkdirMode(t, filepath.Join(root, "real"), 0o700)
		writeMode(t, filepath.Join(root, "real", "cfg"), "", 0o600)
		dotDotSymlink(t, "../priv/sub/../../real/cfg", filepath.Join(home, "config.toml"))
		wantHomeAccepted(t, home)
	})
}

// The swap the test above describes, done for real: whoever can write gw
// moves sub away and links in its place, and the same path now names
// another directory. The home must have been refused before the swap.
func TestHomeCheck_DotDotSwapRefusedBeforeSwap(t *testing.T) {
	setupHome(t)
	root := t.TempDir()
	safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
	gw := mkdirMode(t, filepath.Join(root, "gw"), 0o777)
	mkdirMode(t, filepath.Join(gw, "sub"), 0o700)
	mkdirMode(t, filepath.Join(root, "real", "deck"), 0o700)
	other := mkdirMode(t, filepath.Join(root, "elsewhere", "x", "y"), 0o700)
	mkdirMode(t, filepath.Join(root, "elsewhere", "real", "deck"), 0o700)
	link := dotDotSymlink(t, "../gw/sub/../../real/deck", filepath.Join(safe, "deck"))
	t.Setenv(HomeEnv, link)
	first := ValidateHome()
	if err := os.Rename(filepath.Join(gw, "sub"), filepath.Join(gw, "sub.old")); err != nil {
		t.Fatal(err)
	}
	dotDotSymlink(t, other, filepath.Join(gw, "sub"))
	got, _ := filepath.EvalSymlinks(link)
	if first == nil {
		t.Errorf("a home whose path another account can repoint (through %s, mode 0777) was accepted; after a swap it resolves to %s", gw, got)
	}
}
