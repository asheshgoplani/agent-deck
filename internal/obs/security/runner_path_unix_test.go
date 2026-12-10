//go:build unix

package security

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Codex r8: probe names were resolved through the inherited PATH, so a
// shadow last/journalctl/lsof earlier in PATH ran with the collector's
// privileges. Names resolve only in the fixed system directories, and the
// command gets that fixed PATH too.
func TestExecRunnerIgnoresInheritedPath(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	shadow := filepath.Join(dir, "obs-shadow-probe")
	if err := os.WriteFile(shadow, []byte("#!/bin/sh\n: > '"+marker+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := (ExecRunner{}).Run(context.Background(), "obs-shadow-probe"); err == nil {
		t.Error("a name found only in the inherited PATH must not run")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the shadow executable ran")
	}
	if _, err := (ExecRunner{}).Run(context.Background(), shadow); err == nil {
		t.Error("a path, not a probe name, must not run")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the executable given by path ran")
	}
	const wantPath = "/usr/bin:/bin:/usr/sbin:/sbin"
	out, err := (ExecRunner{}).Run(context.Background(), "sh", "-c", `printf %s "$PATH"`)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != wantPath {
		t.Fatalf("probe PATH: want %q, got %q", wantPath, out)
	}
}
