package autostart

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// Default reconciler timings and retry limits.
const (
	DefaultPollInterval  = 15 * time.Second
	DefaultRetryInterval = 60 * time.Second
	DefaultMaxAttempts   = 3
	DefaultStartTimeout  = 90 * time.Second
)

var autostartLog = logging.ForComponent(logging.CompSession)

// SessionProvider returns local sessions keyed by session ID for a profile.
type SessionProvider interface {
	ListLocalSessions(ctx context.Context) (map[string]SessionInfo, error)
}

// SessionStarter starts one session by ID. alreadyRunning reports that the
// session was already live when start ran, which counts as handled for this
// boot.
type SessionStarter interface {
	StartSession(ctx context.Context, id string) (alreadyRunning bool, err error)
}

// PassResult summarizes one ReconcileOnce sweep for a single profile.
type PassResult struct {
	BootID         string `json:"boot_id"`
	Enabled        int    `json:"enabled"`
	AlreadyRunning int    `json:"already_running"`
	Started        int    `json:"started"`
	Failed         int    `json:"failed"`
	Skipped        int    `json:"skipped"`
	RetryExhausted int    `json:"retry_exhausted"`
}

// Reconciler enforces opt-in, once-per-boot startup for a profile's Store.
type Reconciler struct {
	Store         *Store
	Provider      SessionProvider
	Starter       SessionStarter
	BootID        func() (string, error)
	Now           func() time.Time
	RetryInterval time.Duration
	MaxAttempts   int
	StartTimeout  time.Duration
	Log           *slog.Logger
}

func (r *Reconciler) bootID() (string, error) {
	if r.BootID != nil {
		return r.BootID()
	}
	return CurrentBootID()
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reconciler) retryInterval() time.Duration {
	if r.RetryInterval > 0 {
		return r.RetryInterval
	}
	return DefaultRetryInterval
}

func (r *Reconciler) maxAttempts() int {
	if r.MaxAttempts > 0 {
		return r.MaxAttempts
	}
	return DefaultMaxAttempts
}

func (r *Reconciler) startTimeout() time.Duration {
	if r.StartTimeout > 0 {
		return r.StartTimeout
	}
	return DefaultStartTimeout
}

func (r *Reconciler) logger() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return autostartLog
}

// ReconcileOnce runs a single once-per-boot startup sweep for the store's
// profile. It is safe to call repeatedly on a poll timer: once every enabled
// token is handled for the current boot, subsequent passes return without
// touching session storage or tmux.
func (r *Reconciler) ReconcileOnce(ctx context.Context) (PassResult, error) {
	if r.Store == nil {
		return PassResult{}, fmt.Errorf("autostart store is nil")
	}
	if r.Provider == nil {
		return PassResult{}, fmt.Errorf("autostart session provider is nil")
	}
	if r.Starter == nil {
		return PassResult{}, fmt.Errorf("autostart session starter is nil")
	}

	bootID, err := r.bootID()
	if err != nil {
		return PassResult{}, fmt.Errorf("resolve boot id: %w", err)
	}
	res := PassResult{BootID: bootID}

	ledger, err := r.Store.ReadLedger()
	if err != nil {
		return res, err
	}
	ledgerDirty := false
	if ledger.BootID != bootID {
		ledger = newLedger(bootID)
		ledgerDirty = true
	}

	var enabled map[string]Entry
	if err := r.Store.WithRegistryLock(func() error {
		var readErr error
		enabled, readErr = r.Store.ReadRegistry()
		return readErr
	}); err != nil {
		return res, err
	}
	res.Enabled = len(enabled)

	// Prune tokens that were disabled or replaced so boot-state.json stays small.
	activeTokens := make(map[string]struct{}, len(enabled))
	for _, entry := range enabled {
		activeTokens[entry.Token] = struct{}{}
	}
	for tok := range ledger.Handled {
		if _, ok := activeTokens[tok]; !ok {
			delete(ledger.Handled, tok)
			ledgerDirty = true
		}
	}
	for tok := range ledger.Attempts {
		if _, ok := activeTokens[tok]; !ok {
			delete(ledger.Attempts, tok)
			ledgerDirty = true
		}
	}

	if ledgerDirty && (len(enabled) > 0 || fileExists(r.Store.LedgerPath())) {
		if err := r.Store.WriteLedger(ledger); err != nil {
			return res, err
		}
	}

	pendingIDs := make([]string, 0, len(enabled))
	for id, entry := range enabled {
		if !ledger.Handled[entry.Token] {
			pendingIDs = append(pendingIDs, id)
		}
	}
	if len(pendingIDs) == 0 {
		return res, nil
	}
	sort.Strings(pendingIDs)

	sessions, err := r.Provider.ListLocalSessions(ctx)
	if err != nil {
		return res, fmt.Errorf("list local sessions: %w", err)
	}

	log := r.logger()
	maxAttempts := r.maxAttempts()
	retryInterval := r.retryInterval()

	for _, id := range pendingIDs {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		entry := enabled[id]
		token := entry.Token

		sess, ok := sessions[id]
		if !ok || sess.Remote || sess.Archived || sess.Queued {
			res.Skipped++
			continue
		}

		prev := ledger.Attempts[token]
		if prev.Count >= maxAttempts {
			res.RetryExhausted++
			continue
		}
		if prev.Count > 0 && r.now().Sub(prev.When) < retryInterval {
			res.Skipped++
			continue
		}

		// Re-check under registry.lock right before starting so a concurrent
		// disable or off/on toggle takes effect immediately.
		stillEnabled := false
		if err := r.Store.WithRegistryLock(func() error {
			current, readErr := r.Store.ReadRegistry()
			if readErr != nil {
				return readErr
			}
			cur, exists := current[id]
			stillEnabled = exists && cur.Token == token
			return nil
		}); err != nil {
			return res, err
		}
		if !stillEnabled {
			res.Skipped++
			continue
		}

		// A live session (tmux exists, or active non-stale status) is already
		// handled for this boot; never restart it. Idle without a live tmux
		// session is ambiguous, so we delegate to SessionStarter (session start).
		if sess.Exists || (isActiveStatus(sess.Status) && !strings.EqualFold(sess.StatusSource, "stale")) {
			ledger.Handled[token] = true
			if err := r.Store.WriteLedger(ledger); err != nil {
				return res, err
			}
			res.AlreadyRunning++
			log.Info("autostart_already_running",
				slog.String("session_id", id),
				slog.String("title", sess.Title),
				slog.String("status", sess.Status),
			)
			continue
		}

		attemptNum := prev.Count + 1
		ledger.Attempts[token] = Attempt{Count: attemptNum, When: r.now().UTC()}
		if err := r.Store.WriteLedger(ledger); err != nil {
			return res, err
		}
		log.Info("autostart_starting",
			slog.String("session_id", id),
			slog.String("title", sess.Title),
			slog.Int("attempt", attemptNum),
			slog.Int("max_attempts", maxAttempts),
		)

		startCtx, cancel := context.WithTimeout(ctx, r.startTimeout())
		alreadyRunning, startErr := r.Starter.StartSession(startCtx, id)
		cancel()

		if startErr == nil || alreadyRunning {
			ledger.Handled[token] = true
			if err := r.Store.WriteLedger(ledger); err != nil {
				return res, err
			}
			if alreadyRunning {
				res.AlreadyRunning++
				log.Info("autostart_already_running",
					slog.String("session_id", id),
					slog.String("title", sess.Title),
				)
			} else {
				res.Started++
				log.Info("autostart_started",
					slog.String("session_id", id),
					slog.String("title", sess.Title),
					slog.Int("attempt", attemptNum),
				)
			}
			continue
		}

		res.Failed++
		log.Warn("autostart_start_failed",
			slog.String("session_id", id),
			slog.String("title", sess.Title),
			slog.Int("attempt", attemptNum),
			slog.String("error", startErr.Error()),
		)
		if attemptNum >= maxAttempts {
			res.RetryExhausted++
			log.Warn("autostart_retry_limit_reached",
				slog.String("session_id", id),
				slog.String("title", sess.Title),
				slog.Int("attempts", attemptNum),
			)
		}
	}

	return res, nil
}

// RunLoop acquires an exclusive non-blocking lock at lockPath, runs step once
// immediately, and then repeats every pollInterval until ctx is cancelled.
// Returns ErrLockBusy if another autostart daemon holds lockPath.
func RunLoop(ctx context.Context, lockPath string, pollInterval time.Duration, log *slog.Logger, step func(context.Context) error) error {
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	if log == nil {
		log = autostartLog
	}
	return withFileLock(lockPath, true, func() error {
		log.Info("autostart_daemon_started", slog.Duration("poll_interval", pollInterval))
		defer log.Info("autostart_daemon_stopped")

		runStep := func() {
			if err := step(ctx); err != nil && ctx.Err() == nil {
				log.Warn("autostart_scan_failed", slog.String("error", err.Error()))
			}
		}

		runStep()
		if ctx.Err() != nil {
			return nil
		}

		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				runStep()
			}
		}
	})
}

func isActiveStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "waiting", "starting":
		return true
	default:
		return false
	}
}
