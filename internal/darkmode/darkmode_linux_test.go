//go:build linux

package darkmode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/asheshgoplani/agent-deck/internal/darkmode/darkmodetest"
)

func TestIsDarkMode_ReadsThePortal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scheme uint32
		want   bool
	}{
		{"prefer light", 2, false},
		{"prefer dark", 1, true},
		{"no preference", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			darkmodetest.Start(t, tc.scheme, true)
			got, err := IsDarkMode()
			if err != nil {
				t.Fatalf("IsDarkMode() error: %v", err)
			}
			if got != tc.want {
				t.Errorf("IsDarkMode() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsDarkMode_NoPortalIsAnError(t *testing.T) {
	darkmodetest.Start(t, 0, false)
	if _, err := IsDarkMode(); err == nil {
		t.Fatal("IsDarkMode() with no portal on the bus returned no error")
	}
}

// With no session bus to find, detection fails without autolaunching one.
func TestIsDarkMode_NoBusDoesNotLaunchOne(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "launched")
	script := "#!/bin/sh\ntouch " + marker + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "dbus-launch"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	if _, err := IsDarkMode(); err == nil {
		t.Fatal("IsDarkMode() with no session bus returned no error")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("IsDarkMode() ran dbus-launch to start a session bus")
	}
}

// With no session bus to find, Watch fails without autolaunching dbus-launch.
func TestWatch_NoBusDoesNotLaunchOne(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "launched")
	script := "#!/bin/sh\ntouch " + marker + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "dbus-launch"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, _, err := Watch(ctx); err == nil {
		t.Fatal("Watch() with no session bus returned no error")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("Watch() ran dbus-launch to start a session bus")
	}
}

// A hanging Dial (such as a tcp: bus address) must still return when connectCtx
// expires rather than blocking past detectTimeout.
func TestDialSessionBus_RespectsContextTimeout(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "tcp:host=127.0.0.1,port=1")

	unblock := make(chan struct{})
	dialDone := make(chan struct{})
	origDial := dialDBus
	dialDBus = func(address string, opts ...dbus.ConnOption) (*dbus.Conn, error) {
		defer close(dialDone)
		<-unblock
		return nil, errors.New("late dial failure")
	}
	t.Cleanup(func() {
		// The timeout can return before the dial goroutine reads dialDBus.
		close(unblock)
		<-dialDone
		dialDBus = origDial
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	conn, err := dialSessionBus(ctx, ctx)
	if conn != nil {
		_ = conn.Close()
		t.Fatal("dialSessionBus returned non-nil conn on timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("dialSessionBus error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("dialSessionBus took %v, expected prompt timeout", elapsed)
	}
}

func TestVariantUint32(t *testing.T) {
	deep := dbus.MakeVariant(uint32(1))
	for range 8 {
		deep = dbus.MakeVariant(deep)
	}
	for _, tc := range []struct {
		name   string
		in     dbus.Variant
		want   uint32
		wantOK bool
	}{
		{"Read reply: variant in a variant", dbus.MakeVariant(dbus.MakeVariant(uint32(2))), 2, true},
		{"single variant", dbus.MakeVariant(uint32(1)), 1, true},
		{"wrong type", dbus.MakeVariant("prefer-dark"), 0, false},
		{"nesting past the bound", deep, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := variantUint32(tc.in)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("variantUint32() = %d, %v; want %d, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
