//go:build unix

package agentpaths

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// accounts is a fake passwd/group view for the private-group rule. The
// user is always "me" with this process's uid.
type accounts struct {
	gid     string // the user's primary gid ("" = user lookup fails)
	nssName string // what the group lookup returns ("" = lookup fails)
	group   string // /etc/group body ("-" = file missing)
	passwd  string // /etc/passwd body ("-" = file missing)
}

// fakeAccounts points the private-group lookups at a.
func fakeAccounts(t *testing.T, a accounts) {
	t.Helper()
	prevUser, prevGroup := homeCurrentUser, homeLookupGroupID
	prevPasswd, prevGroupPath := homePasswdPath, homeGroupPath
	t.Cleanup(func() {
		homeCurrentUser, homeLookupGroupID = prevUser, prevGroup
		homePasswdPath, homeGroupPath = prevPasswd, prevGroupPath
	})
	homeCurrentUser = func() (*user.User, error) {
		if a.gid == "" {
			return nil, errors.New("no passwd entry")
		}
		return &user.User{Uid: strconv.Itoa(os.Getuid()), Gid: a.gid, Username: "me", HomeDir: "/home/me"}, nil
	}
	homeLookupGroupID = func(gid string) (*user.Group, error) {
		if a.nssName == "" {
			return nil, user.UnknownGroupIdError(gid)
		}
		return &user.Group{Gid: gid, Name: a.nssName}, nil
	}
	dir := t.TempDir()
	homePasswdPath = filepath.Join(dir, "passwd")
	homeGroupPath = filepath.Join(dir, "group")
	for path, body := range map[string]string{homePasswdPath: a.passwd, homeGroupPath: a.group} {
		if body == "-" {
			continue
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// sharedGroup makes every group count as shared, so a test about group
// write does not depend on the accounts of the host running it.
func sharedGroup(t *testing.T) {
	t.Helper()
	fakeAccounts(t, accounts{})
}

func gidOf(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Gid), 10)
}

func meLine(gid string) string {
	return "root:x:0:0:root:/root:/bin/sh\nme:x:" + strconv.Itoa(os.Getuid()) + ":" + gid + "::/home/me:/bin/sh\n"
}

// groupWriteLayouts are the three objects the private-group rule covers;
// each builds a home whose one group-writable object is named by the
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

// On a user-private-group host (Debian/Ubuntu, umask 002) every directory
// the user makes is 0775 and every file 0664, but the group holds only the
// user: group write there gives nobody else access, so it is accepted.
func TestHomeCheck_AcceptsPrivateGroupWrite(t *testing.T) {
	groups := map[string]func(gid string) accounts{
		"group named after the user": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid)}
		},
		"group named after the user, NSS only": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "-", passwd: "-"}
		},
		"group with no other member": func(gid string) accounts {
			return accounts{gid: gid, nssName: "deckers", group: "deckers:x:" + gid + ":me\n", passwd: meLine(gid)}
		},
	}
	for layout, build := range groupWriteLayouts {
		for group, acct := range groups {
			t.Run(layout+"/"+group, func(t *testing.T) {
				setupHome(t)
				home, obj, _ := build(t)
				fakeAccounts(t, acct(gidOf(t, obj)))
				wantHomeAccepted(t, home)
			})
		}
	}
}

// Group write by any group someone else is in, or one that cannot be
// judged, is refused as before.
func TestHomeCheck_RefusesSharedGroupWrite(t *testing.T) {
	other := func(gid string) string {
		n, _ := strconv.Atoi(gid)
		return strconv.Itoa(n + 1)
	}
	groups := map[string]func(gid string) accounts{
		"another member listed": func(gid string) accounts {
			return accounts{gid: gid, nssName: "staff", group: "staff:x:" + gid + ":me,bob\n", passwd: meLine(gid)}
		},
		"another user's primary group": func(gid string) accounts {
			return accounts{gid: gid, nssName: "staff", group: "staff:x:" + gid + ":\n", passwd: meLine(gid) + "bob:x:4242:" + gid + "::/home/bob:/bin/sh\n"}
		},
		"name mismatch with members": func(gid string) accounts {
			return accounts{gid: gid, nssName: "users", group: "users:x:" + gid + ":alice,bob\n", passwd: meLine(gid)}
		},
		"not the user's primary group": func(gid string) accounts {
			return accounts{gid: other(gid), nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(other(gid))}
		},
		"user lookup fails": func(gid string) accounts {
			return accounts{nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid)}
		},
		"group lookup fails": func(gid string) accounts {
			return accounts{gid: gid, group: "deckers:x:" + gid + ":\n", passwd: meLine(gid)}
		},
		"NSS-only group with another name": func(gid string) accounts {
			return accounts{gid: gid, nssName: "domain users", group: "-", passwd: meLine(gid)}
		},
		"passwd unreadable": func(gid string) accounts {
			return accounts{gid: gid, nssName: "deckers", group: "deckers:x:" + gid + ":\n", passwd: "-"}
		},
	}
	for layout, build := range groupWriteLayouts {
		for group, acct := range groups {
			t.Run(layout+"/"+group, func(t *testing.T) {
				setupHome(t)
				home, obj, want := build(t)
				fakeAccounts(t, acct(gidOf(t, obj)))
				wantHomeRefused(t, home, want)
			})
		}
	}
}

// The private group excuses group write only; world write keeps its rule.
func TestHomeCheck_PrivateGroupDoesNotExcuseWorldWrite(t *testing.T) {
	private := func(gid string) accounts {
		return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid)}
	}
	t.Run("home 0777", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o777)
		fakeAccounts(t, private(gidOf(t, home)))
		wantHomeRefused(t, home, "world-writable")
	})
	t.Run("config.toml 0666", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		cfg := writeMode(t, filepath.Join(home, "config.toml"), "", 0o666)
		fakeAccounts(t, private(gidOf(t, cfg)))
		wantHomeRefused(t, home, "world-writable")
	})
	t.Run("ancestor 0777", func(t *testing.T) {
		setupHome(t)
		parent := mkdirMode(t, filepath.Join(t.TempDir(), "work"), 0o777)
		home := mkdirMode(t, filepath.Join(parent, "deck"), 0o700)
		fakeAccounts(t, private(gidOf(t, parent)))
		wantHomeRefused(t, home, "without the sticky bit")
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

// Layouts that must keep working, and the umask-002 ones that are refused
// when the group is shared.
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
		{"sticky 1777 parent, own home", 0o777 | os.ModeSticky, 0o700, true, true},
		{"shared-group parent 0775", 0o775, 0o700, true, false},
		{"shared-group home 0775", 0o755, 0o775, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupHome(t)
			sharedGroup(t)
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
