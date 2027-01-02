package autostart

import (
	"context"
	"errors"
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

// ErrSessionUnstable indicates that repeated refreshes observed concurrent changes.
var ErrSessionUnstable = errors.New("session changed during refresh")

// StartOutcome classifies the result of one SessionStarter.StartSession call.
type StartOutcome int

const (
	// StartOutcomeFailed means the start failed and can safely be retried.
	StartOutcomeFailed StartOutcome = iota
	// StartOutcomeStarted means the session was freshly started and confirmed.
	StartOutcomeStarted
	// StartOutcomeAlreadyRunning means the session was already live.
	StartOutcomeAlreadyRunning
	// StartOutcomeQueued means the session was queued by its group's
	// max_concurrent cap rather than started now.
	StartOutcomeQueued
	// StartOutcomeSpawnedUnsaved means tmux spawn + verification succeeded, but
	// post-start state persistence returned an error. The boot ledger still
	// marks the token handled so stopping the session manually won't re-spawn it.
	StartOutcomeSpawnedUnsaved
	// StartOutcomeUncertain means a spawn cannot be ruled out.
	StartOutcomeUncertain
)

// SessionProvider returns local sessions keyed by session ID for a profile.
type SessionProvider interface {
	ListLocalSessions(ctx context.Context) (map[string]SessionInfo, error)
}

// SessionRefresher is optionally implemented by a SessionProvider to re-read
// one session's fresh persisted/live state right before spawning it, narrowing
// the window for a concurrent manual stop or archive after the initial scan.
type SessionRefresher interface {
	RefreshSession(ctx context.Context, id string) (SessionInfo, bool, error)
}

// SessionStarter starts one session by ID and reports the structured outcome.
type SessionStarter interface {
	StartSession(ctx context.Context, id string) (StartOutcome, error)
}

// PassResult summarizes one ReconcileOnce sweep for a single profile.
type PassResult struct {
	BootID         string   `json:"boot_id"`
	Enabled        int      `json:"enabled"`
	AlreadyRunning int      `json:"already_running"`
	Started        int      `json:"started"`
	Queued         int      `json:"queued,omitempty"`
	AuthHeld       int      `json:"auth_held,omitempty"`
	AuthHoldNotes  []string `json:"auth_hold_notes,omitempty"`
	Failed         int      `json:"failed"`
	Retryable      int      `json:"retryable,omitempty"`
	Skipped        int      `json:"skipped"`
	RetryExhausted int      `json:"retry_exhausted"`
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
// profile under the profile's reconcile lock. Concurrent invocations (whether
// from the boot service, --once, --watch, or --all-profiles) are serialized so
// ledger updates cannot race or double-start a session.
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

	var res PassResult
	err := r.Store.WithReconcileLock(ctx, func() error {
		var passErr error
		res, passErr = r.reconcileLocked(ctx)
		return passErr
	})
	return res, err
}

func (r *Reconciler) reconcileLocked(ctx context.Context) (PassResult, error) {
	bootID, err := r.bootID()
	if err != nil {
		return PassResult{}, fmt.Errorf("resolve boot id: %w", err)
	}
	if strings.TrimSpace(bootID) == "" {
		return PassResult{}, fmt.Errorf("empty boot id")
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
	if err := withFileLockContext(ctx, r.Store.RegistryLockPath(), func() error {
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
	var firstErr error

	for _, id := range pendingIDs {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		entry := enabled[id]
		token := entry.Token

		sess, ok := sessions[id]
		if !ok || sess.ID != id || sess.Remote || sess.Archived || sess.Queued || sess.ForeignServer {
			res.Skipped++
			continue
		}

		// Re-check under registry.lock before deciding so a concurrent disable
		// or off/on toggle takes effect immediately.
		stillEnabled := false
		if err := withFileLockContext(ctx, r.Store.RegistryLockPath(), func() error {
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

		// Observe live sessions BEFORE applying retry backoff/limits: if a user
		// manually started a session after an earlier failed attempt, observing
		// it live marks this boot's token handled so a subsequent manual stop
		// will not trigger another automatic start.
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

		// A deliberate stop (`session stop`, TUI/web stop, or clean /exit) wins
		// across reboots until the user starts the session again.
		if sess.DeliberatelyStopped {
			res.Skipped++
			log.Info("autostart_skipped_deliberately_stopped",
				slog.String("session_id", id),
				slog.String("title", sess.Title),
			)
			continue
		}

		// Automatic restarts cannot fix broken credentials and race rotating
		// refresh tokens, so skip auth-held sessions and report the remedy.
		if sess.AuthHeld {
			res.Skipped++
			res.AuthHeld++
			res.AuthHoldNotes = append(res.AuthHoldNotes, formatAuthHoldNote(id, sess.Title, sess.AuthRemedy))
			log.Warn("autostart_skipped_auth_hold",
				slog.String("session_id", id),
				slog.String("title", sess.Title),
				slog.String("remedy", sess.AuthRemedy),
			)
			continue
		}

		prev := ledger.Attempts[token]
		if prev.Count >= maxAttempts {
			res.RetryExhausted++
			continue
		}
		if prev.Count > 0 {
			if elapsed := r.now().Sub(prev.When); elapsed >= 0 && elapsed < retryInterval {
				res.Skipped++
				res.Retryable++
				continue
			}
		}

		// Re-read the session's live/persisted state right before spawning when
		// supported so a deliberate stop, archive, or manual start after the
		// initial ListLocalSessions snapshot is respected immediately.
		if refresher, ok := r.Provider.(SessionRefresher); ok {
			fresh, exists, refreshErr := refresher.RefreshSession(ctx, id)
			if errors.Is(refreshErr, ErrSessionUnstable) {
				res.Skipped++
				res.Retryable++
				continue
			}
			if refreshErr != nil {
				if ctx.Err() != nil {
					return res, ctx.Err()
				}
				log.Warn("autostart_session_refresh_failed",
					slog.String("session_id", id),
					slog.String("title", sess.Title),
					slog.String("error", refreshErr.Error()),
				)
				if firstErr == nil {
					firstErr = fmt.Errorf("refresh session %q before start: %w", id, refreshErr)
				}
				res.Skipped++
				res.Retryable++
				continue
			}
			if !exists || fresh.ID != id || fresh.Remote || fresh.Archived || fresh.Queued || fresh.ForeignServer {
				res.Skipped++
				continue
			}
			if fresh.Exists || (isActiveStatus(fresh.Status) && !strings.EqualFold(fresh.StatusSource, "stale")) {
				ledger.Handled[token] = true
				if err := r.Store.WriteLedger(ledger); err != nil {
					return res, err
				}
				res.AlreadyRunning++
				log.Info("autostart_already_running",
					slog.String("session_id", id),
					slog.String("title", fresh.Title),
					slog.String("status", fresh.Status),
				)
				continue
			}
			if fresh.DeliberatelyStopped {
				res.Skipped++
				log.Info("autostart_skipped_deliberately_stopped",
					slog.String("session_id", id),
					slog.String("title", fresh.Title),
				)
				continue
			}
			if fresh.AuthHeld {
				res.Skipped++
				res.AuthHeld++
				res.AuthHoldNotes = append(res.AuthHoldNotes, formatAuthHoldNote(id, fresh.Title, fresh.AuthRemedy))
				log.Warn("autostart_skipped_auth_hold",
					slog.String("session_id", id),
					slog.String("title", fresh.Title),
					slog.String("remedy", fresh.AuthRemedy),
				)
				continue
			}
			sess = fresh
		}

		attemptNum := prev.Count + 1
		stillEnabled = false

		// Serialize the final token check and durable reservation with
		// registry changes. A disable after reservation may race the start.
		if err := withFileLockContext(ctx, r.Store.RegistryLockPath(), func() error {
			current, err := r.Store.ReadRegistry()
			if err != nil {
				return err
			}
			cur, exists := current[id]
			if !exists || cur.Token != token {
				return nil
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			stillEnabled = true

			// Reserve this boot before invoking the child. A crash after this
			// write may miss a start, but cannot repeat a possible spawn.
			ledger.Attempts[token] = Attempt{Count: attemptNum, When: r.now().UTC()}
			ledger.Handled[token] = true
			return r.Store.WriteLedger(ledger)
		}); err != nil {
			return res, err
		}
		if !stillEnabled {
			res.Skipped++
			continue
		}

		log.Info("autostart_starting",
			slog.String("session_id", id),
			slog.String("title", sess.Title),
			slog.Int("attempt", attemptNum),
			slog.Int("max_attempts", maxAttempts),
		)

		// reconcile.lock still serializes all ledger writers.
		startCtx, cancel := context.WithTimeout(ctx, r.startTimeout())
		outcome, startErr := r.Starter.StartSession(startCtx, id)
		if outcome == StartOutcomeFailed && startCtx.Err() == context.DeadlineExceeded {
			outcome = StartOutcomeUncertain
			startErr = startCtx.Err()
		}
		cancel()

		switch outcome {
		case StartOutcomeStarted:
			res.Started++
			log.Info("autostart_started",
				slog.String("session_id", id),
				slog.String("title", sess.Title),
				slog.Int("attempt", attemptNum),
			)
		case StartOutcomeAlreadyRunning:
			res.AlreadyRunning++
			log.Info("autostart_already_running",
				slog.String("session_id", id),
				slog.String("title", sess.Title),
			)
		case StartOutcomeQueued:
			// No spawn occurred. Restore the previous retry state.
			delete(ledger.Handled, token)
			if prev.Count == 0 {
				delete(ledger.Attempts, token)
			} else {
				ledger.Attempts[token] = prev
			}
			if err := r.Store.WriteLedger(ledger); err != nil {
				return res, err
			}
			res.Queued++
			res.Skipped++
			log.Info("autostart_queued",
				slog.String("session_id", id),
				slog.String("title", sess.Title),
			)
		case StartOutcomeSpawnedUnsaved:
			// The pre-start reservation protects the confirmed spawn.
			res.Failed++
			errText := ""
			if startErr != nil {
				errText = startErr.Error()
			}
			log.Warn("autostart_started_save_failed",
				slog.String("session_id", id),
				slog.String("title", sess.Title),
				slog.String("error", errText),
			)
		default:
			res.Failed++
			errText := "unknown error"
			if startErr != nil {
				errText = startErr.Error()
			}
			log.Warn("autostart_start_failed",
				slog.String("session_id", id),
				slog.String("title", sess.Title),
				slog.Int("attempt", attemptNum),
				slog.String("error", errText),
			)
			if outcome != StartOutcomeFailed {
				// An uncertain outcome retains the durable reservation.
				continue
			}
			delete(ledger.Handled, token)
			if err := r.Store.WriteLedger(ledger); err != nil {
				return res, err
			}
			if attemptNum >= maxAttempts {
				res.RetryExhausted++
				log.Warn("autostart_retry_limit_reached",
					slog.String("session_id", id),
					slog.String("title", sess.Title),
					slog.Int("attempts", attemptNum),
				)
			} else {
				res.Retryable++
			}
		}
	}

	return res, firstErr
}

func formatAuthHoldNote(id, title, remedy string) string {
	label := strings.TrimSpace(title)
	if label == "" {
		label = id
	} else if id != "" {
		label = fmt.Sprintf("%s (%s)", label, id)
	}
	remedy = strings.TrimSpace(remedy)
	if remedy == "" {
		remedy = "credentials need attention; run /login (or repair credentials), then restart manually"
	}
	return fmt.Sprintf("%s: %s", label, remedy)
}

// RunBootPass executes a bounded once-per-boot reconciliation pass. When step
// reports remaining retryable failures or returns a transient scan error, it
// waits retryInterval between rounds up to maxAttempts total rounds. If the
// final round still returns a scan error, that error is returned to the caller
// rather than reporting successful completion.
func RunBootPass(ctx context.Context, retryInterval time.Duration, maxAttempts int, log *slog.Logger, step func(context.Context) (hasRetryable bool, err error)) error {
	if retryInterval <= 0 {
		retryInterval = DefaultRetryInterval
	}
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
	}
	if log == nil {
		log = autostartLog
	}

	var lastErr error
	for round := 1; round <= maxAttempts; round++ {
		if ctx.Err() != nil {
			return nil
		}
		hasRetryable, err := step(ctx)
		lastErr = err
		if err != nil && ctx.Err() == nil {
			log.Warn("autostart_scan_failed", slog.Int("round", round), slog.String("error", err.Error()))
		}
		shouldRetry := hasRetryable || (err != nil && ctx.Err() == nil)
		if !shouldRetry || round == maxAttempts {
			if ctx.Err() != nil {
				return nil
			}
			return lastErr
		}
		timer := time.NewTimer(retryInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return nil
		case <-timer.C:
		}
	}
	return lastErr
}

// RunLoop acquires an exclusive non-blocking lock at lockPath, runs step once
// immediately, and then repeats every pollInterval until ctx is cancelled.
// Returns ErrLockBusy if another watch loop holds lockPath.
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
