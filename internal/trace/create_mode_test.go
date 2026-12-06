package trace

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A new trace.db (and its WAL side files) is private from the first byte:
// it is created 0600 before the schema is written, not chmodded after, so
// another user never gets a window to open it, whatever the umask.
func TestOpenCreatesPrivateFileBeforeSchema(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
	path := filepath.Join(t.TempDir(), "trace.db")
	var modes []os.FileMode
	beforeMigrateHook = func() {
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			if info, err := os.Stat(p); err == nil {
				modes = append(modes, info.Mode().Perm())
			}
		}
	}
	t.Cleanup(func() { beforeMigrateHook = nil })
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(modes) == 0 {
		t.Fatal("trace.db did not exist before migration")
	}
	for _, m := range modes {
		if m != 0o600 {
			t.Fatalf("before migration the trace.db files have modes %v, want 0600", modes)
		}
	}
}
