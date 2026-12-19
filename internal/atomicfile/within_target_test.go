package atomicfile_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// withinFixture builds tmp/proj (the root) and tmp/outside/deep, with
// proj/sdir a symlink to outside/deep. All paths are real (no /tmp alias), so
// a test can compare them with what the kernel resolves.
func withinFixture(t *testing.T, sdirTarget func(proj, deep string) string) (proj, outside string) {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proj = filepath.Join(tmp, "proj")
	outside = filepath.Join(tmp, "outside")
	deep := filepath.Join(outside, "deep")
	for _, d := range []string{proj, deep} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(sdirTarget(proj, deep), filepath.Join(proj, "sdir")); err != nil {
		t.Fatal(err)
	}
	return proj, outside
}

// assertRefusedOutside checks that both CheckWithin and WriteFileWithin refuse
// link with ErrOutsideRoot and that no file appeared at any of the given paths.
func assertRefusedOutside(t *testing.T, proj, link string, mustNotExist ...string) {
	t.Helper()
	if err := atomicfile.CheckWithin(proj, link); !errors.Is(err, atomicfile.ErrOutsideRoot) {
		t.Errorf("CheckWithin = %v, want ErrOutsideRoot", err)
	}
	if err := atomicfile.WriteFileWithin(proj, link, []byte("x"), 0o600); !errors.Is(err, atomicfile.ErrOutsideRoot) {
		t.Errorf("WriteFileWithin = %v, want ErrOutsideRoot", err)
	}
	for _, p := range mustNotExist {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("file created at %s (lstat err %v)", p, err)
		}
	}
}

// An absolute dangling link whose target holds "<symlinked dir>/.." must be
// judged where the kernel resolves it (outside the root), not where a lexical
// clean of the string puts it (inside).
func TestWriteFileWithin_AbsoluteTargetDotDotThroughSymlinkedDir(t *testing.T) {
	proj, outside := withinFixture(t, func(_, deep string) string { return deep })
	link := filepath.Join(proj, ".mcp.json")
	if err := os.Symlink(proj+"/sdir/../escaped.json", link); err != nil {
		t.Fatal(err)
	}
	assertRefusedOutside(t, proj, link,
		filepath.Join(outside, "escaped.json"), filepath.Join(proj, "escaped.json"))
}

// Same, reached through /proc/self/cwd so the link needs no knowledge of
// where the project lives. Linux only: it relies on procfs.
func TestWriteFileWithin_ProcSelfCwdTargetDotDot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc/self/cwd (procfs), Linux only")
	}
	if _, err := os.Stat("/proc/self/cwd"); err != nil {
		t.Skipf("procfs not available: %v", err)
	}
	proj, outside := withinFixture(t, func(_, _ string) string { return filepath.Join("..", "outside", "deep") })
	t.Chdir(proj)
	link := filepath.Join(proj, ".mcp.json")
	if err := os.Symlink("/proc/self/cwd/sdir/../escaped.json", link); err != nil {
		t.Fatal(err)
	}
	assertRefusedOutside(t, proj, link,
		filepath.Join(outside, "escaped.json"), filepath.Join(proj, "escaped.json"))
}

// A relative dangling link whose target holds "<symlinked dir>/.." must not be
// collapsed lexically either: the kernel puts it outside the root.
func TestWriteFileWithin_RelativeTargetDotDotThroughSymlinkedDir(t *testing.T) {
	proj, outside := withinFixture(t, func(_, deep string) string { return deep })
	link := filepath.Join(proj, ".mcp.json")
	if err := os.Symlink("sdir/../escaped.json", link); err != nil {
		t.Fatal(err)
	}
	assertRefusedOutside(t, proj, link,
		filepath.Join(outside, "escaped.json"), filepath.Join(proj, "escaped.json"))
}

// The in-root twin of the cases above: the symlinked dir stays inside the
// root, so the write is allowed and lands where the kernel resolves the link,
// readable back through it.
func TestWriteFileWithin_TargetDotDotThroughSymlinkedDirInsideRoot(t *testing.T) {
	for name, target := range map[string]func(proj string) string{
		"relative": func(string) string { return "sdir/../inside.json" },
		"absolute": func(proj string) string { return proj + "/sdir/../inside.json" },
	} {
		t.Run(name, func(t *testing.T) {
			proj, _ := withinFixture(t, func(proj, _ string) string { return filepath.Join(proj, "real", "sub") })
			if err := os.MkdirAll(filepath.Join(proj, "real", "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(proj, ".mcp.json")
			if err := os.Symlink(target(proj), link); err != nil {
				t.Fatal(err)
			}
			if err := atomicfile.WriteFileWithin(proj, link, []byte("in"), 0o600); err != nil {
				t.Fatalf("WriteFileWithin: %v", err)
			}
			if got, err := os.ReadFile(link); err != nil || string(got) != "in" {
				t.Fatalf("read back through link = %q, %v", got, err)
			}
			if _, err := os.Lstat(filepath.Join(proj, "real", "inside.json")); err != nil {
				t.Fatalf("not written at the kernel's target: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(proj, "inside.json")); !os.IsNotExist(err) {
				t.Fatalf("stray file at the lexically collapsed path (err %v)", err)
			}
			if err := atomicfile.WriteFile(link, []byte("wf"), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			if got, err := os.ReadFile(link); err != nil || string(got) != "wf" {
				t.Fatalf("WriteFile read back through link = %q, %v", got, err)
			}
		})
	}
}

// ".." after a directory that does not exist has no kernel meaning (the
// kernel would fail with ENOENT); it is refused rather than cleaned away.
func TestWriteFileWithin_RefusesDotDotAfterMissingDir(t *testing.T) {
	proj, _ := withinFixture(t, func(_, deep string) string { return deep })
	link := filepath.Join(proj, ".mcp.json")
	if err := os.Symlink("nodir/../x.json", link); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.WriteFileWithin(proj, link, []byte("x"), 0o600); err == nil {
		t.Fatal("WriteFileWithin succeeded through a missing dir and ..")
	}
	for _, p := range []string{filepath.Join(proj, "nodir"), filepath.Join(proj, "x.json")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("created %s (lstat err %v)", p, err)
		}
	}
}
