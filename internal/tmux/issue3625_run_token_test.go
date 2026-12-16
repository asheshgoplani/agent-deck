package tmux

import (
	"errors"
	"testing"
)

// Issue #3625: a queued Antigravity kickoff is bound to the run in the
// session's primary pane. parseRunToken reads "#{pane_id}:#{pane_pid}|#{pane_dead}".
func TestIssue3625_ParseRunToken(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		want    string
		gone    bool
		invalid bool
	}{
		{raw: "%3:4242|0\n", want: "%3:4242"},
		{raw: "%3:4242|1", gone: true},
		{raw: "", invalid: true},
		{raw: "garbage", invalid: true},
	} {
		got, err := parseRunToken(tc.raw)
		switch {
		case tc.gone:
			if !errors.Is(err, ErrRunGone) {
				t.Errorf("%q: err = %v, want ErrRunGone", tc.raw, err)
			}
		case tc.invalid:
			if err == nil || errors.Is(err, ErrRunGone) {
				t.Errorf("%q: err = %v, want an unreadable (not gone) error", tc.raw, err)
			}
		default:
			if err != nil || got != tc.want {
				t.Errorf("%q: got %q, %v; want %q", tc.raw, got, err, tc.want)
			}
		}
	}
	if !runTargetMissing("can't find session: agentdeck_x") || !runTargetMissing("can't find window: ^") || runTargetMissing("server exited unexpectedly") {
		t.Error("runTargetMissing misreads list-panes stderr")
	}
}
