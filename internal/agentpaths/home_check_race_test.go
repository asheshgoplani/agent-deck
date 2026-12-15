//go:build unix

package agentpaths

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// calledFrom reports whether the caller's stack holds the agentpaths
// function fn (inlined frames included).
func calledFrom(fn string) bool {
	pc := make([]uintptr, 64)
	frames := runtime.CallersFrames(pc[:runtime.Callers(2, pc)])
	for {
		f, more := frames.Next()
		if strings.HasSuffix(f.Function, "agentpaths."+fn) {
			return true
		}
		if !more {
			return false
		}
	}
}

// plantInLastCheck runs plant once, at the first ACL read made while the
// folder a missing home is created in is judged (checkLeftDir): the last
// judgment before the create, so what plant makes appears in the window
// between the check and the create.
func plantInLastCheck(t *testing.T, plant func()) *bool {
	t.Helper()
	planted := false
	onACLRead(t, func() {
		if !planted && calledFrom("checkLeftDir") {
			planted = true
			plant()
		}
	})
	return &planted
}

func wantEmptyDir(t *testing.T, d string) {
	t.Helper()
	ents, err := os.ReadDir(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Errorf("a refused home was still created: %s now holds %v", d, names)
	}
}

// stickyRoot returns a root-owned sticky directory others can write, such
// as /tmp (its real path), or skips.
func stickyRoot(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		t.Skipf("no /tmp: %v", err)
	}
	fi, err := os.Stat(d)
	if err != nil {
		t.Skipf("no /tmp: %v", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 || fi.Mode()&fs.ModeSticky == 0 || fi.Mode().Perm()&0o002 == 0 {
		t.Skipf("%s is not a root-owned, world-writable sticky directory (mode %v)", d, fi.Mode())
	}
	return d
}

// A name that appears at a missing level of the home between the check and
// the create (in a root-owned sticky folder such as /tmp anyone may add it)
// must not be followed: the home is refused and nothing is created where
// the planted link points.
func TestHomeCheck_NamePlantedBeforeCreateIsNotFollowed(t *testing.T) {
	for name, parent := range map[string]func(t *testing.T) string{
		"root-owned sticky dir": stickyRoot,
		"private dir": func(t *testing.T) string {
			return mkdirMode(t, filepath.Join(t.TempDir(), "safe"), 0o700)
		},
	} {
		t.Run(name, func(t *testing.T) {
			setupHome(t)
			parent := parent(t)
			gw := mkdirMode(t, filepath.Join(t.TempDir(), "gw"), 0o777)
			missing := filepath.Join(parent, fmt.Sprintf("agent-deck-race-%d-%d", os.Getpid(), time.Now().UnixNano()))
			t.Cleanup(func() { _ = os.Remove(missing) })
			home := filepath.Join(missing, "x", "deck")
			planted := plantInLastCheck(t, func() {
				if err := os.Symlink(gw, missing); err != nil {
					t.Errorf("planting %s: %v", missing, err)
				}
			})
			t.Setenv(HomeEnv, home)
			err := ValidateHome()
			if !*planted {
				t.Fatal("the link was never planted: the check no longer reads an ACL in checkLeftDir")
			}
			if err == nil {
				t.Errorf("ValidateHome() accepted %s behind a link into a world-writable dir", home)
			}
			wantEmptyDir(t, gw)
		})
	}
}
