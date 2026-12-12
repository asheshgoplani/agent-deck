package tmux

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// errProbeTimeout says a probe COULD NOT ANSWER, as opposed to answering "no
// such process". The distinction matters: callers drop a pid that is "not
// ours", and dropping a live process that is ours is how a reap silently
// succeeds while the process survives.
var errProbeTimeout = errors.New("process probe timed out")

// procProbeTimeout bounds one external probe (ps, pgrep) that reads /proc.
//
// Those probes are not guaranteed to return: a task in uninterruptible sleep
// can hold / be waiting on the mmap lock of a page-in or swapoff stream, and
// the probe then blocks in the kernel with no deadline of its own. Every
// caller here runs inside a teardown (`stop`, `session remove`, respawn), so
// one such task used to hang the operation for as long as the stall lasted.
// Measured 2026-11-30 on a host stuck in D state: `agent-deck session remove`
// never returned; a SIGQUIT showed it in `ps -eo pid=,ppid=,comm=`.
var procProbeTimeout = 3 * time.Second

// procProbeBudget bounds a whole per-pid walk (paneProcessTree,
// filterAliveOurProcesses). Bounding each probe individually is not enough on
// a stalled host: 3 s per pid adds up to minutes for a 40-pid pane tree.
var procProbeBudget = 3 * time.Second

// procProbeWaitDelay is the Cmd.WaitDelay for a probe. Once the context kills
// the probe, Wait abandons a stdio pipe that a grandchild still holds instead
// of waiting for it, mirroring tmuxSubprocessWaitDelay.
const procProbeWaitDelay = time.Second

// procProbeOutput runs an external probe with the default budget.
func procProbeOutput(name string, args ...string) ([]byte, error) {
	return procProbeOutputWithin(procProbeTimeout, name, args...)
}

// procProbeOutputWithin runs an external probe with both bounds: the context
// bounds the process lifetime, WaitDelay bounds the pipe drain after the kill.
//
// This relies on the probe dying on SIGKILL: CommandContext cancels by killing
// the child, and Cmd.Wait still waits for that child to be reaped. A probe that
// ignored SIGKILL would therefore outlive the context, which the caller cannot
// distinguish from a slower answer; ps and pgrep do not ignore it.
func procProbeOutputWithin(budget time.Duration, name string, args ...string) ([]byte, error) {
	if budget <= 0 {
		return nil, fmt.Errorf("%w: no budget left for %s", errProbeTimeout, name)
	}
	if budget > procProbeTimeout {
		budget = procProbeTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = procProbeWaitDelay
	out, err := commandOutput(cmd)
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("%w: %s did not answer within %s", errProbeTimeout, name, budget)
	}
	return out, err
}

// remainingBudget returns the time left before deadline, or 0 when it passed.
func remainingBudget(deadline time.Time) time.Duration {
	remaining := time.Until(deadline)
	if remaining < 0 {
		return 0
	}
	return remaining
}

// uniquePIDs returns pids with duplicates removed, preserving order.
func uniquePIDs(pids []int) []int {
	seen := make(map[int]struct{}, len(pids))
	out := pids[:0]
	for _, pid := range pids {
		if _, ok := seen[pid]; ok {
			continue
		}
		seen[pid] = struct{}{}
		out = append(out, pid)
	}
	return out
}
