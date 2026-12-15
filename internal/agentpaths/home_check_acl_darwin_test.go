//go:build darwin

package agentpaths

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests set real macOS ACLs (chmod +a) on directories and files they
// create under t.TempDir, and on nothing else.

func chmodACL(t *testing.T, path string, args ...string) {
	t.Helper()
	out, err := exec.Command("/bin/chmod", append(args, path)...).CombinedOutput()
	if err != nil {
		t.Fatalf("chmod %s %s: %v: %s", strings.Join(args, " "), path, err, out)
	}
	t.Cleanup(func() { _ = exec.Command("/bin/chmod", "-N", path).Run() })
}

func lsACL(t *testing.T, path string) string {
	t.Helper()
	out, _ := exec.Command("/bin/ls", "-led", path).CombinedOutput()
	return strings.TrimSpace(string(out))
}

func myName(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("/usr/bin/id", "-un").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// The case the round-6 review describes: a parent shared with an inheritable
// entry (what Finder "Sharing & Permissions" or chmod +a does). The home
// agent-deck creates 0700 inherits the entry, and the mode does not mask it.
func TestHomeCheck_DarwinInheritedACLRefused(t *testing.T) {
	for name, entry := range map[string]string{
		"everyone":     "everyone allow add_file,add_subdirectory,delete_child,write,append,file_inherit,directory_inherit",
		"staff":        "group:staff allow add_file,add_subdirectory,delete_child,file_inherit,directory_inherit",
		"inherit only": "everyone allow add_file,write,file_inherit,directory_inherit,only_inherit",
	} {
		t.Run("parent "+name, func(t *testing.T) {
			setupHome(t)
			parent := mkdirMode(t, filepath.Join(t.TempDir(), "Projects"), 0o700)
			chmodACL(t, parent, "+a", entry)
			home := filepath.Join(parent, "deck")
			wantHomeRefused(t, home, "chmod -N")
			if _, err := os.Lstat(home); err == nil {
				t.Errorf("a refused home was created under the shared parent: %s", lsACL(t, home))
			}
		})
	}
	// What the parent left on a home created before the check existed: the
	// home's own (inherited) entry is refused once the parent is fixed.
	t.Run("home that inherited an entry", func(t *testing.T) {
		setupHome(t)
		parent := mkdirMode(t, filepath.Join(t.TempDir(), "Projects"), 0o700)
		chmodACL(t, parent, "+a", "everyone allow add_file,add_subdirectory,delete_child,file_inherit,directory_inherit")
		home := mkdirMode(t, filepath.Join(parent, "deck"), 0o700)
		if err := exec.Command("/bin/chmod", "-N", parent).Run(); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s", lsACL(t, home))
		real, err := filepath.EvalSymlinks(home) // /tmp is /private/tmp
		if err != nil {
			t.Fatal(err)
		}
		wantHomeRefused(t, home, "chmod -N "+real)
	})
}

// Every write-type right, on the home, on config.toml and on an ancestor.
func TestHomeCheck_DarwinWriteRightsRefused(t *testing.T) {
	// An entry naming the owner is refused too: without libc no GUID can be
	// mapped to an account, and APFS gives no owner GUID to compare with.
	t.Run("the owner's own entry", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		chmodACL(t, home, "+a", "user:"+myName(t)+" allow add_file")
		wantHomeRefused(t, home, "chmod -N")
	})
	for _, right := range []string{"add_file", "add_subdirectory", "delete_child", "delete", "writeattr", "writeextattr", "writesecurity", "chown"} {
		t.Run("home "+right, func(t *testing.T) {
			setupHome(t)
			home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
			chmodACL(t, home, "+a", "everyone allow "+right)
			wantHomeRefused(t, home, "ACL that lets everyone write it")
		})
		t.Run("ancestor "+right, func(t *testing.T) {
			setupHome(t)
			anc := mkdirMode(t, filepath.Join(t.TempDir(), "work"), 0o700)
			home := mkdirMode(t, filepath.Join(anc, "a", "deck"), 0o700)
			chmodACL(t, anc, "+a", "group:staff allow "+right)
			wantHomeRefused(t, home, "chmod -N "+anc)
		})
	}
	for _, right := range []string{"write", "append", "delete", "writeattr", "writeextattr", "writesecurity", "chown"} {
		t.Run("config.toml "+right, func(t *testing.T) {
			setupHome(t)
			home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
			cfg := writeMode(t, filepath.Join(home, "config.toml"), "", 0o600)
			chmodACL(t, cfg, "+a", "everyone allow "+right)
			wantHomeRefused(t, home, "config.toml")
			t.Setenv(HomeEnv, home)
			if f, err := OpenHomeFile("config.toml"); err == nil {
				_ = f.Close()
				t.Errorf("OpenHomeFile(config.toml) opened a file everyone may %s", right)
			}
		})
	}
}

// What must still be accepted: no ACL, deny entries (the stock
// "everyone deny delete" on a macOS home folder), allow entries that only
// read, and an entry for the owner.
func TestHomeCheck_DarwinHarmlessACLAccepted(t *testing.T) {
	for name, entry := range map[string]string{
		"deny":      "everyone deny delete",
		"read only": "everyone allow list,search,readattr,readextattr,readsecurity",
	} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			anc := mkdirMode(t, filepath.Join(t.TempDir(), "work"), 0o700)
			home := mkdirMode(t, filepath.Join(anc, "deck"), 0o700)
			writeMode(t, filepath.Join(home, "config.toml"), "", 0o600)
			chmodACL(t, anc, "+a", entry)
			chmodACL(t, home, "+a", entry)
			wantHomeAccepted(t, home)
		})
	}
	t.Run("no ACL, home created", func(t *testing.T) {
		setupHome(t)
		home := filepath.Join(mkdirMode(t, filepath.Join(t.TempDir(), "work"), 0o700), "deck")
		wantHomeAccepted(t, home)
	})
}

// The refusal's remedy is one command that, run as printed, clears it.
func TestHomeCheck_DarwinACLRemedyWorks(t *testing.T) {
	setupHome(t)
	home := mkdirMode(t, filepath.Join(t.TempDir(), "my deck"), 0o700)
	chmodACL(t, home, "+a", "everyone allow add_file")
	t.Setenv(HomeEnv, home)
	err := ValidateHome()
	if err == nil {
		t.Fatal("ValidateHome() accepted a home everyone may add files to")
	}
	_, fix, ok := strings.Cut(err.Error(), "; chmod -N ")
	if !ok {
		t.Fatalf("refusal names no chmod -N: %v", err)
	}
	if out, err := exec.Command("/bin/sh", "-c", "chmod -N "+fix).CombinedOutput(); err != nil {
		t.Fatalf("running the remedy: %v: %s", err, out)
	}
	wantHomeAccepted(t, home)
}

// A missing home reached through a link into a folder with an inheritable
// allow entry (safe/L -> Projects): judged where it would land BEFORE it is
// made, so nothing is created there and nothing inherits the entry.
func TestHomeCheck_DarwinMissingHomeBehindLinkCreatesNothing(t *testing.T) {
	for name, rel := range map[string][]string{
		"home":          {"deck"},
		"missing level": {"new", "deck"},
	} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			root := t.TempDir()
			safe := mkdirMode(t, filepath.Join(root, "safe"), 0o700)
			shared := mkdirMode(t, filepath.Join(root, "Projects"), 0o700)
			chmodACL(t, shared, "+a", "group:staff allow add_file,add_subdirectory,delete_child,file_inherit,directory_inherit")
			createLink(t, shared, filepath.Join(safe, "L"))
			before := treeSnapshot(t, root)
			home := filepath.Join(append([]string{safe, "L"}, rel...)...)
			wantHomeRefused(t, home, "chmod -N")
			wantSameTree(t, root, before)
			if _, err := os.Lstat(filepath.Join(shared, rel[0])); err == nil {
				t.Errorf("created under the shared folder: %s", lsACL(t, filepath.Join(shared, rel[0])))
			}
		})
	}
}

// An ACL entry that shows up on a created home after the mkdir (the test
// seam stands in for the window) is refused with the chmod -N fix.
func TestHomeCheck_DarwinCreatedHomeACLRecheckedAfterCreate(t *testing.T) {
	setupHome(t)
	root := mkdirMode(t, filepath.Join(t.TempDir(), "r"), 0o700)
	home := filepath.Join(root, "deck")
	afterHomeCreateHook = func(dir string) {
		if dir == home {
			chmodACL(t, home, "+a", "everyone allow add_file,add_subdirectory")
		}
	}
	t.Cleanup(func() { afterHomeCreateHook = nil })
	real, err := filepath.EvalSymlinks(root) // /var is /private/var
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(HomeEnv, home)
	want := "chmod -N " + filepath.Join(real, "deck")
	if err := ValidateHome(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("ValidateHome() = %v; want an error naming %q", err, want)
	}
}
