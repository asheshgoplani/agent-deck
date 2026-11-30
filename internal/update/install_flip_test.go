package update

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// writeOldBinary puts a stand-in "old" binary under a temp dir.
func writeOldBinary(t *testing.T) string {
	t.Helper()
	execPath := filepath.Join(t.TempDir(), "agent-deck")
	if err := os.WriteFile(execPath, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return execPath
}

// The self-update records the moment it renames the new binary over the
// old one, and where: the macOS update log had only the binary's mtime to
// say when a CLI was flipped. Runs on any OS: the flip code is not
// build-tagged.
func TestInstallSelfUpdateBinary_RecordsFlipPathAndTime(t *testing.T) {
	execPath := writeOldBinary(t)

	before := time.Now()
	flip, ok, err := CaptureInstallFlip(func() error {
		return installSelfUpdateBinary(execPath, []byte("new"))
	})
	after := time.Now()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("a successful install must record its flip")
	}
	if flip.Path != execPath {
		t.Errorf("flip path = %q, want %q", flip.Path, execPath)
	}
	if flip.At.Before(before) || flip.At.After(after) {
		t.Errorf("flip time %v outside the install [%v, %v]", flip.At, before, after)
	}
	if _, ok, _ := CaptureInstallFlip(func() error { return nil }); ok {
		t.Error("a later capture must not report an earlier attempt's flip")
	}
}

// A failed install never flipped, so it records nothing. The rename is
// what fails here (the target is a non-empty directory): the new binary is
// staged, but nothing was replaced.
func TestInstallSelfUpdateBinary_FailedInstallRecordsNoFlip(t *testing.T) {
	execPath := filepath.Join(t.TempDir(), "agent-deck")
	if err := os.MkdirAll(filepath.Join(execPath, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	flip, ok, err := CaptureInstallFlip(func() error {
		return installSelfUpdateBinary(execPath, []byte("new"))
	})
	if err == nil {
		t.Fatal("renaming over a non-empty directory must fail")
	}
	if ok {
		t.Errorf("failed install recorded flip %+v", flip)
	}
}

// A flip made outside any capture belongs to no attempt: the next capture
// must not report it.
func TestCaptureInstallFlip_IgnoresFlipOutsideCapture(t *testing.T) {
	if err := installSelfUpdateBinary(writeOldBinary(t), []byte("new")); err != nil {
		t.Fatal(err)
	}
	if flip, ok, _ := CaptureInstallFlip(func() error { return nil }); ok {
		t.Errorf("capture reported flip %+v made before it started", flip)
	}
}

// Two attempts in one process: B starts while A has flipped but not yet
// returned. Each must get its own flip, never the other's (and never
// none): a process-wide "last flip" let B clear or take A's.
func TestCaptureInstallFlip_ConcurrentAttemptsKeepTheirOwnFlip(t *testing.T) {
	pathA, pathB := writeOldBinary(t), writeOldBinary(t)

	aFlipped := make(chan struct{})
	bDone := make(chan struct{})
	var wg sync.WaitGroup
	var flipA, flipB InstallFlip
	var okA, okB bool
	var errA, errB error
	var signalA sync.Once
	markAFlipped := func() { signalA.Do(func() { close(aFlipped) }) }

	wg.Add(2)
	go func() {
		defer wg.Done()
		defer markAFlipped() // never leave B waiting if A failed early
		flipA, okA, errA = CaptureInstallFlip(func() error {
			if err := installSelfUpdateBinary(pathA, []byte("new-a")); err != nil {
				return err
			}
			markAFlipped()
			// Give B the chance to run its whole attempt before A returns.
			select {
			case <-bDone:
			case <-time.After(300 * time.Millisecond):
			}
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		defer close(bDone)
		<-aFlipped
		flipB, okB, errB = CaptureInstallFlip(func() error {
			return installSelfUpdateBinary(pathB, []byte("new-b"))
		})
	}()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent captures did not finish")
	}

	if errA != nil || errB != nil {
		t.Fatalf("install errors: A=%v B=%v", errA, errB)
	}
	if !okA || flipA.Path != pathA {
		t.Errorf("attempt A got flip %+v ok=%v, want path %q", flipA, okA, pathA)
	}
	if !okB || flipB.Path != pathB {
		t.Errorf("attempt B got flip %+v ok=%v, want path %q", flipB, okB, pathB)
	}
}

// The other interleaving: B starts before A has flipped. A's flip must
// still be A's, so B waits for A's whole attempt instead of running beside
// it (both would otherwise be "the running capture" at once).
func TestCaptureInstallFlip_AttemptStartedDuringAnotherWaits(t *testing.T) {
	pathA, pathB := writeOldBinary(t), writeOldBinary(t)

	aStarted := make(chan struct{})
	bInside := make(chan struct{})
	aFlipped := make(chan struct{})
	var onceA, onceB sync.Once
	markAFlipped := func() { onceA.Do(func() { close(aFlipped) }) }
	markBInside := func() { onceB.Do(func() { close(bInside) }) }
	var wg sync.WaitGroup
	var flipA, flipB InstallFlip
	var okA, okB bool
	var errA, errB error

	wg.Add(2)
	go func() {
		defer wg.Done()
		defer markAFlipped()
		flipA, okA, errA = CaptureInstallFlip(func() error {
			close(aStarted)
			// B gets inside its own attempt here unless it has to wait.
			select {
			case <-bInside:
			case <-time.After(300 * time.Millisecond):
			}
			err := installSelfUpdateBinary(pathA, []byte("new-a"))
			markAFlipped()
			return err
		})
	}()
	go func() {
		defer wg.Done()
		defer markBInside()
		<-aStarted
		flipB, okB, errB = CaptureInstallFlip(func() error {
			markBInside()
			select {
			case <-aFlipped:
			case <-time.After(5 * time.Second):
			}
			return installSelfUpdateBinary(pathB, []byte("new-b"))
		})
	}()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent captures did not finish")
	}

	if errA != nil || errB != nil {
		t.Fatalf("install errors: A=%v B=%v", errA, errB)
	}
	if !okA || flipA.Path != pathA {
		t.Errorf("attempt A got flip %+v ok=%v, want path %q", flipA, okA, pathA)
	}
	if !okB || flipB.Path != pathB {
		t.Errorf("attempt B got flip %+v ok=%v, want path %q", flipB, okB, pathB)
	}
}
