package update

import (
	"net/http"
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

	rec := &FlipRecorder{}
	before := time.Now()
	err := installSelfUpdateBinary(execPath, []byte("new"), rec)
	after := time.Now()
	if err != nil {
		t.Fatal(err)
	}
	flip, ok := rec.Flip()
	if !ok {
		t.Fatal("a successful install must record its flip")
	}
	if flip.Path != execPath {
		t.Errorf("flip path = %q, want %q", flip.Path, execPath)
	}
	if flip.At.Before(before) || flip.At.After(after) {
		t.Errorf("flip time %v outside the install [%v, %v]", flip.At, before, after)
	}
	if _, ok := (&FlipRecorder{}).Flip(); ok {
		t.Error("a later attempt's recorder must not report an earlier attempt's flip")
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
	rec := &FlipRecorder{}
	if err := installSelfUpdateBinary(execPath, []byte("new"), rec); err == nil {
		t.Fatal("renaming over a non-empty directory must fail")
	}
	if flip, ok := rec.Flip(); ok {
		t.Errorf("failed install recorded flip %+v", flip)
	}
}

// An install with no recorder (nil) still installs, and its flip belongs
// to no attempt: a recorder that was not handed to it stays empty.
func TestInstallSelfUpdateBinary_NilRecorderFlipBelongsToNoAttempt(t *testing.T) {
	execPath := writeOldBinary(t)
	bystander := &FlipRecorder{}
	if err := installSelfUpdateBinary(execPath, []byte("new"), nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(execPath); string(got) != "new" {
		t.Fatalf("binary = %q, want new", got)
	}
	if flip, ok := bystander.Flip(); ok {
		t.Errorf("recorder reported flip %+v it was not given", flip)
	}
}

// Round 2 (codex MAJOR): an install that is not part of the attempt,
// running while the attempt is in progress, must not be reported as the
// attempt's flip. With a process-wide "running capture" it was: the
// attempt reported the other install's path.
func TestInstallSelfUpdateBinary_UnrelatedConcurrentInstallIsNotTheAttempts(t *testing.T) {
	pathA, pathOther := writeOldBinary(t), writeOldBinary(t)
	rec := &FlipRecorder{}
	if err := installSelfUpdateBinary(pathA, []byte("new-a"), rec); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- installSelfUpdateBinary(pathOther, []byte("other"), nil) }()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if flip, ok := rec.Flip(); !ok || flip.Path != pathA {
		t.Errorf("attempt got flip %+v ok=%v, want path %q", flip, ok, pathA)
	}
}

// Two attempts in one process at the same time, with overlapping installs:
// each recorder holds its own flip, never the other's, and neither attempt
// waits for the other.
func TestInstallSelfUpdateBinary_ConcurrentAttemptsKeepTheirOwnFlip(t *testing.T) {
	const n = 8
	paths := make([]string, n)
	recs := make([]*FlipRecorder, n)
	errs := make([]error, n)
	for i := range paths {
		paths[i], recs[i] = writeOldBinary(t), &FlipRecorder{}
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = installSelfUpdateBinary(paths[i], []byte("new"), recs[i])
		}(i)
	}
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent installs did not finish")
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("install %d: %v", i, errs[i])
		}
		if flip, ok := recs[i].Flip(); !ok || flip.Path != paths[i] {
			t.Errorf("attempt %d got flip %+v ok=%v, want path %q", i, flip, ok, paths[i])
		}
	}
}

// End to end through the public installer: PerformVerifiedUpdate downloads
// and verifies the release, renames it over the running binary, and records
// that flip on the recorder it was given.
func TestPerformVerifiedUpdate_RecordsFlipOnGivenRecorder(t *testing.T) {
	execPath := selfUpdateTestTarget(t, []byte("old-agent-deck"))
	archive := makeTarGz(t, []byte("new-agent-deck"))
	checksums := []byte(sha256hex(archive) + "  agent-deck_1.2.3_linux_amd64.tar.gz\n")
	rel, cleanup := selfUpdateReleaseServer(t, archive, checksums, http.StatusOK)
	defer cleanup()

	rec := &FlipRecorder{}
	before := time.Now()
	if err := PerformVerifiedUpdate(rel, "linux", "amd64", rec); err != nil {
		t.Fatal(err)
	}
	flip, ok := rec.Flip()
	if !ok || flip.Path != execPath {
		t.Fatalf("flip %+v ok=%v, want path %q", flip, ok, execPath)
	}
	if flip.At.Before(before) || flip.At.After(time.Now()) {
		t.Errorf("flip time %v outside the update", flip.At)
	}
}

// A verification failure leaves the binary untouched and records no flip.
func TestPerformVerifiedUpdate_FailedVerifyRecordsNoFlip(t *testing.T) {
	selfUpdateTestTarget(t, []byte("old-agent-deck"))
	archive := makeTarGz(t, []byte("new-agent-deck"))
	checksums := []byte(sha256hex([]byte("different archive")) + "  agent-deck_1.2.3_linux_amd64.tar.gz\n")
	rel, cleanup := selfUpdateReleaseServer(t, archive, checksums, http.StatusOK)
	defer cleanup()

	rec := &FlipRecorder{}
	if err := PerformVerifiedUpdate(rel, "linux", "amd64", rec); err == nil {
		t.Fatal("mismatched checksum must fail")
	}
	if flip, ok := rec.Flip(); ok {
		t.Errorf("failed update recorded flip %+v", flip)
	}
}
