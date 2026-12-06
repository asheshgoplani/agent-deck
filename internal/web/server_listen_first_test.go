package web

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"
)

// WT3-2: Listen binds ahead of Start so a caller shows the /?token= link
// only once the port is the server's own.

func TestServerListenFailsOnTakenPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := NewServer(Config{ListenAddr: ln.Addr().String()})
	if err := srv.Listen(); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("Listen on a taken port = %v, want EADDRINUSE", err)
	}
}

func TestServerListenThenStartServesThatListener(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err == nil {
		t.Fatal("a second Listen succeeded")
	}
	addr := srv.listener.Addr().String()
	called := make(chan struct{}, 1)
	srv.SetOnListening(func() { called <- struct{}{} })
	done := make(chan error, 1)
	go func() { done <- srv.Start() }()
	select {
	case <-called:
	case err := <-done:
		t.Fatalf("Start returned before serving: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("onListening not called")
	}
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("%s bound by Listen is not served: %v", addr, err)
	}
	c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start after Shutdown: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return after Shutdown")
	}
}

func TestServerShutdownClosesUnservedListener(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	addr := srv.listener.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("%s still held after Shutdown without Start: %v", addr, err)
	}
	ln.Close()
}

// WT4-1: BoundAddr is the address Listen really bound, and it stays known
// after Start takes the listener.
func TestServerBoundAddrIsTheRealAddress(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "localhost:0"})
	if srv.BoundAddr() != nil {
		t.Fatalf("BoundAddr before Listen = %v, want nil", srv.BoundAddr())
	}
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defer func() { _ = srv.Shutdown(ctx) }()
	tcp, ok := srv.BoundAddr().(*net.TCPAddr)
	if !ok || tcp.Port == 0 || !tcp.IP.IsLoopback() {
		t.Fatalf("BoundAddr = %v, want a loopback IP with the real port", srv.BoundAddr())
	}
	if got := srv.listener.Addr().String(); got != tcp.String() {
		t.Fatalf("BoundAddr = %s, listener = %s", tcp, got)
	}
}
