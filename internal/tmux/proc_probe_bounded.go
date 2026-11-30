package tmux

import (
	"context"
	"os/exec"
	"time"
)

// procProbeTimeout bounds an external process probe (ps, pgrep) that reads
// /proc on our behalf.
//
// Those probes are not guaranteed to return: a task in uninterruptible sleep
// can hold / be waiting on the mmap lock of a page-in or swapoff stream, and
// the probe then blocks in the kernel with no deadline of its own. Every
// caller here runs inside a teardown (`stop`, `session remove`, respawn), so
// one such task used to hang the operation for as long as the stall lasted.
// Measured 2026-11-30 on a host stuck in D state: `agent-deck session remove`
// never returned; a SIGQUIT showed it in `ps -eo pid=,ppid=,comm=`.
//
// A timed-out probe is treated exactly like a failed one by each caller
// (no process table, no known name), which can only make the reap more
// conservative: it never signals a process it could not identify.
var procProbeTimeout = 3 * time.Second

// procProbeWaitDelay is the Cmd.WaitDelay for a probe. Once the context kills
// the probe, Wait abandons a stdio pipe that a grandchild still holds instead
// of waiting for it, mirroring tmuxSubprocessWaitDelay.
const procProbeWaitDelay = time.Second

// procProbeOutput runs an external probe with both bound: the context bounds
// the process lifetime, WaitDelay bounds the pipe drain after the kill.
func procProbeOutput(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), procProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = procProbeWaitDelay
	return commandOutput(cmd)
}
