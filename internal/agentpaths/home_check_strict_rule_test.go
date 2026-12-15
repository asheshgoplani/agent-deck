//go:build unix

package agentpaths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// modeInfo is an os.FileInfo with only a mode, for the mode-bit rule.
type modeInfo os.FileMode

func (m modeInfo) Name() string       { return "x" }
func (m modeInfo) Size() int64        { return 0 }
func (m modeInfo) Mode() os.FileMode  { return os.FileMode(m) }
func (m modeInfo) ModTime() time.Time { return time.Time{} }
func (m modeInfo) IsDir() bool        { return os.FileMode(m).IsDir() }
func (m modeInfo) Sys() any           { return nil }

// The mode-bit rule on its own: any group or world write bit refuses, with
// the fix on the very path; nothing else in the mode does. With a POSIX ACL
// the group bits are the ACL mask, so this is also where a named ACL entry
// with write is caught (see home_check_acl_linux_test.go).
func TestCheckNotWritableByOthers_ModeBits(t *testing.T) {
	obj := writeMode(t, filepath.Join(t.TempDir(), "config.toml"), "", 0o600)
	for _, tc := range []struct {
		mode os.FileMode
		want string // "" = accepted
	}{
		{0o700, ""}, {0o600, ""}, {0o755, ""}, {0o750, ""}, {0o644, ""}, {0o444, ""},
		{0o770, "group-writable (mode 0770)"}, {0o720, "group-writable"}, {0o660, "group-writable"},
		{0o620, "chmod g-w " + shellArg(obj)},
		{0o702, "world-writable (mode 0702)"}, {0o777, "world-writable"},
		{0o666, "chmod go-w " + shellArg(obj)},
	} {
		err := checkNotWritableByOthers("thing", obj, obj, nil, modeInfo(tc.mode), "risk")
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("mode %04o: %v; want accepted", tc.mode, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("mode %04o: %v; want an error naming %q", tc.mode, err, tc.want)
		case err != nil && strings.Contains(err.Error(), "private group"):
			t.Errorf("mode %04o: %v still mentions the private group", tc.mode, err)
		}
	}
}

// Every writable directory on the way is named in one refusal, so a single
// chmod fixes them all (a umask-002 user often has several).
func TestHomeCheck_NamesEveryWritableAncestor(t *testing.T) {
	setupHome(t)
	root := t.TempDir()
	a := mkdirMode(t, filepath.Join(root, "a"), 0o775)
	b := mkdirMode(t, filepath.Join(a, "b"), 0o755)
	c := mkdirMode(t, filepath.Join(b, "c"), 0o775)
	home := mkdirMode(t, filepath.Join(c, "deck"), 0o700)
	wantHomeRefused(t, home, "chmod g-w "+shellArg(a)+" "+shellArg(c))
	// World write anywhere makes it go-w.
	mkdirMode(t, c, 0o777)
	wantHomeRefused(t, home, "chmod go-w "+shellArg(a)+" "+shellArg(c))
	// Fixed: accepted.
	mkdirMode(t, a, 0o755)
	mkdirMode(t, c, 0o700)
	wantHomeAccepted(t, home)
}

// A path with a space or quote is printed so the fix can be pasted.
func TestShellArg(t *testing.T) {
	for in, want := range map[string]string{
		"/a/b-c_d.e":  "/a/b-c_d.e",
		"/a/par ent":  "'/a/par ent'",
		"/a/it's":     `'/a/it'\''s'`,
		"/a/$HOME":    "'/a/$HOME'",
		"/a/b\x01c":   `"/a/b\x01c"`,
		"/a/naïve/ok": "'/a/naïve/ok'",
	} {
		if got := shellArg(in); got != want {
			t.Errorf("shellArg(%q) = %s; want %s", in, got, want)
		}
	}
}
