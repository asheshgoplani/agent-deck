package tmux

import "context"

// The SIGTERM->SIGKILL escalations (ensureProcessesDead in tmux.go,
// EnsurePIDsDead in ensure_pids_dead.go) judge a pid once, by checking that it
// is alive and that its comm is on an allowlist, and then signal it over the
// next second or so. Between the judgement and each signal the judged process
// can exit and the kernel can hand its number to an unrelated process; kill(pid,
// 0) cannot tell the two apart, so without a further check the signal lands on
// the newcomer.
//
// The guard is the one softKillProcessChecked uses for the control-client
// sweeps: take the process's start-time identity when the pid is judged, and
// immediately before each signal require the allowlist to still match AND the
// identity to be unchanged. A pid that fails either check, or whose identity
// could not be read, is not signalled; callers log it as unverified.

// captureEscalationIdentity records the start-time identity of pid when an
// escalation decides to signal it. An unreadable identity is recorded as "",
// which escalationTargetStillOurs refuses: with nothing tying the pid to the
// process that was judged, no signal is sent.
func captureEscalationIdentity(pid int) string {
	identity, err := processIdentityOf(context.Background(), pid)
	if err != nil {
		return ""
	}
	return identity
}

// escalationTargetStillOurs reports whether pid may be signalled now: its comm
// is still accepted by ours, and it is still the incarnation identity was
// captured from.
//
// ours may itself fail: the process probes are bounded (see
// procProbeOutputWithin), so a probe that runs out of budget answers with
// errProbeTimeout instead of an answer. An unanswered probe is a third outcome,
// not a "no": it neither proves the pid changed hands nor permits a signal. It
// is returned as an error, and every caller responds by skipping the signal and
// leaving the pid alive and unverified — the only direction a timeout is allowed
// to move an escalation. Reading it as "not ours" instead would be safe but
// silent; reading it as "ours" would let a signal land on a pid nobody could
// classify.
//
// The allowlist is checked first and the identity second, so a match means
// the comm that was accepted belonged to the captured incarnation: had the pid
// changed hands between the two reads, the identity would differ.
//
// This narrows the reuse window to the gap between this check and kill(2); it
// does not close it (that needs pidfd_send_signal). See softKillProcessChecked.
func escalationTargetStillOurs(pid int, identity string, ours func(int) (bool, error)) (bool, error) {
	ok, err := ours(pid)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return stillSameIncarnation(context.Background(), pid, identity), nil
}
