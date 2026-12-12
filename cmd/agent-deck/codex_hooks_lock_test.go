package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestCodexHooksCommandsRespectConfigLock(t *testing.T) {
	for _, command := range []string{"install", "uninstall"} {
		t.Run(command, func(t *testing.T) {
			home := t.TempDir()
			codexHome := filepath.Join(home, "codex")
			if err := os.MkdirAll(codexHome, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(codexHome, "config.toml")
			original := "model = \"example\"\n"
			if command == "uninstall" {
				original = codexNotifyLine + "\n" + original
			}
			if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			lock, err := session.AcquireConfigFileLock(path)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Release()
			env := []string{"CODEX_HOME=" + codexHome}
			_, stderr, code := runAgentDeckEnv(t, home, "", env, "codex-hooks", command)
			lock.Release()
			if code == 0 || !strings.Contains(stderr, "locking codex config") {
				t.Fatalf("command ignored lock: %d %s", code, stderr)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != original {
				t.Fatalf("locked config changed: %s %v", data, err)
			}
			_, stderr, code = runAgentDeckEnv(t, home, "", env, "codex-hooks", command)
			if code != 0 {
				t.Fatalf("retry after release failed: %d %s", code, stderr)
			}
		})
	}
}

func TestCodexHooksUninstallWithoutConfigSkipsLock(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, "codex")
	env := []string{"CODEX_HOME=" + codexHome}
	stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "codex-hooks", "uninstall")
	if code != 0 || !strings.Contains(stdout, "No agent-deck Codex hook found") {
		t.Fatalf("uninstall without config: %d %s %s", code, stdout, stderr)
	}
	if _, err := os.Stat(codexHome); !os.IsNotExist(err) {
		t.Fatalf("no-op uninstall created the codex dir: %v", err)
	}
}

// PR 2998 follow-up: the Codex writer lock retry loop must only retry lock
// contention (EWOULDBLOCK/EAGAIN/EINTR) and break immediately on fatal flock
// errors such as ENOLCK instead of burning the full 3 s budget.
func TestAcquireCodexWriterLockStopsImmediatelyOnNonContentionError(t *testing.T) {
	attempts := 0
	start := time.Now()
	locked := acquireCodexWriterLock(func() error {
		attempts++
		return syscall.ENOLCK
	}, 3*time.Second, 10*time.Millisecond)
	elapsed := time.Since(start)
	if locked {
		t.Fatal("acquireCodexWriterLock reported locked on ENOLCK")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d on ENOLCK, want 1 (no retry on non-contention error)", attempts)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("elapsed = %v on ENOLCK, want immediate break", elapsed)
	}

	// Contention (EWOULDBLOCK) still retries until acquired.
	attempts = 0
	locked = acquireCodexWriterLock(func() error {
		attempts++
		if attempts < 3 {
			return syscall.EWOULDBLOCK
		}
		return nil
	}, time.Second, 5*time.Millisecond)
	if !locked || attempts != 3 {
		t.Fatalf("contention retry: locked=%v attempts=%d, want true, 3", locked, attempts)
	}
}
