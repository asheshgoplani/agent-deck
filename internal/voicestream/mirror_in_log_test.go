package voicestream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"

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

// A plain io.Reader may still be blocked when the link is cancelled.
// Let it fail after return and wait for the scanner to observe the error.
func TestMirrorInCancellationReleasesLog(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pr.Close()
		defer pw.Close()
		in := struct{ io.Reader }{pr}
		var log bytes.Buffer
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- mirrorInLoop(ctx, dir, in, &log, &Producer{}) }()
		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		_ = pw.CloseWithError(errors.New("stream broken"))
		synctest.Wait()
		if log.Len() != 0 {
			t.Fatalf("log used after cancellation: %q", log.String())
		}
	})
}

func TestMirrorInCancellationStopsPipeReader(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pr.Close()
		defer pw.Close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- mirrorInLoop(ctx, dir, pr, io.Discard, &Producer{}) }()
		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if _, err := pw.Write([]byte(PingLine + "\n")); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("reader still accepting input after cancellation: %v", err)
		}
	})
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
		if !strings.Contains(buf.String(), "ignoring a line") || !strings.HasSuffix(buf.String(), "input ended: stream broken\n") {
			t.Fatalf("iteration %d: unexpected diagnostics %q", i, buf.String())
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
