//go:build !windows

package git

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestProcessWorktreeInclude_SkipsUnixSocketInDirectory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pattern string
	}{
		{name: "directory_pattern_copyDirInto", pattern: "d\n"},
		{name: "entry_pattern_copyEntry", pattern: "d/\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Keep the socket path short for macOS's 104-byte sun_path limit.
			baseDir, err := os.MkdirTemp("", "wtinc-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(baseDir) })

			repoDir := filepath.Join(baseDir, "r")
			if err := os.MkdirAll(repoDir, 0o755); err != nil {
				t.Fatal(err)
			}
			initGitRepo(t, repoDir)

			writeFile(t, filepath.Join(repoDir, ".gitignore"), "d/\n")
			writeFile(t, filepath.Join(repoDir, ".worktreeinclude"), tc.pattern)
			gitAdd(t, repoDir, ".gitignore")
			gitAdd(t, repoDir, ".worktreeinclude")
			gitCommit(t, repoDir, "setup")

			srcDir := filepath.Join(repoDir, "d")
			if err := os.MkdirAll(srcDir, 0o755); err != nil {
				t.Fatal(err)
			}
			// Name the socket so ReadDir visits it before the sibling regular file.
			sockPath := filepath.Join(srcDir, "a.sock")
			ln, err := net.Listen("unix", sockPath)
			if err != nil {
				t.Skipf("unix socket listen failed: %v", err)
			}
			defer ln.Close()

			writeFile(t, filepath.Join(srcDir, "z.txt"), "kept")

			worktreeDir := t.TempDir()
			var stderr bytes.Buffer
			if err := ProcessWorktreeInclude(repoDir, worktreeDir, &stderr); err != nil {
				t.Fatalf("ProcessWorktreeInclude: %v", err)
			}
			if stderr.Len() != 0 {
				t.Errorf("unexpected stderr: %q", stderr.String())
			}
			got, err := os.ReadFile(filepath.Join(worktreeDir, "d", "z.txt"))
			if err != nil || string(got) != "kept" {
				t.Fatalf("sibling file after unix socket not copied: got=%q err=%v", got, err)
			}
			if _, err := os.Lstat(filepath.Join(worktreeDir, "d", "a.sock")); !os.IsNotExist(err) {
				t.Errorf("unix socket should not be copied into worktree, lstat err=%v", err)
			}
		})
	}
}

func TestProcessWorktreeInclude_SkipsFIFO(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)

	writeFile(t, filepath.Join(repoDir, ".gitignore"), "d/\n.pipe\n.env\n")
	writeFile(t, filepath.Join(repoDir, ".worktreeinclude"), "d/\n.pipe\n.env\n")
	gitAdd(t, repoDir, ".gitignore")
	gitAdd(t, repoDir, ".worktreeinclude")
	gitCommit(t, repoDir, "setup")

	srcDir := filepath.Join(repoDir, "d")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dirFIFO := filepath.Join(srcDir, "a.fifo")
	if err := syscall.Mkfifo(dirFIFO, 0o600); err != nil {
		t.Skipf("mkfifo not supported: %v", err)
	}
	topFIFO := filepath.Join(repoDir, ".pipe")
	if err := syscall.Mkfifo(topFIFO, 0o600); err != nil {
		t.Skipf("mkfifo not supported: %v", err)
	}
	writeFile(t, filepath.Join(srcDir, "z.txt"), "from-dir")
	writeFile(t, filepath.Join(repoDir, ".env"), "TOP=1")

	worktreeDir := t.TempDir()
	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- ProcessWorktreeInclude(repoDir, worktreeDir, &stderr)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ProcessWorktreeInclude: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ProcessWorktreeInclude hung trying to open a FIFO")
	}

	if stderr.Len() != 0 {
		t.Errorf("unexpected stderr: %q", stderr.String())
	}
	if got, err := os.ReadFile(filepath.Join(worktreeDir, "d", "z.txt")); err != nil || string(got) != "from-dir" {
		t.Fatalf("d/z.txt not copied: got=%q err=%v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(worktreeDir, ".env")); err != nil || string(got) != "TOP=1" {
		t.Fatalf(".env not copied: got=%q err=%v", got, err)
	}
	for _, skipped := range []string{filepath.Join(worktreeDir, "d", "a.fifo"), filepath.Join(worktreeDir, ".pipe")} {
		if _, err := os.Lstat(skipped); !os.IsNotExist(err) {
			t.Errorf("FIFO %s should not be copied into worktree, lstat err=%v", skipped, err)
		}
	}
}
