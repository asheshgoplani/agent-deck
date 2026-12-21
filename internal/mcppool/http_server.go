package mcppool

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/logging"
)

var httpLog = logging.ForComponent(logging.CompHTTP)

// httpAttempt tracks the lifecycle and resources of a single Start attempt so
// Stop and subsequent Start calls can wait on it outside HTTPServer.mu without
// racing a newer attempt's process, monitor goroutine, or log writer.
type httpAttempt struct {
	ctx       context.Context
	cancel    context.CancelFunc
	startDone chan struct{} // closed once Start finishes this attempt (success or cleanup)

	// Written once under HTTPServer.mu when proc starts (before monitor launches).
	proc        *exec.Cmd
	logFile     string
	logWriter   io.WriteCloser
	monitorDone chan struct{} // closed via defer at the very end of the monitor goroutine

	// Protected by HTTPServer.mu.
	stopping bool

	logCloseOnce sync.Once
}

func (a *httpAttempt) closeLog() {
	a.logCloseOnce.Do(func() {
		if a.logWriter != nil {
			_ = a.logWriter.Close()
		}
	})
}

func isClosed(ch <-chan struct{}) bool {
	if ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// finishedLocked reports whether the attempt's Start and monitor goroutine (if
// launched) have both exited. Caller must hold HTTPServer.mu.
func (a *httpAttempt) finishedLocked() bool {
	if !isClosed(a.startDone) {
		return false
	}
	return isClosed(a.monitorDone)
}

// HTTPServer manages an HTTP MCP server process
type HTTPServer struct {
	name           string
	url            string
	healthCheckURL string
	command        string
	args           []string
	env            map[string]string
	startupTimeout time.Duration

	parentCtx context.Context // per-attempt contexts derive from parentCtx so pool shutdown wins

	mu          sync.RWMutex
	attempt     *httpAttempt
	retiring    []*httpAttempt // finishing attempts kept visible to Stop until their monitor exits
	stopGen     uint64         // incremented on every Stop so a racing Start aborts after reaping
	status      ServerStatus
	startedByUs bool  // True if we started the server vs. discovered external
	lastError   error // Last error encountered

	// startMu serializes concurrent Start calls on the same server. Without
	// it, two callers could both observe StatusStarting and both spawn a child
	// process. Distinct from `mu` because Stop and state readers never take
	// startMu, and Start does not hold `mu` while waiting.
	startMu sync.Mutex
}

func (s *HTTPServer) retireAttemptLocked(a *httpAttempt) {
	if a == nil {
		return
	}
	if s.attempt == a {
		s.attempt = nil
	}
	if slices.Contains(s.retiring, a) {
		return
	}
	s.retiring = append(s.retiring, a)
}

func (s *HTTPServer) pruneFinishedRetiringLocked() {
	if len(s.retiring) == 0 {
		return
	}
	kept := s.retiring[:0]
	for _, a := range s.retiring {
		if !a.finishedLocked() {
			kept = append(kept, a)
		}
	}
	clear(s.retiring[len(kept):])
	s.retiring = kept
}

// NewHTTPServer creates a new HTTP server manager
func NewHTTPServer(parent context.Context, name, url, healthCheckURL, command string, args []string, env map[string]string, startupTimeout time.Duration) *HTTPServer {
	// Use main URL for health check if not specified
	if healthCheckURL == "" {
		healthCheckURL = url
	}

	// Default timeout
	if startupTimeout <= 0 {
		startupTimeout = 5 * time.Second
	}

	return &HTTPServer{
		name:           name,
		url:            url,
		healthCheckURL: healthCheckURL,
		command:        command,
		args:           args,
		env:            env,
		startupTimeout: startupTimeout,
		parentCtx:      parent,
		status:         StatusStopped,
	}
}

// SetStatus safely updates the server status
func (s *HTTPServer) SetStatus(status ServerStatus) {
	s.mu.Lock()
	s.status = status
	s.mu.Unlock()
}

// GetStatus safely reads the server status
func (s *HTTPServer) GetStatus() ServerStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status
}

// IsRunning returns true if the server is running
func (s *HTTPServer) IsRunning() bool {
	return s.GetStatus() == StatusRunning
}

// StartedByUs returns true if we started this server (vs. external discovery)
func (s *HTTPServer) StartedByUs() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.startedByUs
}

// reapAttempt ensures any leftover child from a previous non-running Start
// attempt has been reaped and its monitor goroutine has exited before a new
// attempt spawns. Called under startMu, outside s.mu. Returns an error if the
// previous child cannot be reaped within the timeout so Start never spawns an
// overlapping child.
func (s *HTTPServer) reapAttempt(attempt *httpAttempt) error {
	if attempt == nil {
		return nil
	}
	attempt.cancel()
	<-attempt.startDone

	s.mu.RLock()
	proc := attempt.proc
	done := attempt.monitorDone
	stopping := attempt.stopping
	s.mu.RUnlock()

	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	default:
	}

	pid := 0
	if proc != nil && proc.Process != nil {
		pid = proc.Process.Pid
	}

	if !stopping && proc != nil && proc.Process != nil {
		httpLog.Info("kill_leftover_process",
			slog.String("mcp", s.name),
			slog.Int("pid", pid))
		if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
			_ = proc.Process.Kill()
		}
	}

	select {
	case <-done:
		return nil
	case <-time.After(2 * time.Second):
		if stopping && proc != nil && proc.Process != nil {
			if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
				_ = proc.Process.Kill()
			}
			select {
			case <-done:
				return nil
			case <-time.After(2 * time.Second):
			}
		}
		httpLog.Warn("leftover_process_reap_timeout",
			slog.String("mcp", s.name),
			slog.Int("pid", pid))
		return fmt.Errorf("previous HTTP server %s process (pid %d) did not exit before restart", s.name, pid)
	}
}

// Start starts the HTTP server process
// If the URL is already reachable, marks as external and skips process creation
func (s *HTTPServer) Start() error {
	s.startMu.Lock()
	defer s.startMu.Unlock()

	// Check StatusRunning BEFORE reaping any leftover attempt so concurrent or
	// repeated Start calls on an already-running server never kill the live child.
	s.mu.Lock()
	if s.status == StatusRunning {
		s.mu.Unlock()
		return nil
	}
	stopGen := s.stopGen
	s.pruneFinishedRetiringLocked()
	if s.attempt != nil {
		s.retireAttemptLocked(s.attempt)
	}
	toReap := append([]*httpAttempt(nil), s.retiring...)
	s.mu.Unlock()

	for _, old := range toReap {
		if err := s.reapAttempt(old); err != nil {
			s.mu.Lock()
			s.lastError = err
			if s.status != StatusStopped {
				s.status = StatusFailed
			}
			s.mu.Unlock()
			return err
		}
	}

	attemptCtx, attemptCancel := context.WithCancel(s.parentCtx)
	attempt := &httpAttempt{
		ctx:       attemptCtx,
		cancel:    attemptCancel,
		startDone: make(chan struct{}),
	}

	s.mu.Lock()
	s.pruneFinishedRetiringLocked()
	if s.status == StatusRunning {
		s.mu.Unlock()
		attemptCancel()
		return nil
	}
	if s.stopGen != stopGen {
		s.mu.Unlock()
		attemptCancel()
		return fmt.Errorf("HTTP server %s stopped during startup", s.name)
	}
	s.attempt = attempt
	s.status = StatusStarting
	s.mu.Unlock()

	// Signal Stop() that this Start attempt has completed (including failure
	// cleanup) before Start returns.
	defer close(attempt.startDone)

	// Check if URL is already reachable (external server) outside s.mu.
	if s.isURLReachable(attemptCtx) {
		s.mu.Lock()
		if attempt.stopping || attemptCtx.Err() != nil {
			if s.attempt == attempt {
				s.attempt = nil
			}
			s.mu.Unlock()
			attemptCancel()
			return fmt.Errorf("HTTP server %s stopped during startup", s.name)
		}
		httpLog.Info("external_server_detected", slog.String("mcp", s.name))
		s.status = StatusRunning
		s.startedByUs = false
		if s.attempt == attempt {
			s.attempt = nil
		}
		s.mu.Unlock()
		attemptCancel()
		return nil
	}

	if err := attemptCtx.Err(); err != nil {
		s.mu.Lock()
		if s.attempt == attempt {
			s.attempt = nil
		}
		if !attempt.stopping && s.status == StatusStarting {
			s.status = StatusFailed
			s.lastError = err
		}
		s.mu.Unlock()
		attemptCancel()
		return fmt.Errorf("HTTP server %s stopped during startup: %w", s.name, err)
	}

	// No command configured? Can't start
	if s.command == "" {
		s.mu.Lock()
		if s.attempt == attempt {
			s.attempt = nil
		}
		if !attempt.stopping && s.status == StatusStarting {
			s.status = StatusStopped
		}
		s.mu.Unlock()
		attemptCancel()
		return fmt.Errorf("HTTP MCP %s: URL not reachable and no server command configured", s.name)
	}

	// Create log file
	logDir, err := agentpaths.EffectiveDataPath(filepath.Join("logs", "http-servers"), "logs")
	if err != nil {
		logDir = fallbackLogDir("http-servers")
	}
	_ = os.MkdirAll(logDir, 0700)
	logFile := filepath.Join(logDir, fmt.Sprintf("%s.log", s.name))

	logWriter, err := os.Create(logFile)
	if err != nil {
		s.mu.Lock()
		if s.attempt == attempt {
			s.attempt = nil
		}
		s.lastError = err
		if !attempt.stopping && s.status == StatusStarting {
			s.status = StatusFailed
		}
		s.mu.Unlock()
		attemptCancel()
		return fmt.Errorf("failed to create log file: %w", err)
	}

	// If Start() returns before proc.Start() succeeds, no monitor goroutine
	// will run to close logWriter, so close it here to prevent FD leaks.
	processStarted := false
	defer func() {
		if !processStarted {
			_ = logWriter.Close()
		}
	}()

	if err := attemptCtx.Err(); err != nil {
		s.mu.Lock()
		if s.attempt == attempt {
			s.attempt = nil
		}
		if !attempt.stopping && s.status == StatusStarting {
			s.status = StatusFailed
			s.lastError = err
		}
		s.mu.Unlock()
		attemptCancel()
		return fmt.Errorf("HTTP server %s stopped during startup: %w", s.name, err)
	}

	// Start the server process. On Linux+systemd we wrap each MCP child
	// inside its own transient user scope so systemd-oomd's per-cgroup
	// kill heuristic targets the misbehaving MCP, not the conductor.
	launchCmd, launchArgs, scopeWrapped, scopeUnit := wrapMCPCommand(
		fmt.Sprintf("%d", os.Getpid()), s.name, s.command, s.args)
	proc := exec.CommandContext(attemptCtx, launchCmd, launchArgs...)
	if scopeWrapped {
		httpLog.Info("mcp_isolation_scope",
			slog.String("mcp", s.name),
			slog.String("unit", scopeUnit))
	}
	// #1163: build the base env via childenv so an inherited CLAUDE_CONFIG_DIR
	// and any TELEGRAM_* var can never leak into a pooled MCP child (a child
	// must never load the conductor's telegram plugin). MCP-specific vars are
	// layered on top.
	cmdEnv := childenv.ForLaunch("")
	for k, v := range s.env {
		// Reject environment variables that could be used for code injection.
		if dangerousEnvVars[k] {
			httpLog.Warn("rejected_dangerous_env", slog.String("server", s.name), slog.String("var", k))
			continue
		}
		cmdEnv = append(cmdEnv, fmt.Sprintf("%s=%s", k, v))
	}
	proc.Env = cmdEnv

	// #1163 Change 3: own process group so grandchildren (node via npx, python
	// via uvx, bun wrappers) can be reaped as a unit — mirrors socket_proxy.go.
	proc.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Graceful shutdown: SIGTERM the WHOLE process group (negative pid) on
	// context cancel so the entire subtree dies, not just the leader. Without
	// this, killing the launcher leaves the real server orphaned under PID 1.
	proc.Cancel = func() error {
		if proc.Process == nil {
			return nil
		}
		return syscall.Kill(-proc.Process.Pid, syscall.SIGTERM)
	}
	proc.WaitDelay = 3 * time.Second

	// Capture stderr for debugging
	proc.Stderr = logWriter

	// Start process
	if err := proc.Start(); err != nil {
		s.mu.Lock()
		if s.attempt == attempt {
			s.attempt = nil
		}
		s.lastError = err
		if !attempt.stopping && s.status == StatusStarting {
			s.status = StatusFailed
		}
		s.mu.Unlock()
		attemptCancel()
		return fmt.Errorf("failed to start HTTP server: %w", err)
	}
	// Process is now alive and owns logWriter via Stderr; monitor goroutine
	// will close logWriter once proc.Wait() completes.
	processStarted = true

	httpLog.Info("server_process_started", slog.String("mcp", s.name), slog.Int("pid", proc.Process.Pid))

	monitorDone := make(chan struct{})
	s.mu.Lock()
	attempt.proc = proc
	attempt.logFile = logFile
	attempt.logWriter = logWriter
	attempt.monitorDone = monitorDone
	s.startedByUs = true
	s.mu.Unlock()

	// Monitor process exit in background. Because Stop waits outside s.mu,
	// closing monitorDone via defer joins the entire goroutine: proc.Wait(),
	// closing attempt.logWriter, exit logging, and the final status update.
	go func() {
		defer close(monitorDone)
		err := proc.Wait()
		attempt.cancel()
		attempt.closeLog()
		if err != nil {
			httpLog.Warn("process_exit_error", slog.String("mcp", s.name), slog.String("error", err.Error()))
		} else {
			httpLog.Info("process_exited", slog.String("mcp", s.name))
		}
		s.mu.Lock()
		if s.attempt == attempt && !attempt.stopping && s.status == StatusRunning {
			s.status = StatusFailed
			s.lastError = err
		}
		s.mu.Unlock()
	}()

	// Wait for server to become ready
	if err := s.waitReady(attemptCtx, monitorDone); err != nil {
		if proc.Process != nil {
			if kerr := syscall.Kill(-proc.Process.Pid, syscall.SIGKILL); kerr != nil {
				_ = proc.Process.Kill()
			}
		}
		attemptCancel()
		reaped := false
		select {
		case <-monitorDone:
			reaped = true
		case <-time.After(2 * time.Second):
			httpLog.Warn("waitready_reap_timeout",
				slog.String("mcp", s.name))
		}
		s.mu.Lock()
		if reaped {
			if s.attempt == attempt {
				s.attempt = nil
			}
		} else {
			s.retireAttemptLocked(attempt)
		}
		s.pruneFinishedRetiringLocked()
		s.lastError = err
		if !attempt.stopping && s.status == StatusStarting {
			s.status = StatusFailed
		}
		s.mu.Unlock()
		return fmt.Errorf("HTTP server %s failed to become ready: %w", s.name, err)
	}

	s.mu.Lock()
	if attempt.stopping || attemptCtx.Err() != nil || s.status == StatusStopped {
		s.mu.Unlock()
		if proc.Process != nil {
			if kerr := syscall.Kill(-proc.Process.Pid, syscall.SIGKILL); kerr != nil {
				_ = proc.Process.Kill()
			}
		}
		attemptCancel()
		reaped := false
		select {
		case <-monitorDone:
			reaped = true
		case <-time.After(2 * time.Second):
			httpLog.Warn("waitready_reap_timeout",
				slog.String("mcp", s.name))
		}
		startErr := fmt.Errorf("HTTP server %s stopped during startup", s.name)
		s.mu.Lock()
		if reaped {
			if s.attempt == attempt {
				s.attempt = nil
			}
		} else {
			s.retireAttemptLocked(attempt)
		}
		s.pruneFinishedRetiringLocked()
		if !attempt.stopping && s.status == StatusStarting {
			s.status = StatusFailed
			s.lastError = startErr
		}
		s.mu.Unlock()
		return startErr
	}
	s.status = StatusRunning
	s.startedByUs = true
	s.mu.Unlock()

	httpLog.Info("server_ready", slog.String("mcp", s.name), slog.String("url", logging.RedactURL(s.url)))
	return nil
}

func (s *HTTPServer) waitForAttempt(attempt *httpAttempt) {
	if attempt == nil {
		return
	}
	// Join any in-flight Start for this attempt before inspecting its
	// published monitor handle.
	<-attempt.startDone

	s.mu.RLock()
	proc := attempt.proc
	done := attempt.monitorDone
	s.mu.RUnlock()

	if done == nil {
		return
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		httpLog.Warn("process_wait_timeout", slog.String("mcp", s.name))
		// #1163: SIGKILL the entire process group (negative pid), not just
		// the leader, so grandchildren cannot be orphaned under PID 1.
		if proc != nil && proc.Process != nil {
			_ = syscall.Kill(-proc.Process.Pid, syscall.SIGKILL)
		}
		<-done
	}
	httpLog.Info("process_stopped", slog.String("mcp", s.name))
}

// Stop stops the HTTP server process, joining any in-flight Start and every
// unfinished process monitor goroutine outside s.mu so state readers never
// block during graceful shutdown.
func (s *HTTPServer) Stop() error {
	s.mu.Lock()
	s.stopGen++
	s.pruneFinishedRetiringLocked()
	startedByUs := s.startedByUs
	if s.attempt != nil {
		s.retireAttemptLocked(s.attempt)
	}
	attempts := make([]*httpAttempt, 0, len(s.retiring))
	for _, a := range s.retiring {
		a.stopping = true
		a.cancel()
		attempts = append(attempts, a)
	}
	s.status = StatusStopped
	s.mu.Unlock()

	for _, a := range attempts {
		s.waitForAttempt(a)
	}

	s.mu.Lock()
	s.pruneFinishedRetiringLocked()
	s.mu.Unlock()

	if len(attempts) == 0 && !startedByUs {
		httpLog.Info("external_server_disconnected", slog.String("mcp", s.name))
	}

	return nil
}

// isURLReachable checks if the URL is reachable with a short timeout
func (s *HTTPServer) isURLReachable(ctx context.Context) bool {
	reqCtx, cancel := context.WithTimeout(ctx, 1*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, s.healthCheckURL, nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()

	// Accept any 2xx or 4xx status (4xx means server is up but maybe auth required)
	// 5xx typically means server error
	return resp.StatusCode < 500
}

// waitReady polls the URL until it becomes reachable or timeout
func (s *HTTPServer) waitReady(ctx context.Context, done <-chan struct{}) error {
	pollInterval := 100 * time.Millisecond
	deadline := time.Now().Add(s.startupTimeout)

	for time.Now().Before(deadline) {
		// Check if process exited via the done channel — no race with
		// the monitor goroutine's Wait().
		if done != nil {
			select {
			case <-done:
				return fmt.Errorf("process exited before becoming ready")
			default:
			}
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		// Check if URL is reachable
		if s.isURLReachable(ctx) {
			return nil
		}

		// Wait before next poll
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-done:
			timer.Stop()
			return fmt.Errorf("process exited before becoming ready")
		case <-timer.C:
		}
	}

	return fmt.Errorf("timeout waiting for server to start (waited %v)", s.startupTimeout)
}

// Restart stops and restarts the server
func (s *HTTPServer) Restart() error {
	if err := s.Stop(); err != nil {
		httpLog.Error("stop_error", slog.String("mcp", s.name), slog.String("error", err.Error()))
	}

	// Start re-derives the context Stop cancelled.
	return s.Start()
}
