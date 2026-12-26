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

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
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

func writeTestScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatalf("write test script: %v", err)
	}
	return path
}

func TestHTTPServer_ConcurrentStartStopNoRace(t *testing.T) {
	t.Setenv("AGENT_DECK_MCP_ISOLATION", "0")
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
	t.Setenv("AGENT_DECK_MCP_ISOLATION", "0")
	ts, marker := markerHealthServer(t)
	pidLog := filepath.Join(t.TempDir(), "pids.log")

	// Append our PID on every spawn, create the health marker, then sleep.
	// Using a script file avoids systemd-run interpreting $$ in unit arguments.
	script := writeTestScript(t, "echo $$ >> \"$2\"\ntouch \"$1\"\nexec sleep 30\n")
	server := NewHTTPServer(context.Background(), "concurrent-start", ts.URL, ts.URL, "sh", []string{script, marker, pidLog}, nil, 5*time.Second)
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
	t.Setenv("AGENT_DECK_MCP_ISOLATION", "0")
	ts, marker := markerHealthServer(t)
	termSeen := filepath.Join(t.TempDir(), "term-seen")

	// Trap SIGTERM, signal receipt, wait 400ms, then exit cleanly.
	script := writeTestScript(t, "trap 'touch \"$2\"; sleep 0.4; exit 0' TERM\ntouch \"$1\"\nwhile true; do sleep 0.05; done\n")
	server := NewHTTPServer(context.Background(), "graceful-stop", ts.URL, ts.URL, "sh", []string{script, marker, termSeen}, nil, 5*time.Second)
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
	t.Setenv("AGENT_DECK_MCP_ISOLATION", "0")
	ts, marker := markerHealthServer(t)
	pidLog := filepath.Join(t.TempDir(), "pid.log")

	// Write a final line to stderr only when SIGTERM arrives, proving logWriter
	// stays open until proc.Wait() finishes and Stop joins the monitor before returning.
	script := writeTestScript(t, "echo $$ > \"$2\"\ntrap 'sleep 0.1; echo graceful-stderr-final >&2; exit 0' TERM\ntouch \"$1\"\nwhile true; do sleep 0.05; done\n")
	server := NewHTTPServer(context.Background(), "log-close", ts.URL, ts.URL, "sh", []string{script, marker, pidLog}, nil, 5*time.Second)
	if err := server.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	rawPID, err := os.ReadFile(pidLog)
	if err != nil {
		t.Fatalf("read pid log: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatalf("parse pid %q: %v", string(rawPID), err)
	}

	if err := server.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("child pid %d still alive after Stop returned", pid)
	}

	logDir, err := agentpaths.EffectiveDataPath(filepath.Join("logs", "http-servers"), "logs")
	if err != nil {
		logDir = fallbackLogDir("http-servers")
	}
	logFile := filepath.Join(logDir, "log-close.log")
	content, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(content), "graceful-stderr-final") {
		t.Fatalf("log file %q missing shutdown stderr output: %q", logFile, string(content))
	}
}

func TestHTTPServer_RepeatedStopJoinsFinishingAttemptDuringRestart(t *testing.T) {
	t.Setenv("AGENT_DECK_MCP_ISOLATION", "0")
	ts, marker := markerHealthServer(t)
	tmpDir := t.TempDir()
	pidLog := filepath.Join(tmpDir, "pids.log")
	termSeen := filepath.Join(tmpDir, "term-seen")
	exited := filepath.Join(tmpDir, "exited")

	// Trap SIGTERM, signal receipt, wait 400ms, mark exit, then exit 0.
	script := writeTestScript(t, "echo $$ >> \"$2\"\ntrap 'touch \"$3\"; sleep 0.4; touch \"$4\"; exit 0' TERM\ntouch \"$1\"\nwhile true; do sleep 0.05; done\n")
	server := NewHTTPServer(context.Background(), "restart-stop", ts.URL, ts.URL, "sh", []string{script, marker, pidLog, termSeen, exited}, nil, 5*time.Second)
	defer func() { _ = server.Stop() }()

	if err := server.Start(); err != nil {
		t.Fatalf("initial Start: %v", err)
	}

	rawPID, err := os.ReadFile(pidLog)
	if err != nil {
		t.Fatalf("read pid log: %v", err)
	}
	pid1, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatalf("parse pid1 %q: %v", string(rawPID), err)
	}

	// Remove health marker so the concurrent Start does not detect an external server.
	if err := os.Remove(marker); err != nil {
		t.Fatalf("remove marker: %v", err)
	}

	stop1Done := make(chan error, 1)
	go func() {
		stop1Done <- server.Stop()
	}()

	// Wait until child 1 has received SIGTERM and entered its 400ms graceful shutdown.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(termSeen); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child 1 never received SIGTERM")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Start a concurrent restart while child 1 is still finishing.
	start2Done := make(chan error, 1)
	go func() {
		start2Done <- server.Start()
	}()

	// Give Start #2 time to enter reapAttempt and (on unfixed code) clear s.attempt.
	time.Sleep(40 * time.Millisecond)

	// A repeated Stop during the restart must still wait for child 1 to finish.
	if err := server.Stop(); err != nil {
		t.Fatalf("repeated Stop: %v", err)
	}

	if _, err := os.Stat(exited); err != nil {
		t.Fatalf("repeated Stop returned before previous attempt finished exiting: %v", err)
	}
	if err := syscall.Kill(pid1, 0); err == nil {
		t.Fatalf("repeated Stop returned while previous child pid %d was still alive", pid1)
	}

	select {
	case err := <-stop1Done:
		if err != nil {
			t.Fatalf("first Stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first Stop timed out")
	}

	select {
	case <-start2Done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent Start did not return")
	}
}

// TestLaneStartupExitPublishesTerminalState verifies that if a newly spawned
// child exits right as waitReady succeeds, Start's canceled-success cleanup
// publishes StatusFailed (never leaving StatusStarting stuck with no process),
// so HTTPPool's health monitor can recover the server.
func TestLaneStartupExitPublishesTerminalState(t *testing.T) {
	t.Setenv("AGENT_DECK_MCP_ISOLATION", "0")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	pidFile := filepath.Join(t.TempDir(), "child.pid")
	script := writeTestScript(t, "echo $$ > \"$1\"\nexec sleep 30\n")

	var (
		probeCount int
		mu         sync.Mutex
		probe2Hit  = make(chan struct{})
		release    = make(chan struct{})
	)

	var server *HTTPServer
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		probeCount++
		n := probeCount
		mu.Unlock()

		// First probe is Start's external-server check: report unavailable so Start spawns the child.
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		// Wait until the child has written its PID so we can kill it right as readiness succeeds.
		deadline := time.Now().Add(2 * time.Second)
		for {
			if raw, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(raw)) != "" {
				break
			}
			if time.Now().After(deadline) {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}

		// Hold server.mu across the 200 response so Start reaches its post-waitReady
		// s.mu.Lock() only after the child has exited and attempt.cancel() has run.
		if n == 2 {
			server.mu.Lock()
			close(probe2Hit)
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-release
			server.mu.Unlock()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	server = NewHTTPServer(context.Background(), "startup-exit", ts.URL, ts.URL, "sh", []string{script, pidFile}, nil, 5*time.Second)

	startDone := make(chan error, 1)
	go func() {
		startDone <- server.Start()
	}()

	select {
	case <-probe2Hit:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for waitReady probe")
	}

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		close(release)
		t.Fatalf("read child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		close(release)
		t.Fatalf("parse child pid %q: %v", string(rawPID), err)
	}

	// Kill the child while the handler holds server.mu, then wait until the
	// monitor goroutine has reaped the child via proc.Wait() (ESRCH) and
	// reached attempt.cancel() before releasing server.mu.
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		close(release)
		t.Fatalf("kill child pid %d: %v", pid, err)
	}
	reapDeadline := time.Now().Add(5 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); err != nil {
			break
		}
		if time.Now().After(reapDeadline) {
			close(release)
			t.Fatalf("timed out waiting for monitor goroutine to reap child pid %d", pid)
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(25 * time.Millisecond)
	close(release)

	select {
	case err := <-startDone:
		if err == nil {
			t.Fatal("Start succeeded after child exited during readiness, want error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after child exit")
	}

	if got := server.GetStatus(); got != StatusFailed {
		t.Fatalf("status after startup child exit = %v, want %v", got, StatusFailed)
	}
	if !server.StartedByUs() {
		t.Fatal("expected StartedByUs() to be true so health monitor can restart the server")
	}
}
