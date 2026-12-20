package mcppool

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestHTTPServer_ExternalServer(t *testing.T) {
	// Start a test HTTP server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	// Create HTTPServer pointing to external server (no command)
	server := NewHTTPServer(context.Background(), "test", ts.URL, ts.URL, "", nil, nil, time.Second)

	// Start should detect the external server
	if err := server.Start(); err != nil {
		t.Fatalf("Start() failed: %v", err)
	}

	// Should be running
	if !server.IsRunning() {
		t.Error("Expected server to be running")
	}

	// Should NOT be started by us
	if server.StartedByUs() {
		t.Error("Expected StartedByUs() to be false for external server")
	}

	// Stop should work
	if err := server.Stop(); err != nil {
		t.Fatalf("Stop() failed: %v", err)
	}

	// Should be stopped
	if server.GetStatus() != StatusStopped {
		t.Errorf("Expected status Stopped, got %v", server.GetStatus())
	}
}

func TestHTTPPool_RegisterExternal(t *testing.T) {
	// Start a test HTTP server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	pool := NewHTTPPool(context.Background())

	// Register external server
	if err := pool.RegisterExternal("test", ts.URL); err != nil {
		t.Fatalf("RegisterExternal() failed: %v", err)
	}

	// Should be running
	if !pool.IsRunning("test") {
		t.Error("Expected server to be running after registration")
	}

	// Get server
	server := pool.GetServer("test")
	if server == nil {
		t.Fatal("GetServer() returned nil")
	}

	// Should NOT be started by us
	if server.StartedByUs() {
		t.Error("Expected StartedByUs() to be false")
	}

	// List servers
	servers := pool.ListServers()
	if len(servers) != 1 {
		t.Errorf("Expected 1 server, got %d", len(servers))
	}

	// Shutdown
	if err := pool.Shutdown(); err != nil {
		t.Fatalf("Shutdown() failed: %v", err)
	}
}

func TestHTTPPool_StartStop(t *testing.T) {
	// Start a test HTTP server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	pool := NewHTTPPool(context.Background())

	// Start with external URL (no command means it will discover external)
	err := pool.Start("test", ts.URL, ts.URL, "", nil, nil, time.Second)
	if err != nil {
		t.Fatalf("Start() failed: %v", err)
	}

	// Should be running
	if !pool.IsRunning("test") {
		t.Error("Expected server to be running")
	}

	// Get running count
	if count := pool.GetRunningCount(); count != 1 {
		t.Errorf("Expected 1 running, got %d", count)
	}

	// Shutdown
	if err := pool.Shutdown(); err != nil {
		t.Fatalf("Shutdown() failed: %v", err)
	}
}

// markerHealthServer answers 200 only while marker exists, so the URL is
// unreachable until the fake MCP command (fakeMCPArgs) has spawned.
func markerHealthServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "up")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(marker); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	return ts, marker
}

func fakeMCPArgs(marker string) []string {
	return []string{"-c", `touch "$0"; exec sleep 30`, marker}
}

// TestHTTPPool_StartAfterStop_RespawnsServer: HTTPPool.Stop cancels the
// server's context and HTTPPool.Start reuses the same *HTTPServer, so the
// respawn must not run on the cancelled context ("context canceled").
func TestHTTPPool_StartAfterStop_RespawnsServer(t *testing.T) {
	ts, marker := markerHealthServer(t)

	pool := NewHTTPPool(context.Background())
	defer func() { _ = pool.Shutdown() }()

	for i := 1; i <= 2; i++ {
		if err := pool.Start("fake", ts.URL, ts.URL, "sh", fakeMCPArgs(marker), nil, 5*time.Second); err != nil {
			t.Fatalf("start #%d: %v", i, err)
		}
		server := pool.GetServer("fake")
		if !server.IsRunning() || !server.StartedByUs() {
			t.Fatalf("start #%d: running=%v startedByUs=%v, want both true", i, server.IsRunning(), server.StartedByUs())
		}
		if err := pool.Stop("fake"); err != nil {
			t.Fatalf("stop #%d: %v", i, err)
		}
		if err := os.Remove(marker); err != nil {
			t.Fatalf("remove marker: %v", err)
		}
	}
}

// TestHTTPServer_StartAfterParentCancel_Fails: the per-Start context still
// derives from the parent, so a server whose pool has shut down stays down.
func TestHTTPServer_StartAfterParentCancel_Fails(t *testing.T) {
	ts, marker := markerHealthServer(t)

	parent, cancel := context.WithCancel(context.Background())
	server := NewHTTPServer(parent, "fake", ts.URL, ts.URL, "sh", fakeMCPArgs(marker), nil, 5*time.Second)
	cancel()
	_ = server.Stop()

	if err := server.Start(); err == nil {
		_ = server.Stop()
		t.Fatal("Start after parent cancel succeeded, want error")
	}
}

func TestHTTPServer_ConcurrentStartStopNoRace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	for i := range 5 {
		probeHit := make(chan struct{}, 4)
		// Always answer 503 so Start spawns the child and enters waitReady.
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case probeHit <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}))

		server := NewHTTPServer(context.Background(), "race-test", ts.URL, ts.URL, "sh", []string{"-c", "exec sleep 30"}, nil, 3*time.Second)

		startDone := make(chan error, 1)
		go func() {
			startDone <- server.Start()
		}()

		// Wait for the initial external-server check (1st probe), then either
		// race Stop immediately against process/logWriter setup or right when
		// waitReady polls (2nd probe).
		<-probeHit
		if i%2 == 1 {
			<-probeHit
		}

		if err := server.Stop(); err != nil {
			ts.Close()
			t.Fatalf("iter %d: Stop: %v", i, err)
		}

		select {
		case err := <-startDone:
			if err == nil {
				ts.Close()
				t.Fatalf("iter %d: Start succeeded after concurrent Stop, want error", i)
			}
		case <-time.After(5 * time.Second):
			ts.Close()
			t.Fatalf("iter %d: Start did not return after concurrent Stop", i)
		}

		if got := server.GetStatus(); got != StatusStopped {
			ts.Close()
			t.Fatalf("iter %d: status after Stop = %v, want %v", i, got, StatusStopped)
		}
		ts.Close()
	}
}

func TestHTTPServer_ConcurrentStartsKeepFirstChildAlive(t *testing.T) {
	ts, marker := markerHealthServer(t)
	pidLog := filepath.Join(t.TempDir(), "pids.log")

	// Append our PID on every spawn, create the health marker, then sleep.
	args := []string{"-c", `echo $$ >> "$1"; touch "$0"; exec sleep 30`, marker, pidLog}
	server := NewHTTPServer(context.Background(), "concurrent-start", ts.URL, ts.URL, "sh", args, nil, 5*time.Second)
	defer func() { _ = server.Stop() }()

	const callers = 4
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = server.Start()
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent Start #%d failed: %v", i, err)
		}
	}
	// A subsequent Start on an already-running server must also be a no-op.
	if err := server.Start(); err != nil {
		t.Fatalf("follow-up Start failed: %v", err)
	}

	raw, err := os.ReadFile(pidLog)
	if err != nil {
		t.Fatalf("read pid log: %v", err)
	}
	lines := strings.Fields(strings.TrimSpace(string(raw)))
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 spawned child, got %d (%v)", len(lines), lines)
	}
	pid, err := strconv.Atoi(lines[0])
	if err != nil {
		t.Fatalf("parse pid %q: %v", lines[0], err)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("first child pid %d is no longer alive after concurrent Starts: %v", pid, err)
	}
	if !server.IsRunning() {
		t.Fatalf("expected server to remain running, got %v", server.GetStatus())
	}
}

func TestHTTPServer_StopDoesNotHoldMuDuringShutdownWait(t *testing.T) {
	ts, marker := markerHealthServer(t)
	termSeen := filepath.Join(t.TempDir(), "term-seen")

	// Trap SIGTERM, signal receipt, wait 400ms, then exit cleanly.
	script := `trap 'touch "$1"; sleep 0.4; exit 0' TERM; touch "$0"; while true; do sleep 0.05; done`
	server := NewHTTPServer(context.Background(), "graceful-stop", ts.URL, ts.URL, "sh", []string{"-c", script, marker, termSeen}, nil, 5*time.Second)
	if err := server.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	stopDone := make(chan error, 1)
	go func() {
		stopDone <- server.Stop()
	}()

	// Wait until the child actually received SIGTERM so we know Stop is waiting
	// for graceful exit.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(termSeen); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child never received SIGTERM during Stop")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// State reads must not block behind Stop's 400ms graceful wait.
	readDone := make(chan ServerStatus, 1)
	go func() {
		readDone <- server.GetStatus()
	}()

	select {
	case <-readDone:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("GetStatus blocked while Stop was waiting for child to exit")
	}

	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop timed out")
	}

	if got := server.GetStatus(); got != StatusStopped {
		t.Fatalf("status after Stop = %v, want %v", got, StatusStopped)
	}
}

func TestHTTPServer_StopJoinsMonitorAndClosesLogAfterWait(t *testing.T) {
	ts, marker := markerHealthServer(t)

	// Write a final line to stderr only when SIGTERM arrives, proving logWriter
	// stays open until proc.Wait() finishes and is closed before Stop returns.
	script := `trap 'echo graceful-stderr-final >&2; exit 0' TERM; touch "$0"; while true; do sleep 0.05; done`
	server := NewHTTPServer(context.Background(), "log-close", ts.URL, ts.URL, "sh", []string{"-c", script, marker}, nil, 5*time.Second)
	if err := server.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	server.mu.RLock()
	attempt := server.attempt
	logFile := attempt.logFile
	logWriter := attempt.logWriter
	monitorDone := attempt.monitorDone
	server.mu.RUnlock()

	if err := server.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	// Monitor goroutine (including its final s.mu check) must already be done.
	select {
	case <-monitorDone:
	default:
		t.Fatal("Stop returned before monitorDone closed")
	}

	// Log writer must already be closed after proc.Wait() completed.
	if _, err := logWriter.Write([]byte("after-stop")); err == nil {
		t.Fatal("expected attempt logWriter to be closed after Stop")
	}

	content, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(content), "graceful-stderr-final") {
		t.Fatalf("log file %q missing shutdown stderr output: %q", logFile, string(content))
	}
}
