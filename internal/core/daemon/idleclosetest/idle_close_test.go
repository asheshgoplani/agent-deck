package idleclosetest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/core/daemon"
	"github.com/asheshgoplani/agent-deck/internal/events"
)

// TestIdleSubscriptionCloseReturnsReadTimeout uses only exported daemon API so
// it builds against main (76b01716) and fails there by assertion: main's
// Client.Next discards the server's empty-id READ_TIMEOUT frame and returns
// io.EOF instead.
func TestIdleSubscriptionCloseReturnsReadTimeout(t *testing.T) {
	bus, err := events.Open(filepath.Join(t.TempDir(), "bus"))
	if err != nil {
		t.Fatalf("open bus: %v", err)
	}
	defer bus.Close()

	// Keep the unix socket path short (macOS 104-byte sun_path limit).
	sockDir, err := os.MkdirTemp("/tmp", "addm-idle")
	if err != nil {
		t.Fatalf("mkdtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	paths := daemon.PathsIn(filepath.Join(sockDir, "run"))
	owner, err := daemon.Acquire(paths)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	srv := daemon.New(daemon.Options{
		Registry:          core.NewRegistry(),
		Bus:               bus,
		Profile:           "p1",
		OwnerUID:          os.Getuid(),
		Socket:            paths.Socket,
		StreamIdleTimeout: 50 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, owner.Listener()) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("Serve did not return after cancel")
		}
		_ = owner.Close()
	})

	client, err := daemon.Dial(context.Background(), paths.Socket)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()
	if err := client.Subscribe(0); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := client.Next()
		errCh <- err
	}()

	select {
	case err := <-errCh:
		var fe *daemon.FrameError
		if !errors.As(err, &fe) || fe.Code != daemon.CodeReadTimeout {
			t.Fatalf("idle subscription Next() = %v, want *daemon.FrameError with code %s", err, daemon.CodeReadTimeout)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("idle subscription did not close within 15s")
	}
}
