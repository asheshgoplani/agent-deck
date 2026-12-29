package tmux

import (
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
)

// Issue #3634, review blocker 3: a guarded (-N) attach that the busy
// server's socket refuses exits 1 after printing tmux's "no server running
// on <path>". Exit 1 is also how a plain detach ends, so the PTY attach
// paths (interactive and read-only) read the refusal as "the user
// detached" and the caller gets no error to retry. attachRefusalError is
// the classification both paths apply to the client's exit and output.
func TestIssue3634_RefusedPTYAttachIsRetryableError(t *testing.T) {
	dir := t.TempDir()
	refusing := filepath.Join(dir, "refusing")
	refusingSocketFile(t, refusing)
	recordRefusingOwnerIfNeeded(t, refusing)
	missing := filepath.Join(dir, "missing")
	stale := filepath.Join(dir, "stale")
	leaveStaleSocketFile(t, stale) // an exited server's file: nothing holds it

	exit := func(code string) error {
		return exec.Command("sh", "-c", "exit "+code).Run()
	}

	err := attachRefusalError(exit("1"), []byte("no server running on "+refusing+"\r\n"))
	if !errors.Is(err, ErrServerRefused) {
		t.Fatalf("refused attach (exit 1, socket file present) = %v, want an error wrapping ErrServerRefused "+
			"so the caller can retry instead of reading a detach (#3634)", err)
	}

	for _, tc := range []struct {
		name   string
		err    error
		output string
	}{
		{"clean detach", nil, "[detached (from session work)]\r\n"},
		{"detach exit 1 with session output", exit("1"), "some pane output\r\nno server running on " + refusing + "\r\n"},
		{"socket file missing", exit("1"), "no server running on " + missing + "\r\n"},
		{"stale socket file", exit("1"), "no server running on " + stale + "\r\n"},
		{"other exit code", exit("2"), "no server running on " + refusing + "\r\n"},
		{"exit 1 without output", exit("1"), ""},
	} {
		if got := attachRefusalError(tc.err, []byte(tc.output)); got != nil {
			t.Errorf("%s: attachRefusalError = %v, want nil", tc.name, got)
		}
	}
}
