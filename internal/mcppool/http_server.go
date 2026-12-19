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
	"sync"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/logging"
)

var httpLog = logging.ForComponent(logging.CompHTTP)

// HTTPServer manages an HTTP MCP server process
type HTTPServer struct {
	name           string
	url            string
	healthCheckURL string
	command        string
	args           []string
	env            map[string]string
	startupTimeout time.Duration

	process   *exec.Cmd
	parentCtx context.Context // ctx is re-derived from it when Stop has cancelled ctx
	ctx       context.Context
	cancel    context.CancelFunc
	logFile   string
	logWriter io.WriteCloser

	mu          sync.RWMutex
	status      ServerStatus
	startedByUs bool  // True if we started the server vs. discovered external
	lastError   error // Last error encountered

	// startMu serializes concurrent Start calls on the same server. Without
	// it, two callers could both observe StatusStarting (which the existing
	// early-return only catches as StatusRunning) and both reach `s.process
	// = exec.CommandContext(...)` — clobbering the reference and orphaning
	// one child. Reproducer: the HTTPPool's "exists -> existing.Start()"
	// path can fire concurrently under load (v1.9 cascade dedup).
	// Held for the full Start so waitReady's polling uses a stable s.process.
	// Distinct from `mu` because waitReady acquires mu.RLock, and `mu` is
	// not reentrant.
	startMu sync.Mutex

	// processDone is closed by monitorProcess() once it has Wait()'d on the
	// current s.process. killLeftoverProcess waits on it (with a 2s safety
	// net) instead of polling Cmd.ProcessState directly, which would race
	// with Wait()'s write to that field. Re-allocated per spawn.
	processDone chan struct{}
}

// NewHTTPServer creates a new HTTP server manager
func NewHTTPServer(parent context.Context, name, url, healthCheckURL, command string, args []string, env map[string]string, startupTimeout time.Duration) *HTTPServer {
	ctx, cancel := context.WithCancel(parent)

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
		ctx:            ctx,
		cancel:         cancel,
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

// killLeftoverProcess SIGKILLs any previously-spawned child whose
// reference is still in s.process and which has not been reaped yet.
// Called at the top of Start (under startMu) so the new spawn cannot
// run alongside an orphaned older one. Idempotent.
//
// We don't call Wait() here because monitorProcess() is already calling
// it on the same Cmd, and exec.Cmd.Wait is not idempotent — a second call
// returns "exec: Wait was already called". Instead we send SIGKILL and
// wait on s.processDone, which monitorProcess closes after its Wait()
// returns. Polling Cmd.ProcessState directly would race with Wait()'s
// write to that field (caught by -race).
func (s *HTTPServer) killLeftoverProcess() {
	s.mu.Lock()
	old := s.process
	done := s.processDone
	s.mu.Unlock()

	if old == nil || old.Process == nil || done == nil {
		return
	}
	// Fast path: monitorProcess already finished — nothing to kill.
	select {
	case <-done:
		return
	default:
	}

	httpLog.Info("kill_leftover_process",
		slog.String("mcp", s.name),
		slog.Int("pid", old.Process.Pid))
	if err := syscall.Kill(-old.Process.Pid, syscall.SIGKILL); err != nil {
		_ = old.Process.Kill()
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		httpLog.Warn("leftover_process_reap_timeout",
			slog.String("mcp", s.name),
			slog.Int("pid", old.Process.Pid))
	}
}

// Start starts the HTTP server process
// If the URL is already reachable, marks as external and skips process creation
func (s *HTTPServer) Start() error {
	// Serialize concurrent Starts so the s.process write at line 156 isn't
	// raced. After we acquire startMu, any other Start that was already
	// in-flight has finished — we re-check status under mu and short-circuit
	// if the server is now running. Without this, two goroutines could both
	// pass the StatusRunning check while in StatusStarting and both spawn
	// a child process, leaking the first one. (v1.9 cascade dedup.)
	s.startMu.Lock()
	defer s.startMu.Unlock()

	// Reap any leftover child from a previous failed Start (e.g. waitReady
	// timed out and we returned without sending the spawned MCP a kill
	// signal). Without this, every Start cycle of an unhealthy MCP leaks
	// one alive child — the cascade-triggering pattern observed when 43
	// `@upstash/context7-mcp` instances accumulated before systemd-oomd
	// fired. Idempotent: returns immediately if there is no leftover.
	s.killLeftoverProcess()

	s.mu.Lock()

	// Already running?
	if s.status == StatusRunning {
		s.mu.Unlock()
		return nil
	}

	// Check if URL is already reachable (external server)
	if s.isURLReachable() {
		httpLog.Info("external_server_detected", slog.String("mcp", s.name))
		s.status = StatusRunning
		s.startedByUs = false
		s.mu.Unlock()
		return nil
	}

	// No command configured? Can't start
	if s.command == "" {
		s.mu.Unlock()
		return fmt.Errorf("HTTP MCP %s: URL not reachable and no server command configured", s.name)
	}

	// Stop cancels s.ctx, and HTTPPool.Start calls Start again on the same
	// server; spawning under the cancelled ctx fails with "context canceled".
	// The fresh ctx still derives from the parent, so pool shutdown wins.
	if s.ctx.Err() != nil {
		s.ctx, s.cancel = context.WithCancel(s.parentCtx)
	}
	ctx := s.ctx

	s.status = StatusStarting
	s.mu.Unlock()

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
		s.lastError = err
		if s.status == StatusStarting {
			s.status = StatusFailed
		}
		s.mu.Unlock()
		return fmt.Errorf("failed to create log file: %w", err)
	}

	// If Start() returns before proc.Start() succeeds, the caller has
	// no Stop() path and logWriter would leak its FD on every failed
	// start. Track whether the underlying process actually started: if not,
	// close logWriter on return. After proc.Start() succeeds, monitorProcess
	// + proc.Stderr need logWriter alive, and Stop() / waitReady cleanup owns Close.
	// (V1.9 T5, critical-hunt #4.)
	processStarted := false
	defer func() {
		if !processStarted {
			_ = logWriter.Close()
		}
	}()

	// Start the server process. On Linux+systemd we wrap each MCP child
	// inside its own transient user scope so systemd-oomd's per-cgroup
	// kill heuristic targets the misbehaving MCP, not the conductor.
	launchCmd, launchArgs, scopeWrapped, scopeUnit := wrapMCPCommand(
		fmt.Sprintf("%d", os.Getpid()), s.name, s.command, s.args)
	proc := exec.CommandContext(ctx, launchCmd, launchArgs...)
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
		s.lastError = err
		if s.status == StatusStarting {
			s.status = StatusFailed
		}
		s.mu.Unlock()
		return fmt.Errorf("failed to start HTTP server: %w", err)
	}
	// Process is now alive and owns logWriter via Stderr; deferred
	// fallback close must not run.
	processStarted = true

	httpLog.Info("server_process_started", slog.String("mcp", s.name), slog.Int("pid", proc.Process.Pid))

	// Allocate the per-spawn done-channel and publish the running process and
	// log writer under mu before launching the watcher so a concurrent Stop
	// can reap the child and close logWriter without racing Start.
	done := make(chan struct{})
	s.mu.Lock()
	s.logFile = logFile
	s.logWriter = logWriter
	s.process = proc
	s.processDone = done
	s.startedByUs = true
	s.mu.Unlock()

	// Monitor process exit in background
	go func() {
		err := proc.Wait()
		// Log before closing done: Stop, killLeftoverProcess and the
		// waitReady failure path treat done as "the monitor is finished",
		// so nothing this goroutine does outside mu may happen after it.
		// Logging after close(done) let the exit record land after
		// process_stopped and raced anything that runs once Stop returns.
		if err != nil {
			httpLog.Warn("process_exit_error", slog.String("mcp", s.name), slog.String("error", err.Error()))
		} else {
			httpLog.Info("process_exited", slog.String("mcp", s.name))
		}
		// Close before taking mu: Stop waits on done while holding mu.
		close(done)
		s.mu.Lock()
		// Only mark as failed if we were running (not during shutdown)
		if s.status == StatusRunning {
			s.status = StatusFailed
			s.lastError = err
		}
		s.mu.Unlock()
	}()

	// Wait for server to become ready
	if err := s.waitReady(ctx, done); err != nil {
		// Caller has no Stop() path on a failed Start, so we must
		// clean up the child + log FD ourselves here. Without this,
		// every Start cycle of an unhealthy MCP leaked one log FD
		// (TestHTTPServer_Start_FailingCommand_NoFDLeak, v1.9
		// release blocker). Kill the process group, then wait on processDone
		// (closed by monitorProcess after Wait()) before closing logWriter
		// so the child's stderr can't write into a closed file.
		if proc.Process != nil {
			if kerr := syscall.Kill(-proc.Process.Pid, syscall.SIGKILL); kerr != nil {
				_ = proc.Process.Kill()
			}
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			httpLog.Warn("waitready_reap_timeout",
				slog.String("mcp", s.name))
		}
		s.mu.Lock()
		if s.logWriter == logWriter {
			_ = s.logWriter.Close()
			s.logWriter = nil
		}
		s.lastError = err
		if s.status == StatusStarting {
			s.status = StatusFailed
		}
		s.mu.Unlock()
		return fmt.Errorf("HTTP server %s failed to become ready: %w", s.name, err)
	}

	s.mu.Lock()
	if ctx.Err() != nil || s.status == StatusStopped {
		s.mu.Unlock()
		return fmt.Errorf("HTTP server %s stopped during startup", s.name)
	}
	s.status = StatusRunning
	s.startedByUs = true
	s.mu.Unlock()

	httpLog.Info("server_ready", slog.String("mcp", s.name), slog.String("url", logging.RedactURL(s.url)))
	return nil
}

// Stop stops the HTTP server process
func (s *HTTPServer) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Cancel context to trigger graceful shutdown
	if s.cancel != nil {
		s.cancel()
	}

	// Only kill process if we started it
	if s.process != nil && s.startedByUs && s.processDone != nil {
		// Context cancel triggers SIGTERM, WaitDelay handles escalation.
		// Wait on processDone, not s.process.Wait(): monitorProcess already
		// Waits on this Cmd, and a second Wait races it and can block forever.
		done := s.processDone
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			httpLog.Warn("process_wait_timeout", slog.String("mcp", s.name))
			// #1163: SIGKILL the entire process group (negative pid), not just
			// the leader, so grandchildren cannot be orphaned under PID 1.
			if s.process.Process != nil {
				_ = syscall.Kill(-s.process.Process.Pid, syscall.SIGKILL)
			}
			<-done
		}
		httpLog.Info("process_stopped", slog.String("mcp", s.name))
	} else if s.process == nil && !s.startedByUs {
		httpLog.Info("external_server_disconnected", slog.String("mcp", s.name))
	}

	// Close log writer once
	if s.logWriter != nil {
		_ = s.logWriter.Close()
		s.logWriter = nil
	}

	s.status = StatusStopped
	return nil
}

// isURLReachable checks if the URL is reachable with a short timeout
func (s *HTTPServer) isURLReachable() bool {
	client := &http.Client{
		Timeout: 1 * time.Second,
	}

	resp, err := client.Get(s.healthCheckURL)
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
		if s.isURLReachable() {
			return nil
		}

		// Wait before next poll
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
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
