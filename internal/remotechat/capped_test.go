package remotechat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// os/exec copies a command's output with io.Copy, which uses the
// destination's ReadFrom when it has one; io.WriteString uses
// WriteString. Both must hold the cap, not only Write.
func TestCappedWritersHoldTheirCapThroughCopy(t *testing.T) {
	c := &cappedBuffer{max: 10}
	if _, err := io.Copy(c, strings.NewReader(strings.Repeat("x", 100))); err == nil || c.Len() > 10 || !c.over {
		t.Fatalf("io.Copy into cappedBuffer: err=%v len=%d over=%v", err, c.Len(), c.over)
	}
	c = &cappedBuffer{max: 10}
	if _, err := io.WriteString(c, strings.Repeat("x", 100)); err == nil || c.Len() > 10 || !c.over {
		t.Fatalf("io.WriteString into cappedBuffer: err=%v len=%d over=%v", err, c.Len(), c.over)
	}
	h := &headWriter{max: 10}
	if _, err := io.Copy(h, strings.NewReader(strings.Repeat("y", 100))); err != nil || h.Len() != 10 {
		t.Fatalf("io.Copy into headWriter: err=%v len=%d", err, h.Len())
	}
	h = &headWriter{max: 10}
	if _, err := io.WriteString(h, strings.Repeat("y", 100)); err != nil || h.Len() != 10 {
		t.Fatalf("io.WriteString into headWriter: err=%v len=%d", err, h.Len())
	}
}

// The same through the adapter, with a runner that copies like os/exec.
func TestSSHOversizedAnswerThroughCopy(t *testing.T) {
	r := &fakeRunner{answer: func(_ []string, _ string, stdout io.Writer) (string, string, error) {
		// A plain reader, like the ssh pipe (no WriteTo): io.Copy uses ReadFrom.
		_, err := io.Copy(stdout, struct{ io.Reader }{bytes.NewReader(make([]byte, maxAnswerBytes+1))})
		return "", "", err
	}}
	_, err := (&SSHRemote{Runner: r}).Timeline(context.Background(), "abc", "", 5)
	if !errors.Is(err, errAnswerTooLarge) {
		t.Fatalf("oversized answer through io.Copy = %v, want errAnswerTooLarge", err)
	}
}
