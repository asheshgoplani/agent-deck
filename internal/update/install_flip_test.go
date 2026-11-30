package update

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The self-update records the moment it renames the new binary over the
// old one, and where: the macOS update log had only the binary's mtime to
// say when a CLI was flipped. Runs on any OS: the flip code is not
// build-tagged.
func TestInstallSelfUpdateBinary_RecordsFlipPathAndTime(t *testing.T) {
	TakeInstallFlip() // drop anything an earlier test left
	execPath := filepath.Join(t.TempDir(), "agent-deck")
	if err := os.WriteFile(execPath, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}

	before := time.Now()
	if err := installSelfUpdateBinary(execPath, []byte("new")); err != nil {
		t.Fatal(err)
	}
	after := time.Now()

	flip, ok := TakeInstallFlip()
	if !ok {
		t.Fatal("a successful install must record its flip")
	}
	if flip.Path != execPath {
		t.Errorf("flip path = %q, want %q", flip.Path, execPath)
	}
	if flip.At.Before(before) || flip.At.After(after) {
		t.Errorf("flip time %v outside the install [%v, %v]", flip.At, before, after)
	}
	if _, ok := TakeInstallFlip(); ok {
		t.Error("TakeInstallFlip must clear the recorded flip")
	}
}

// A failed install never flipped, so it records nothing. The rename is
// what fails here (the target is a non-empty directory): the new binary is
// staged, but nothing was replaced.
func TestInstallSelfUpdateBinary_FailedInstallRecordsNoFlip(t *testing.T) {
	TakeInstallFlip()
	execPath := filepath.Join(t.TempDir(), "agent-deck")
	if err := os.MkdirAll(filepath.Join(execPath, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installSelfUpdateBinary(execPath, []byte("new")); err == nil {
		t.Fatal("renaming over a non-empty directory must fail")
	}
	if flip, ok := TakeInstallFlip(); ok {
		t.Errorf("failed install recorded flip %+v", flip)
	}
}
