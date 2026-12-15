//go:build unix

package agentpaths

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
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
	nss     string // nsswitch.conf body ("" = files only, "-" = file missing, "/" = unreadable)
	// usrNSS is the /usr/etc/nsswitch.conf body glibc falls back to when
	// /etc's is missing ("" = missing too).
	usrNSS string
	// userdb lists systemd userdb record files, each "<dir index>/<name>"
	// in the fake drop-in dirs (all empty or missing by default); a name
	// ending in "/" makes that dir unreadable.
	userdb []string
	// userdbServices lists sockets in the fake /run/systemd/userdb.
	userdbServices []string
}

// fakeAccounts points the private-group lookups at a.
func fakeAccounts(t *testing.T, a accounts) {
	t.Helper()
	prevUser, prevGroup := homeCurrentUser, homeLookupGroupID
	prevPasswd, prevGroupPath, prevNSS := homePasswdPath, homeGroupPath, homeNSSwitchPath
	prevUsrNSS, prevUserdb, prevUserdbSvc := homeNSSwitchFallbackPath, homeUserdbDirs, homeUserdbServices
	t.Cleanup(func() {
		homeCurrentUser, homeLookupGroupID = prevUser, prevGroup
		homePasswdPath, homeGroupPath, homeNSSwitchPath = prevPasswd, prevGroupPath, prevNSS
		homeNSSwitchFallbackPath, homeUserdbDirs, homeUserdbServices = prevUsrNSS, prevUserdb, prevUserdbSvc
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
	homeNSSwitchPath = filepath.Join(dir, "nsswitch.conf")
	homeNSSwitchFallbackPath = filepath.Join(dir, "usr-etc-nsswitch.conf")
	if a.usrNSS != "" {
		if err := os.WriteFile(homeNSSwitchFallbackPath, []byte(a.usrNSS), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Five fake userdb drop-in dirs (the first two exist, empty) and a fake
	// varlink service dir: the real /etc/userdb, /run/userdb, ... are never read.
	homeUserdbDirs = nil
	for i := 0; i < 5; i++ {
		d := filepath.Join(dir, "userdb"+strconv.Itoa(i))
		if i < 2 {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		homeUserdbDirs = append(homeUserdbDirs, d)
	}
	homeUserdbServices = filepath.Join(dir, "userdb-services")
	for _, rec := range a.userdb {
		i, name, _ := strings.Cut(rec, "/")
		n, err := strconv.Atoi(i)
		if err != nil {
			t.Fatalf("bad userdb fixture %q", rec)
		}
		d := homeUserdbDirs[n]
		if name == "" {
			// Unlistable (holds anything, as far as we know): a file where
			// the dir should be fails ReadDir even for root.
			if err := os.Remove(d); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := os.WriteFile(d, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, svc := range a.userdbServices {
		if err := os.MkdirAll(homeUserdbServices, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(homeUserdbServices, svc), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	nss := a.nss
	if nss == "" {
		nss = "passwd: files\ngroup: files\n"
	}
	for path, body := range map[string]string{homePasswdPath: a.passwd, homeGroupPath: a.group, homeNSSwitchPath: nss} {
		if body == "-" {
			continue
		}
		if body == "/" {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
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

// wantPrivateGroupAccepted expects a home whose only group-writable object
// is in a clean private group to be accepted on Linux; elsewhere (macOS
// Directory Services, the BSDs) the account database is not read the way
// glibc reads it, so the exception never applies and it is refused.
func wantPrivateGroupAccepted(t *testing.T, home, want string) {
	t.Helper()
	if runtime.GOOS == "linux" {
		wantHomeAccepted(t, home)
		return
	}
	wantHomeRefused(t, home, want)
}

// On a user-private-group host (Debian/Ubuntu, umask 002) every directory
// the user makes is 0775 and every file 0664, but the group holds only the
// user: group write there gives nobody else access, so it is accepted when
// the accounts come from plain local files only.
func TestHomeCheck_AcceptsPrivateGroupWrite(t *testing.T) {
	groups := map[string]func(gid string) accounts{
		"group named after the user": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid)}
		},
		"group with no other member": func(gid string) accounts {
			return accounts{gid: gid, nssName: "deckers", group: "deckers:x:" + gid + ":me\n", passwd: meLine(gid)}
		},
		"Debian/Ubuntu files-only nsswitch": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd:  files\ngroup:   files\nshadow: files\nhosts: files dns ldap\n"}
		},
		"files with an action and initgroups files": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd: files\ngroup: files [SUCCESS=merge] files\ninitgroups: files\n"}
		},
		"gid written with a leading zero elsewhere, no member": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\nalias:x:0" + gid + ":me\n", passwd: meLine(gid)}
		},
	}
	for layout, build := range groupWriteLayouts {
		for group, acct := range groups {
			t.Run(layout+"/"+group, func(t *testing.T) {
				setupHome(t)
				home, obj, want := build(t)
				fakeAccounts(t, acct(gidOf(t, obj)))
				wantPrivateGroupAccepted(t, home, want)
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
		"NSS-only group named after the user": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "-", passwd: "-"}
		},
		"named after the user, another member listed": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":bob\n", passwd: meLine(gid)}
		},
		"named after the user, another user's primary gid": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "bob:x:4242:" + gid + "::/home/bob:/bin/sh\n"}
		},
		"named after the user, accounts also from sss": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd: files sss\ngroup: files sss\n"}
		},
		"named after the user, group from ldap": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd: files\ngroup: files [NOTFOUND=continue] ldap\n"}
		},
		"named after the user, NIS include in passwd": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "+::::::\n", nss: "passwd: compat\ngroup: compat\n"}
		},
		"named after the user, NIS include in group": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n+:::\n", passwd: meLine(gid), nss: "passwd: compat\ngroup: compat\n"}
		},
		"named after the user, nsswitch unreadable": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "/"}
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

// With no /etc/nsswitch.conf, glibc on openSUSE reads /usr/etc/nsswitch.conf
// (judged the same way); with neither, which sources apply is not known
// from files (a vendor default, musl), so the exception does not apply.
func TestHomeCheck_PrivateGroupWithoutNSSwitch(t *testing.T) {
	for name, tc := range map[string]struct {
		usrNSS string
		accept bool
	}{
		"neither file":              {"", false},
		"/usr/etc files only":       {"passwd: files\ngroup: files\n", true},
		"/usr/etc names sss":        {"passwd: files sss\ngroup: files sss\n", false},
		"/usr/etc lacks group line": {"passwd: files\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o775)
			gid := gidOf(t, home)
			fakeAccounts(t, accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "-", usrNSS: tc.usrNSS})
			if tc.accept {
				wantPrivateGroupAccepted(t, home, "group-writable")
			} else {
				wantHomeRefused(t, home, "group-writable")
			}
		})
	}
}

// Round-3 review (both reviewers' probe): a group NAMED after the user is
// still shared when another account is in it, listed in /etc/group or by
// its primary gid. The name is not evidence; such a group is refused for
// the home, config.toml and an ancestor alike.
func TestHomeCheck_NamedPrivateGroupWithOtherMemberRefused(t *testing.T) {
	groups := map[string]func(gid string) accounts{
		"named after user, bob listed": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":bob\n", passwd: meLine(gid)}
		},
		"named after user, bob's primary gid": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "bob:x:4242:" + gid + "::/home/bob:/bin/sh\n"}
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

// Round-3 review (Fable 3): the directory HOLDING an intermediate link is
// checked even when the previous link names that directory itself and the
// link in it leaves it (absolute target, or a relative one starting with
// ".."). home = safe/L/cur; safe/L -> shared (0777, no sticky);
// shared/cur -> real.
func TestHomeCheck_SymlinkHolderDirChecked(t *testing.T) {
	for name, rel := range map[string]bool{"absolute target": false, "dotdot target": true} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			sharedGroup(t)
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

// Round-3 review (Claude 2): the private-group hint belongs to group-write
// refusals only; a world-write refusal does not mention groups.
func TestHomeCheck_PrivateGroupHintOnlyOnGroupWrite(t *testing.T) {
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
		t.Run(name+" world-writable", func(t *testing.T) {
			setupHome(t)
			sharedGroup(t)
			if msg := refusal(t, build(t, 0o757)); strings.Contains(msg, privateGroupHint) {
				t.Errorf("world-write refusal carries the group hint: %s", msg)
			}
		})
		t.Run(name+" group-writable", func(t *testing.T) {
			setupHome(t)
			sharedGroup(t)
			if msg := refusal(t, build(t, 0o775)); !strings.Contains(msg, privateGroupHint) {
				t.Errorf("group-write refusal lacks the group hint: %s", msg)
			}
		})
	}
}
