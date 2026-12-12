package send

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Regression for #2438: on Linux Claude records procStart as the
// /proc/<pid>/stat starttime (field 22), not `ps -o lstart=`. The resolver
// compared only against ps output, so every send_transport=auto send to a
// live Claude session fell back to tmux with proc_start_mismatch. With the
// real (unmocked) procStart reader, a record carrying the live process's
// /proc starttime must clear the procStart check.
func TestRegression_Issue2438_LinuxProcStartRecordIsNotDrift(t *testing.T) {
	pid := os.Getpid()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Skip("no /proc on this platform")
	}
	// Independent parse: skip "pid (comm) " then take the 20th remaining
	// field (overall field 22, starttime).
	m := regexp.MustCompile(`^\d+ \(.*\) (?:\S+ ){19}(\d+)`).FindSubmatch(data)
	if m == nil {
		t.Fatalf("cannot parse /proc stat: %q", data)
	}
	starttime := string(m[1])

	rec := ClaudeSocketRecord{
		SessionID:           "sess-2438",
		PeerProtocol:        minPeerProtocol,
		MessagingSocketPath: filepath.Join(t.TempDir(), "no-such.sock"),
		Pid:                 pid,
		ProcStart:           starttime,
	}
	_, err = ResolveClaudeSocketTarget(rec, t.TempDir())
	var u *Unavailable
	if !errors.As(err, &u) {
		t.Fatalf("expected *Unavailable (missing socket), got %T %v", err, err)
	}
	if u.Reason == ReasonProcStartDrift {
		t.Fatalf("#2438: /proc starttime %q treated as procStart drift (%v)", starttime, err)
	}

	// A different starttime must still be drift (the check is not vacuous).
	rec.ProcStart = starttime + "1"
	_, err = ResolveClaudeSocketTarget(rec, t.TempDir())
	assertUnavailable(t, err, ReasonProcStartDrift)
}
