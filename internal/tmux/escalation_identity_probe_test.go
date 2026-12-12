package tmux

import (
	"errors"
	"os"
	"testing"
)

// escalationTargetStillOurs re-checks the allowlist right before each signal.
// That probe is bounded (procProbeOutputWithin), so it can answer with
// errProbeTimeout instead of yes/no. The three outcomes must stay distinct:
// a failed probe is a third answer, not "not ours" — callers skip the signal and
// keep the pid unverified, rather than logging a probe failure as a pid that
// merely changed hands.
func TestEscalationTargetStillOurs_ProbeErrorIsDistinct(t *testing.T) {
	pid := os.Getpid()
	identity := captureEscalationIdentity(pid)
	if identity == "" {
		t.Skip("this platform cannot read a start-time identity; the guard fails closed here already")
	}

	stillOurs, err := escalationTargetStillOurs(pid, identity, func(int) (bool, error) { return true, nil })
	if err != nil {
		t.Fatalf("an allowlisted, unchanged pid must not report a probe error: %v", err)
	}
	if !stillOurs {
		t.Fatal("an allowlisted, unchanged pid must still be signalled")
	}

	stillOurs, err = escalationTargetStillOurs(pid, identity, func(int) (bool, error) { return false, nil })
	if err != nil {
		t.Fatalf("a pid that left the allowlist is a definite answer, not a probe error: %v", err)
	}
	if stillOurs {
		t.Fatal("a pid that left the allowlist must not be signalled")
	}

	stillOurs, err = escalationTargetStillOurs(pid, identity, func(int) (bool, error) {
		return false, errProbeTimeout
	})
	if !errors.Is(err, errProbeTimeout) {
		t.Fatalf("a probe that could not answer must be reported as errProbeTimeout, got %v", err)
	}
	if stillOurs {
		t.Fatal("an unanswered probe must never authorize a signal")
	}
}
