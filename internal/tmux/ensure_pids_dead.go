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
	for _, pid := range alive {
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

// filterAliveOurProcesses returns the subset of `pids` that are still
// alive AND match one of our known-process binaries (PID reuse guard).
func filterAliveOurProcesses(pids []int, deadline time.Time) (alive, unverified []int) {
	for idx, pid := range pids {
		if pid <= 0 {
			continue
		}
		if !time.Now().Before(deadline) {
			// No budget left for a ps probe. Still distinguish dead from
			// alive with the cheap signal-0 check, so a short overall timeout
			// does not report an already-dead pid as "unverified".
			for _, rest := range pids[idx:] {
				if rest <= 0 {
					continue
				}
				proc, err := os.FindProcess(rest)
				if err != nil {
					continue
				}
				if err := proc.Signal(syscall.Signal(0)); err != nil {
					continue // dead
				}
				unverified = append(unverified, rest)
			}
			break
		}
		proc, err := os.FindProcess(pid)
		if err != nil {
			continue
		}
		if err := proc.Signal(syscall.Signal(0)); err != nil {
			continue // already dead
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

// isOurProcessLoose mirrors isOurProcess (tmux.go) with a broader
// allowlist so EnsurePIDsDead can reap any pane-descendant process the
// callers hand it (the existing tmux.go guard is narrower because it
// runs on a hot-path during respawn). Includes "dash" / "sleep" so the
// test harness (sh -c 'trap "" HUP; sleep …', where /bin/sh is dash
// on Debian/Ubuntu) exercises the real primitive.
//
// The PID-reuse concern is bounded by the short capture→kill window;
// callers that care about stricter filtering can pre-filter before
// handing PIDs in.
func isOurProcessLoose(pid int) (bool, error) {
	return isOurProcessLooseWithin(pid, procProbeTimeout)
}

// isOurProcessLooseWithin is isOurProcessLoose with an explicit probe budget.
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

	_, oldPIDs := s.getPaneProcessTree()

	// Bounded — see tmuxMutationTimeout. This must use the same per-session
	// socket-aware command construction as Spawn and Exists: an unqualified
	// `tmux kill-session` targets the host default server while Exists probes
	// s.SocketName, so a custom-socket source could survive a purported
	// synchronous stop.
	killCtx, cancelKill := context.WithTimeout(context.Background(), tmuxMutationTimeout)
	defer cancelKill()
	killErr := commandRun(s.tmuxCmdContext(killCtx, "kill-session", "-t", s.Name))

	reapErr := EnsurePIDsDead(oldPIDs, 3*time.Second)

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
