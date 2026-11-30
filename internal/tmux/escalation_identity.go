package tmux

import "context"

// ensureProcessesDead (tmux.go) decides to escalate against a pid once, before
// SIGTERM, by checking that it is alive and that its comm is on the
// isOurProcess allowlist. It then waits a second and SIGKILLs whatever still
// answers kill(pid, 0). That probe says "some process holds this number", not
// "the process we judged": a survivor that obeyed SIGTERM and exited inside the
// grace can have its pid reissued, and the SIGKILL then lands on a stranger.
//
// The fix is the same guard softKillProcessChecked uses for the control-client
// sweeps: take the process's start-time identity when the decision is made,
// and re-check it (and the allowlist) immediately before the SIGKILL. A pid
// that fails either check is left alone and logged as unverified.

// captureEscalationIdentity records the start-time identity of pid at the
// moment ensureProcessesDead decides to signal it. An unreadable identity is
// recorded as "", which sigkillTargetStillOurs refuses: with nothing tying the
// pid to the process that was judged, the SIGKILL is not sent.
func captureEscalationIdentity(pid int) string {
	identity, err := processIdentityOf(context.Background(), pid)
	if err != nil {
		return ""
	}
	return identity
}

// sigkillTargetStillOurs reports whether pid is still the incarnation whose
// identity was captured before SIGTERM AND still passes the allowlist. Both
// must hold for the SIGKILL to be sent; either failing means the pid may have
// changed hands, so the kill is skipped.
//
// This narrows the reuse window to the gap between this check and kill(2); it
// does not close it (that needs pidfd_send_signal). See softKillProcessChecked.
func sigkillTargetStillOurs(pid int, identity string) bool {
	if !stillSameIncarnation(context.Background(), pid, identity) {
		return false
	}
	return isOurProcess(pid)
}
