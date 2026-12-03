package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const tuiStderrHelperEnv = "AGENTDECK_TEST_TUI_STDERR_HELPER"

// TestRedirectRawStderrDropsRawWritesKeepsOSStderr is the regression test for
// issue #3412. libmalloc's fork-child handler writes straight to descriptor 2
// before exec; the guard must drop those raw writes while os.Stderr, children
// handed os.Stderr, and the restored descriptor 2 still reach the terminal.
// The work happens in a child process so the test binary's own stderr is not
// touched.
func TestRedirectRawStderrDropsRawWritesKeepsOSStderr(t *testing.T) {
	if os.Getenv(tuiStderrHelperEnv) == "1" {
		runTUIStderrHelper()
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestRedirectRawStderrDropsRawWritesKeepsOSStderr$")
	cmd.Env = append(os.Environ(), tuiStderrHelperEnv+"=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if out, err := cmd.Output(); err != nil {
		t.Fatalf("helper failed: %v\nstdout:\n%s\nstderr:\n%s", err, out, stderr.String())
	}
	got := stderr.String()

	if strings.Contains(got, "RAW-FD2-WHILE-GUARDED") {
		t.Errorf("a raw write to descriptor 2 reached stderr while guarded (this is what drew the libmalloc lines over the TUI); stderr:\n%s", got)
	}
	for _, want := range []string{"OS-STDERR-WHILE-GUARDED", "CHILD-GIVEN-OS-STDERR", "RAW-FD2-AFTER-RESTORE"} {
		if !strings.Contains(got, want) {
			t.Errorf("stderr is missing %q; stderr:\n%s", want, got)
		}
	}
}

func runTUIStderrHelper() {
	restore, err := redirectRawStderr(os.DevNull)
	if err != nil {
		fmt.Println("redirect failed:", err)
		os.Exit(2)
	}
	// What libmalloc does in a forked child before exec.
	_, _ = unix.Write(2, []byte("RAW-FD2-WHILE-GUARDED\n"))
	// Go code reporting an error to the user.
	fmt.Fprintln(os.Stderr, "OS-STDERR-WHILE-GUARDED")
	// A child the TUI hands the terminal to, such as tmux attach.
	child := exec.Command("/bin/sh", "-c", "echo CHILD-GIVEN-OS-STDERR >&2")
	child.Stderr = os.Stderr
	if err := child.Run(); err != nil {
		fmt.Println("child failed:", err)
		os.Exit(2)
	}
	restore()
	restore() // safe to call twice
	_, _ = unix.Write(2, []byte("RAW-FD2-AFTER-RESTORE\n"))
	os.Exit(0)
}
