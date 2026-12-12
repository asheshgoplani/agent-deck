//go:build unix

package security

import (
	"context"
	"testing"
)

// Probe command output is bounded: past the limit the run is an error,
// not a silently cut (or unbounded) buffer.
func TestExecRunnerBoundsOutput(t *testing.T) {
	out, err := ExecRunner{MaxOutput: 8}.Run(context.Background(), "sh", "-c", "printf 0123456789abcdef")
	if err == nil {
		t.Fatalf("output past the limit must be an error, got %q", out)
	}
	out, err = ExecRunner{MaxOutput: 64}.Run(context.Background(), "sh", "-c", "printf 0123456789abcdef")
	if err != nil || string(out) != "0123456789abcdef" {
		t.Fatalf("output under the limit: got %q, %v", out, err)
	}
}
