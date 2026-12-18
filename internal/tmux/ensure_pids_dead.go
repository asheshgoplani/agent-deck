// Package tmux — synchronous process-tree reap primitives (issue #59,
// v1.7.68).
//
// Session.Kill always ran the SIGTERM→SIGKILL escalation in a
// background goroutine. In short-lived CLI processes (`agent-deck
// remove`, `agent-deck session remove --force`) the goroutine was
// aborted when the CLI exited, leaving any SIGHUP-immune child (e.g.
// claude 2.1.27+) running indefinitely. The orphan observed
// 2026-04-22 (PID 321456, 33 hours old, AGENTDECK_INSTANCE_ID set,
// registry row gone) is the production manifestation.
//
// EnsurePIDsDead is the synchronous companion: when it returns, all
// given PIDs are dead (or the timeout has fired). Session.KillAndWait
// wraps that behaviour at the tmux-session level for callers that
// want a one-shot "kill everything and be sure".

package tmux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// EnsurePIDsDead blocks until every pid in `pids` is dead (signal-0
// probe fails) or `timeout` elapses. Escalates SIGTERM → SIGKILL with
// a 500ms pause between stages. A zero-length slice is a no-op.
//
// Callers in CLI processes should use this instead of scheduling
// ensureProcessesDead on a goroutine — see issue #59.
//
// The PID-reuse guard in isOurProcess is preserved: if a captured PID
// has been recycled into an unrelated process, it's skipped.
func EnsurePIDsDead(pids []int, timeout time.Duration) error {
	if len(pids) == 0 {
		return nil
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}

	deadline := time.Now().Add(timeout)

	// Stage 1: brief settle — give whatever earlier signal (SIGHUP from
	// `tmux kill-session`) a chance to take effect before we escalate.
	sleepUntilOrDuration(deadline, 250*time.Millisecond)

	alive, unverified := filterAliveOurProcesses(pids, deadline)
	if len(alive) == 0 {
		return processReapResult(unverified)
	}

	respawnLog.Info("ensure_pids_dead_sigterm",
		slog.Int("count", len(alive)),
		slog.Any("pids", alive))
	// Identity is captured here and checked right before each signal, so a pid
	// that changes hands before the SIGTERM or during the grace is not
	// signalled (escalation_identity.go). An unreadable identity fails closed.
	identities := make(map[int]string, len(alive))
	for _, pid := range alive {
		identities[pid] = captureEscalationIdentity(pid)
		stillOurs, probeErr := escalationTargetStillOurs(pid, identities[pid], isOurProcessLoose)
		if probeErr != nil {
			// The re-probe could not answer: signal nothing and report the pid as
			// unverified, so EnsurePIDsDead still tells the caller its death is
			// unproven instead of silently succeeding.
			respawnLog.Warn("ensure_pids_dead_sigterm_skipped_probe_timeout",
				slog.Int("pid", pid),
				slog.String("error", probeErr.Error()))
			unverified = append(unverified, pid)
			continue
		}
		if !stillOurs {
			respawnLog.Warn("ensure_pids_dead_sigterm_skipped_identity_unverified", slog.Int("pid", pid))
			continue
		}
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Signal(syscall.SIGTERM)
		}
	}

	// Stage 2: give SIGTERM time to propagate.
	sleepUntilOrDuration(deadline, 750*time.Millisecond)

	stubborn, moreUnverified := filterAliveOurProcesses(alive, deadline)
	unverified = append(unverified, moreUnverified...)
	if len(stubborn) == 0 {
		return processReapResult(unverified)
	}

	respawnLog.Info("ensure_pids_dead_sigkill",
		slog.Int("count", len(stubborn)),
		slog.Any("pids", stubborn))
	for _, pid := range stubborn {
		stillOurs, probeErr := escalationTargetStillOurs(pid, identities[pid], isOurProcessLoose)
		if probeErr != nil {
			respawnLog.Warn("ensure_pids_dead_sigkill_skipped_probe_timeout",
				slog.Int("pid", pid),
				slog.String("error", probeErr.Error()))
			unverified = append(unverified, pid)
			continue
		}
		if !stillOurs {
			respawnLog.Warn("ensure_pids_dead_sigkill_skipped_identity_unverified", slog.Int("pid", pid))
			continue
		}
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Signal(syscall.SIGKILL)
		}
	}

	// Stage 3: wait for SIGKILL to complete, polling signal-0 so we
	// return as soon as they're all gone rather than sleeping blindly.
	for time.Now().Before(deadline) {
		stillAlive, timedOut := filterAliveOurProcesses(stubborn, deadline)
		unverified = append(unverified, timedOut...)
		if len(stillAlive) == 0 {
			return processReapResult(unverified)
		}
		stubborn = stillAlive
		time.Sleep(50 * time.Millisecond)
	}
	final, timedOut := filterAliveOurProcesses(stubborn, deadline)
	unverified = append(unverified, timedOut...)
	return processReapResult(append(final, unverified...))
}

func processReapResult(alive []int) error {
	alive = uniquePIDs(alive)
	if len(alive) == 0 {
		return nil
	}
	return fmt.Errorf("process reaping timed out; death unverified for captured PIDs %v", alive)
}

func killAndWaitResult(killErr, reapErr error, sessionExists bool) error {
	if !sessionExists {
		killErr = nil
	}
	return errors.Join(killErr, reapErr)
}

// sleepUntilOrDuration sleeps for min(d, until-now). Never past the
// deadline. Callers use this to respect an overall timeout budget
// while still pausing long enough for signals to settle.
func sleepUntilOrDuration(deadline time.Time, d time.Duration) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return
	}
	if d > remaining {
		d = remaining
	}
	time.Sleep(d)
}

// pidLivenessState is what a kill(pid, 0) probe established about a pid.
//
// The third state exists because "the probe failed" is not "the process is
// gone": on Linux a live process owned by another UID answers EPERM, and Go
// preserves that errno. Reading it as death is how a reap reports success
// while a captured descendant is still running.
type pidLivenessState int

const (
	livenessAlive pidLivenessState = iota
	livenessDead
	livenessUnknown // the probe could not answer; existence was not disproved
)

// pidSignalZero is the kill(pid, 0) seam: tests inject EPERM and the other
// errnos rather than depending on a real pid owned by another UID.
var pidSignalZero = func(pid int) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Signal(syscall.Signal(0))
}

// pidLivenessOf classifies a pid by the result of kill(pid, 0).
//
// Dead is claimed only when absence is established (ESRCH / ErrProcessDone).
// EPERM and any errno we do not recognise leave the process unproven, never
// dead: the caller reports those as "death unverified" instead of success.
func pidLivenessOf(pid int) pidLivenessState {
	err := pidSignalZero(pid)
	switch {
	case err == nil:
		return livenessAlive
	case errors.Is(err, os.ErrProcessDone), errors.Is(err, syscall.ESRCH):
		return livenessDead
	default:
		// Includes EPERM (alive, another UID) and transient probe errors.
		return livenessUnknown
	}
}

// filterAliveOurProcesses returns the subset of `pids` that are still
// alive AND match one of our known-process binaries (PID reuse guard), plus
// the pids whose state could not be verified.
func filterAliveOurProcesses(pids []int, deadline time.Time) (alive, unverified []int) {
	for idx, pid := range pids {
		if pid <= 0 {
			continue
		}
		if !time.Now().Before(deadline) {
			// No budget left for a ps probe. Still distinguish dead from
			// alive with the cheap signal-0 check, so a short overall timeout
			// does not report an already-dead pid as "unverified" — and so a
			// pid we are not allowed to signal is not mistaken for one that
			// exited.
			for _, rest := range pids[idx:] {
				if rest <= 0 {
					continue
				}
				if pidLivenessOf(rest) != livenessDead {
					unverified = append(unverified, rest)
				}
			}
			break
		}
		switch pidLivenessOf(pid) {
		case livenessDead:
			continue
		case livenessUnknown:
			// EPERM means the process exists under another UID: it is not ours
			// to signal, but it also must not be recorded as dead.
			unverified = append(unverified, pid)
			continue
		}
		ours, probeErr := isOurProcessLooseWithin(pid, remainingBudget(deadline))
		if errors.Is(probeErr, errProbeTimeout) {
			// A probe that could not answer must never be read as "not ours":
			// dropping the pid here would let EnsurePIDsDead return success
			// while the process is still alive. Report it as unverified.
			respawnLog.Warn("process_probe_timeout",
				slog.Int("pid", pid),
				slog.String("error", probeErr.Error()))
			unverified = append(unverified, pid)
			continue
		}
		if !ours {
			continue
		}
		alive = append(alive, pid)
	}
	return alive, unverified
}

// isOurProcessLoose is isOurProcessLooseWithin with the default per-probe
// budget, for callers that hold no shared deadline (the escalation identity
// re-checks run one pid at a time).
func isOurProcessLoose(pid int) (bool, error) {
	return isOurProcessLooseWithin(pid, procProbeTimeout)
}

// isOurProcessLooseWithin is the pid-reuse guard EnsurePIDsDead applies
// before signalling: does this pid still run one of the binaries a pane
// descendant can be? It mirrors isOurProcess (tmux.go) with a broader
// allowlist so EnsurePIDsDead can reap any pane-descendant process the callers
// hand it (the existing tmux.go guard is narrower because it runs on a
// hot-path during respawn). Includes "dash" / "sleep" so the test harness (sh
// -c 'trap "" HUP; sleep …', where /bin/sh is dash on Debian/Ubuntu) exercises
// the real primitive.
//
// The PID-reuse concern is bounded by the short capture→kill window; callers
// that care about stricter filtering can pre-filter before handing PIDs in.
//
// A timeout is returned as errProbeTimeout, distinct from "ps ran and this pid
// is not one of ours".
func isOurProcessLooseWithin(pid int, budget time.Duration) (bool, error) {
	// #nosec G204 -- "ps" is a fixed binary and the only varying arg is
	// strconv.Itoa(int), never external input.
	out, err := procProbeOutputWithin(budget, "ps", "-p", strconv.Itoa(pid), "-o", "comm=")
	if err != nil {
		if errors.Is(err, errProbeTimeout) {
			return false, err
		}
		return false, nil
	}
	name := strings.ToLower(strings.TrimSpace(string(out)))
	for _, known := range []string{"claude", "node", "zsh", "bash", "sh", "dash", "ash", "fish", "cat", "npm", "bun", "uv", "python", "sleep"} {
		if strings.Contains(name, known) {
			return true, nil
		}
	}
	return false, nil
}

// KillAndWait is the synchronous variant of Session.Kill. When it
// returns, tmux kill-session has been run AND every pane process we
// captured before the kill has been verified dead (or reaped via
// SIGTERM/SIGKILL). Intended for short-lived CLI processes where the
// goroutine scheduled by Kill would be aborted on exit.
//
// See issue #59 and the package-level docs above.
func (s *Session) KillAndWait() error {
	if pm := GetPipeManager(); pm != nil {
		pm.Disconnect(s.Name)
	}
	_ = os.Remove(s.LogFile())

	// Keep the discovery error: paneProcessTree returns the pids it found
	// before a walk timeout, and an incomplete walk is itself a teardown
	// failure — a descendant it never saw was never signalled. Errors that
	// mean the tree could not even be enumerated (a gone session, a failed
	// list-panes) leave nothing to escalate and are not reported here.
	_, oldPIDs, treeErr := s.paneProcessTree()
	switch {
	case treeErr == nil:
	case errors.Is(treeErr, errPaneTreeIncomplete):
		respawnLog.Warn("pane_process_tree_incomplete",
			slog.String("session", logging.SanitizeValue(s.TmuxName())),
			slog.Any("pids", oldPIDs),
			slog.String("error", treeErr.Error()))
	default:
		// The tree could not be enumerated at all (list-panes timed out or
		// failed, so there is nothing to escalate). Non-fatal, as before — but
		// not silent: an undiscovered descendant survives this teardown, and a
		// successful kill-session would otherwise be the only record. Same
		// event name as getPaneProcessTree's caller, so the gap stays greppable.
		respawnLog.Warn("pane_process_tree_probe_failed",
			slog.String("session", logging.SanitizeValue(s.TmuxName())),
			slog.String("error", treeErr.Error()))
		treeErr = nil
	}

	// Bounded — see tmuxMutationTimeout. This must use the same per-session
	// socket-aware command construction as Spawn and Exists: an unqualified
	// `tmux kill-session` targets the host default server while Exists probes
	// s.SocketName, so a custom-socket source could survive a purported
	// synchronous stop.
	killCtx, cancelKill := context.WithTimeout(context.Background(), tmuxMutationTimeout)
	defer cancelKill()
	name := s.TmuxName()
	killErr := commandRun(s.tmuxCmdContext(killCtx, "kill-session", "-t", name))
	if killErr == nil {
		forgetKilledSession(s.SocketName, name)
	}

	reapErr := EnsurePIDsDead(oldPIDs, 3*time.Second)
	// A partial walk covered only the pids it found; report the gap alongside
	// any reap failure rather than letting the escalation's success stand in
	// for a complete teardown.
	if treeErr != nil {
		reapErr = errors.Join(reapErr, treeErr)
	}

	// Killing an already-dead session is success (see Session.Kill): tmux
	// `kill-session` exits non-zero for a session that no longer exists. CLI
	// callers (`agent-deck remove` of a stopped session) must not fail on that.
	sessionExists := true
	if killErr != nil {
		exists, probeErr := s.ProbeExists()
		// Preserve the kill error unless absence was actually proved.
		sessionExists = probeErr != nil || exists
	}
	return killAndWaitResult(killErr, reapErr, sessionExists)
}
