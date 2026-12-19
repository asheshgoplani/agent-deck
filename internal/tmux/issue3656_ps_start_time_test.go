package tmux

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakePSStartTime puts a `ps` on PATH that prints a fixed lstart and appends
// one line per run to a log, and makes every /proc/<pid>/stat read fail as
// it does on macOS, so readProcessIdentity takes its `ps` fallback. It
// returns a func that counts the `ps` runs so far.
func fakePSStartTime(t *testing.T, script string) func() int {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "ps.log")
	if script == "" {
		script = "echo \"Fri Dec 18 10:43:10 2026\""
	}
	body := "#!/bin/sh\necho \"$*\" >> \"" + logPath + "\"\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(body), 0o755); err != nil {
		t.Fatalf("writing fake ps: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	prevRead := readProcStatFile
	readProcStatFile = func(int) ([]byte, error) { return nil, os.ErrNotExist }
	t.Cleanup(func() { readProcStatFile = prevRead })

	return func() int {
		data, err := os.ReadFile(logPath)
		if err != nil {
			if os.IsNotExist(err) {
				return 0
			}
			t.Fatalf("reading fake ps log: %v", err)
		}
		return bytes.Count(data, []byte("\n"))
	}
}

// startSleeper starts a live process whose pid no other test has read.
func startSleeper(t *testing.T) int {
	t.Helper()
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("no sleep binary: %v", err)
	}
	cmd := exec.Command(sleepBin, "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting sleeper: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// TestProcessStartTime_PSFallbackReadOncePerLiveProcess is the #3656
// regression: the status pass asks ProcessStartTime for a restarted session's
// new process about every 1.9s, and on macOS each ask ran
// `ps -p <pid> -o lstart=`. A live process's start time cannot change, so
// thirty passes (about a minute of one TUI) must run ps once.
func TestProcessStartTime_PSFallbackReadOncePerLiveProcess(t *testing.T) {
	pid := startSleeper(t)
	psRuns := fakePSStartTime(t, "")

	const passes = 30
	var first string
	for i := 0; i < passes; i++ {
		got, err := ProcessStartTime(pid)
		if err != nil {
			t.Fatalf("pass %d: ProcessStartTime(%d) error: %v", i, pid, err)
		}
		if i == 0 {
			first = got
		} else if got != first {
			t.Fatalf("pass %d: start time changed from %q to %q for the same live process", i, first, got)
		}
	}
	if strings.TrimSpace(first) != "Fri Dec 18 10:43:10 2026" {
		t.Fatalf("start time = %q, want the ps lstart", first)
	}
	if got := psRuns(); got != 1 {
		t.Fatalf("%d status passes ran ps %d times for one live process; want 1", passes, got)
	}
}

// A /proc read is never cached: it is cheap and exact, and taken every time.
func TestProcessStartTime_ProcReadNotCached(t *testing.T) {
	reads := 0
	prevRead := readProcStatFile
	readProcStatFile = func(pid int) ([]byte, error) {
		reads++
		return []byte(fmt.Sprintf("%d (claude) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0", pid, 1000+reads)), nil
	}
	t.Cleanup(func() { readProcStatFile = prevRead })

	const pid = 424242
	a, errA := ProcessStartTime(pid)
	b, errB := ProcessStartTime(pid)
	if errA != nil || errB != nil {
		t.Fatalf("ProcessStartTime(%d) errors: %v, %v", pid, errA, errB)
	}
	if a == b {
		t.Fatalf("two /proc reads returned the same start time %q; want each read taken fresh", a)
	}
	if reads != 2 {
		t.Fatalf("/proc reads = %d, want 2", reads)
	}
}
