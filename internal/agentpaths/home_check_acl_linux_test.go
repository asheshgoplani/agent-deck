//go:build linux

package agentpaths

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// posixACL builds a system.posix_acl_access value: user::rwx,
// user:<other>:rwx, group::<group>, mask::<mask>, other::---. (Ported from
// both round-5 reviewers' probes.)
func posixACL(other uint32, group, mask uint16) []byte {
	const undef = 0xffffffff
	b := binary.LittleEndian.AppendUint32(nil, 2)
	add := func(tag, perm uint16, id uint32) {
		b = binary.LittleEndian.AppendUint16(b, tag)
		b = binary.LittleEndian.AppendUint16(b, perm)
		b = binary.LittleEndian.AppendUint32(b, id)
	}
	add(0x01, 7, undef) // USER_OBJ
	add(0x02, 7, other) // USER
	add(0x04, group, undef)
	add(0x10, mask, undef) // MASK
	add(0x20, 0, undef)    // OTHER
	return b
}

// setPOSIXACL puts acl on obj, or skips where the filesystem has no POSIX
// ACLs.
func setPOSIXACL(t *testing.T, obj string, acl []byte) os.FileMode {
	t.Helper()
	if err := syscall.Setxattr(obj, "system.posix_acl_access", acl, 0); err != nil {
		if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) {
			t.Skipf("no POSIX ACLs on this filesystem: %v", err)
		}
		t.Fatalf("setxattr %s: %v", obj, err)
	}
	info, err := os.Lstat(obj)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// aclLayouts build a home whose one object (returned) looks private by mode:
// 0700 home, 0600 config.toml, 0700 ancestor.
var aclLayouts = map[string]func(t *testing.T) (home, obj, want string){
	"home": func(t *testing.T) (string, string, string) {
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		return home, home, "group-writable"
	},
	"config.toml": func(t *testing.T) (string, string, string) {
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		return home, writeMode(t, filepath.Join(home, "config.toml"), "", 0o600), "config.toml"
	},
	"ancestor": func(t *testing.T) (string, string, string) {
		parent := mkdirMode(t, filepath.Join(t.TempDir(), "work"), 0o700)
		return mkdirMode(t, filepath.Join(parent, "deck"), 0o700), parent, "without the sticky bit"
	},
}

// A 0700-looking object given a POSIX ACL entry that lets another user
// (nobody, 65534) write it: the kernel shows the ACL mask as the group
// bits, so the object now reads as group-writable and is refused, with
// chmod g-w on it (which clears the mask) as the fix. This is the round-5
// reviewers' ACL probe; it was accepted while a private group was excused.
func TestHomeCheck_POSIXACLNamedWriterRefused(t *testing.T) {
	for layout, build := range aclLayouts {
		t.Run(layout, func(t *testing.T) {
			setupHome(t)
			home, obj, want := build(t)
			wantHomeAccepted(t, home) // before the ACL
			mode := setPOSIXACL(t, obj, posixACL(65534, 0, 7))
			if mode&0o020 == 0 {
				t.Fatalf("precondition: mode %04o does not show the mask as group write", mode)
			}
			homeDirChecked.Delete(home)
			wantHomeRefused(t, home, want)
			wantHomeRefused(t, home, "chmod g-w "+shellArg(obj))
		})
	}
}

// The reviewers' exact shapes: Fable's (0755/0644 objects, user:4242:rwx,
// group r-x, mask rwx) and Claude's (0775/0664 objects with a named
// writer); both show group write and are refused.
func TestHomeCheck_POSIXACLReviewerShapesRefused(t *testing.T) {
	for _, tc := range []struct {
		name        string
		dir, file   os.FileMode
		uid         uint32
		group, mask uint16
	}{
		{"fable 0755 user:4242:rwx", 0o755, 0o644, 4242, 5, 7},
		{"claude 0775 user:nobody:rwx", 0o775, 0o664, 65534, 7, 7},
	} {
		for _, layout := range []string{"home", "config.toml", "ancestor"} {
			t.Run(tc.name+"/"+layout, func(t *testing.T) {
				setupHome(t)
				var home, obj string
				switch layout {
				case "home":
					home = mkdirMode(t, filepath.Join(t.TempDir(), "deck"), tc.dir)
					obj = home
				case "config.toml":
					home = mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
					obj = writeMode(t, filepath.Join(home, "config.toml"), "", tc.file)
				case "ancestor":
					obj = mkdirMode(t, filepath.Join(t.TempDir(), "work"), tc.dir)
					home = mkdirMode(t, filepath.Join(obj, "deck"), 0o700)
				}
				mask := tc.mask
				if layout == "config.toml" {
					mask &^= 1
				}
				setPOSIXACL(t, obj, posixACL(tc.uid, tc.group, mask))
				wantHomeRefused(t, home, "chmod g-w "+shellArg(obj))
			})
		}
	}
}

// Control: a named entry the mask strips of write grants nothing (the
// effective rights are entry AND mask), and the mode still reads 0700:
// accepted.
func TestHomeCheck_POSIXACLMaskedWriterAccepted(t *testing.T) {
	for layout, build := range aclLayouts {
		t.Run(layout, func(t *testing.T) {
			setupHome(t)
			home, obj, _ := build(t)
			if mode := setPOSIXACL(t, obj, posixACL(65534, 0, 0)); mode&0o077 != 0 {
				t.Fatalf("precondition: mode %04o, want no group or other bits", mode)
			}
			wantHomeAccepted(t, home)
		})
	}
}

// The same with the real tools: setfacl -m u:nobody:rwx on a 0700 home, and
// a home made by mkdir (0775 asked) under a parent with a default ACL
// (setfacl -d), which ignores the umask and inherits the entry. A missing
// home agent-deck creates itself under that parent is 0700: the mask is
// empty, nobody else can write, and it is accepted.
func TestHomeCheck_SetfaclNamedWriterRefused(t *testing.T) {
	setfacl, err := exec.LookPath("setfacl")
	if err != nil {
		t.Skip("setfacl not installed")
	}
	run := func(t *testing.T, args ...string) {
		t.Helper()
		if out, err := exec.Command(setfacl, args...).CombinedOutput(); err != nil {
			if strings.Contains(string(out), "not supported") {
				t.Skipf("no ACLs here: %s", out)
			}
			t.Fatalf("setfacl %v: %v: %s", args, err, out)
		}
	}
	t.Run("setfacl -m on the home", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		run(t, "-m", "u:nobody:rwx", home)
		wantHomeRefused(t, home, "chmod g-w "+shellArg(home))
	})
	t.Run("setfacl -m on config.toml", func(t *testing.T) {
		setupHome(t)
		home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
		cfg := writeMode(t, filepath.Join(home, "config.toml"), "", 0o600)
		run(t, "-m", "u:nobody:rw", cfg)
		wantHomeRefused(t, home, "chmod g-w "+shellArg(cfg))
	})
	t.Run("default ACL inherited by mkdir", func(t *testing.T) {
		setupHome(t)
		parent := mkdirMode(t, filepath.Join(t.TempDir(), "work"), 0o700)
		run(t, "-d", "-m", "u:nobody:rwx", parent)
		home := filepath.Join(parent, "deck")
		if err := os.Mkdir(home, 0o775); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(home, 0o700) })
		wantHomeRefused(t, home, "chmod g-w "+shellArg(home))
	})
	t.Run("home agent-deck creates under a default ACL", func(t *testing.T) {
		setupHome(t)
		parent := mkdirMode(t, filepath.Join(t.TempDir(), "work"), 0o700)
		run(t, "-d", "-m", "u:nobody:rwx", parent)
		home := filepath.Join(parent, "deck")
		wantHomeAccepted(t, home)
		if info, err := os.Stat(home); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("created home: %v, %v; want mode 0700", info, err)
		}
	})
}

// nfs4ACE is one NFSv4 ACL entry.
type nfs4ACE struct {
	typ, flag, mask uint32
	who             string
}

// nfs4ACL encodes aces in the XDR form of system.nfs4_acl.
func nfs4ACL(aces ...nfs4ACE) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(aces)))
	for _, a := range aces {
		b = binary.BigEndian.AppendUint32(b, a.typ)
		b = binary.BigEndian.AppendUint32(b, a.flag)
		b = binary.BigEndian.AppendUint32(b, a.mask)
		b = binary.BigEndian.AppendUint32(b, uint32(len(a.who)))
		b = append(b, a.who...)
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
	}
	return b
}

const (
	aceAllow, aceDeny = 0, 1
	aceRead           = 0x1 | 0x20 | 0x80 | 0x20000 | 0x100000 // READ_DATA, EXECUTE, READ_ATTRIBUTES, READ_ACL, SYNCHRONIZE
	aceWriteData      = 0x2
	aceAll            = 0x1f01ff
)

// ownerOnlyNFS4 is what knfsd shows for a 0700 object.
var ownerOnlyNFS4 = nfs4ACL(
	nfs4ACE{aceAllow, 0, aceAll, "OWNER@"},
	nfs4ACE{aceDeny, 0x40, aceAll &^ (0x80 | 0x20000 | 0x100000), "GROUP@"},
	nfs4ACE{aceAllow, 0, 0x80 | 0x20000 | 0x100000, "EVERYONE@"},
)

func TestNFS4WriteGrant(t *testing.T) {
	for _, tc := range []struct {
		name    string
		acl     []byte
		who     string
		wantErr bool
	}{
		{"owner only (knfsd 0700)", ownerOnlyNFS4, "", false},
		{"everyone may read", nfs4ACL(nfs4ACE{aceAllow, 0, aceRead, "EVERYONE@"}), "", false},
		{"empty", nfs4ACL(), "", false},
		{"everyone may write", nfs4ACL(nfs4ACE{aceAllow, 0, aceWriteData, "EVERYONE@"}), "EVERYONE@", false},
		{"named user may append", nfs4ACL(nfs4ACE{aceAllow, 0, 0x4, "bob@example.com"}), "bob@example.com", false},
		{"group may delete children", nfs4ACL(nfs4ACE{aceAllow, 0x40, 0x40, "GROUP@"}), "GROUP@", false},
		{"named user may change the ACL", nfs4ACL(nfs4ACE{aceAllow, 0, 0x40000, "bob"}), "bob", false},
		{"inherit-only write counts", nfs4ACL(nfs4ACE{aceAllow, 0x1 | 0x8, aceWriteData, "bob"}), "bob", false},
		{"write after owner entry", nfs4ACL(nfs4ACE{aceAllow, 0, aceAll, "OWNER@"}, nfs4ACE{aceAllow, 0, aceWriteData, "bob"}), "bob", false},
		{"deny write is no grant", nfs4ACL(nfs4ACE{aceDeny, 0, aceWriteData, "EVERYONE@"}), "", false},
		{"audit entry is no grant", nfs4ACL(nfs4ACE{2, 0, aceWriteData, "EVERYONE@"}), "", false},
		{"truncated", nfs4ACL(nfs4ACE{aceAllow, 0, aceWriteData, "bob"})[:10], "", true},
		{"count too large", binary.BigEndian.AppendUint32(nil, 1<<30), "", true},
		{"who past the end", append(binary.BigEndian.AppendUint32(nil, 1), make([]byte, 12)...)[:16], "", true},
		{"trailing bytes", append(ownerOnlyNFS4, 0, 0, 0, 0), "", true},
		{"nothing", nil, "", true},
	} {
		who, err := nfs4WriteGrant(tc.acl)
		if who != tc.who || (err != nil) != tc.wantErr {
			t.Errorf("%s: nfs4WriteGrant = %q, %v; want %q, error %t", tc.name, who, err, tc.who, tc.wantErr)
		}
	}
}

// fakeXattrs makes homeGetxattr answer from attrs for the objects named
// (by identity, so a path and an open file agree); every other object has
// no ACL attribute. It records whether an open file was asked.
func fakeXattrs(t *testing.T, attrs map[string]map[string][]byte, errs map[string]error) (askedByFile *bool) {
	t.Helper()
	byID := map[fileID]map[string][]byte{}
	errByID := map[fileID]error{}
	for p, a := range attrs {
		byID[statIDNoFollow(t, p)] = a
	}
	for p, e := range errs {
		errByID[statIDNoFollow(t, p)] = e
	}
	asked := new(bool)
	prev := homeGetxattr
	t.Cleanup(func() { homeGetxattr = prev })
	homeGetxattr = func(path string, f *os.File, name string) ([]byte, error) {
		var info os.FileInfo
		var err error
		if f != nil {
			info, err = f.Stat()
		} else {
			info, err = os.Lstat(path)
		}
		if err != nil {
			return nil, err
		}
		id := idOf(info)
		if f != nil && byID[id] != nil {
			*asked = true
		}
		if e, ok := errByID[id]; ok {
			return nil, e
		}
		if v, ok := byID[id][name]; ok {
			return v, nil
		}
		return nil, syscall.EOPNOTSUPP
	}
	return asked
}

func statIDNoFollow(t *testing.T, p string) fileID {
	t.Helper()
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return idOf(info)
}

// An NFSv4 ACL does not show in the mode bits: a 0700 home, 0600
// config.toml or 0700 ancestor whose ACL lets another account write is
// refused, naming who; an ACL that cannot be read is refused; an owner-only
// one is accepted.
func TestHomeCheck_NFS4ACLWriterRefused(t *testing.T) {
	grant := nfs4ACL(nfs4ACE{aceAllow, 0, aceAll, "OWNER@"}, nfs4ACE{aceAllow, 0, aceWriteData, "bob@example.com"})
	for layout, build := range aclLayouts {
		t.Run(layout+"/named writer", func(t *testing.T) {
			setupHome(t)
			home, obj, _ := build(t)
			fakeXattrs(t, map[string]map[string][]byte{obj: {xattrNFS4ACL: grant}}, nil)
			wantHomeRefused(t, home, "has an ACL that lets bob@example.com write it")
		})
		t.Run(layout+"/zfs nfsv4 xattr", func(t *testing.T) {
			setupHome(t)
			home, obj, _ := build(t)
			fakeXattrs(t, map[string]map[string][]byte{obj: {xattrNFS4ACLXDR: nfs4ACL(nfs4ACE{aceAllow, 0, aceWriteData, "EVERYONE@"})}}, nil)
			wantHomeRefused(t, home, "lets EVERYONE@ write it")
		})
		t.Run(layout+"/owner only", func(t *testing.T) {
			setupHome(t)
			home, obj, _ := build(t)
			fakeXattrs(t, map[string]map[string][]byte{obj: {xattrNFS4ACL: ownerOnlyNFS4}}, nil)
			wantHomeAccepted(t, home)
		})
		t.Run(layout+"/unparsable", func(t *testing.T) {
			setupHome(t)
			home, obj, _ := build(t)
			fakeXattrs(t, map[string]map[string][]byte{obj: {xattrNFS4ACL: {0, 0, 0, 9}}}, nil)
			wantHomeRefused(t, home, "cannot read its ACL")
		})
		t.Run(layout+"/richacl", func(t *testing.T) {
			setupHome(t)
			home, obj, _ := build(t)
			fakeXattrs(t, map[string]map[string][]byte{obj: {xattrRichACL: {1}}}, nil)
			wantHomeRefused(t, home, "cannot read its ACL")
		})
		t.Run(layout+"/read error", func(t *testing.T) {
			setupHome(t)
			home, obj, _ := build(t)
			fakeXattrs(t, nil, map[string]error{obj: syscall.EIO})
			wantHomeRefused(t, home, "cannot read its ACL")
		})
	}
}

// OpenHomeFile judges the ACL of the file it opened (fgetxattr): an NFSv4
// write grant put on config.toml after the home check is refused.
func TestOpenHomeFile_JudgesTheOpenedFilesACL(t *testing.T) {
	setupHome(t)
	home := mkdirMode(t, filepath.Join(t.TempDir(), "deck"), 0o700)
	cfg := writeMode(t, filepath.Join(home, "config.toml"), "x", 0o600)
	t.Setenv(HomeEnv, home)
	var asked *bool
	afterHomeCheckHook = func() {
		asked = fakeXattrs(t, map[string]map[string][]byte{cfg: {xattrNFS4ACL: nfs4ACL(nfs4ACE{aceAllow, 0, aceWriteData, "bob"})}}, nil)
	}
	t.Cleanup(func() { afterHomeCheckHook = nil })
	f, err := OpenHomeFile("config.toml")
	if err == nil {
		_ = f.Close()
		t.Fatal("OpenHomeFile() opened a config.toml another user may write by ACL; want a refusal")
	}
	if !strings.Contains(err.Error(), "lets bob write it") {
		t.Fatalf("OpenHomeFile() error = %v; want the ACL refusal", err)
	}
	if asked == nil || !*asked {
		t.Fatal("OpenHomeFile() did not read the ACL from the opened file")
	}
}

// The real reader on this filesystem: a plain file has no NFSv4 ACL or
// richacl, so nothing is granted and nothing fails.
func TestACLWriteGrant_RealFilesystem(t *testing.T) {
	p := writeMode(t, filepath.Join(t.TempDir(), "f"), "", 0o600)
	if who, err := aclWriteGrant(p, nil); who != "" || err != nil {
		t.Fatalf("aclWriteGrant(%s) = %q, %v; want none", p, who, err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if who, err := aclWriteGrant(p, f); who != "" || err != nil {
		t.Fatalf("aclWriteGrant(fd) = %q, %v; want none", who, err)
	}
}
