package voicestream

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/voicestate"
)

type badLineThenErrReader struct {
	sent bool
}

func (r *badLineThenErrReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		n := copy(p, "not-json\n")
		return n, nil
	}
	return 0, errors.New("stream broken")
}

func TestMirrorInSynchronizesLogWrites(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 30; i++ {
		var buf bytes.Buffer
		prod := &Producer{Reader: voicestate.NewReader(dir), Origin: "box"}
		err := mirrorInLoop(context.Background(), dir, &badLineThenErrReader{}, &buf, prod)
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		if !strings.Contains(buf.String(), "ignoring a line") {
			t.Fatalf("iteration %d: missing invalid-line log in %q", i, buf.String())
		}
	}
}

func TestMirrorInHandlesNilLog(t *testing.T) {
	dir := t.TempDir()
	prod := &Producer{Reader: voicestate.NewReader(dir), Origin: "box"}
	if err := mirrorInLoop(context.Background(), dir, &badLineThenErrReader{}, nil, prod); err != nil {
		t.Fatalf("unexpected error with nil log: %v", err)
	}
}
