package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Regression for #1581: the Codex status probe ran `lsof -p PID` with no -n -P
// and no timeout, so a resolver that drops PTR queries stalled each probe ~30s
// and the whole status pass with it. These tests drive the production probe
// (queryCodexSessionFromHostLsof) against a fake lsof on PATH.

func installFakeLsof1581(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lsof"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write fake lsof: %v", err)
	}
	t.Setenv("PATH", dir)
	return dir
}

// Regression for #1581: lsof must never resolve host or port names.
func TestRegression_Issue1581_LsofProbePassesNoResolveFlags(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	installFakeLsof1581(t, "printf '%s\\n' \"$@\" > "+argsFile+"\necho /dev/null\n")

	if _, _, err := (&Instance{}).queryCodexSessionFromHostLsof([]int{4242}); err != nil {
		t.Fatalf("probe: %v", err)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("fake lsof did not run: %v", err)
	}
	args := strings.Fields(string(raw))
	has := func(want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	for _, want := range []string{"-n", "-P", "-p", "4242"} {
		if !has(want) {
			t.Errorf("lsof invoked without %q; args = %v (reverse-DNS stalls the status pass, #1581)", want, args)
		}
	}
}

// Regression for #1581: a hung lsof must be killed by the probe timeout instead
// of blocking the shared status pass.
func TestRegression_Issue1581_HungLsofIsBoundedByTimeout(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep not available")
	}
	// exec so the kill from the context lands on the sleeping process itself.
	installFakeLsof1581(t, "exec "+sleepBin+" 8\n")

	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, _, err := (&Instance{}).queryCodexSessionFromHostLsof([]int{4242})
		done <- err
	}()
	limit := codexLsofProbeTimeout + 3*time.Second
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a killed lsof must make the negative result incomplete (non-nil error)")
		}
		if elapsed := time.Since(start); elapsed > limit {
			t.Fatalf("probe took %v, want about %v", elapsed, codexLsofProbeTimeout)
		}
	case <-time.After(limit):
		t.Fatalf("hung lsof was not bounded: probe still blocked after %v (timeout %v)", limit, codexLsofProbeTimeout)
	}
}
