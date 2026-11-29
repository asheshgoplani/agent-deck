package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// stderrRunner is a remote receiver that writes hostile text on stderr and
// fails, like a compromised host's `voice mirror-in`.
type stderrRunner struct {
	mu   sync.Mutex
	runs int
}

func (s *stderrRunner) RunStdinStreamIO(_ context.Context, _ io.Reader, _ io.Writer, stderr io.Writer, _ ...string) error {
	s.mu.Lock()
	s.runs++
	s.mu.Unlock()
	_, _ = io.WriteString(stderr, "boom\x1b]52;c;cHduZWQ=\a\x1b[2J line\r\npart \xc3")
	return errors.New("exit\x1b]0;title\a 1")
}

// syncBuffer is a bytes.Buffer safe for the relay's goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Review r1 F5: the voice relay forwarded the remote's stderr to ours
// unfiltered. Escape sequences go whole, lines stay, and the UTF-8 byte
// held at the end of the stream is flushed (as U+FFFD), not lost.
func TestVoiceRelay_RemoteStderrIsFiltered(t *testing.T) {
	var out syncBuffer
	l := newRelayLink("box", &stderrRunner{}, &out)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	l.run(ctx)
	got := out.String()
	if strings.ContainsAny(got, "\x1b\a\r") || strings.Contains(got, "]52") || strings.Contains(got, "]0;") {
		t.Fatalf("relay stderr keeps remote controls: %q", got)
	}
	if !strings.Contains(got, "boom line\npart �") {
		t.Fatalf("relay stderr lost the remote's text: %q", got)
	}
	if !strings.Contains(got, "link ended (exit 1)") {
		t.Fatalf("relay error line = %q", got)
	}
}
