package session

import (
	"log/slog"
	"strings"
	"testing"
)

// TestReviveBreaker_WedgeRemedyNeverAdvisesKillingTmux pins the text of the
// reviver_tmux_wedge_suspected warning (#3634). It used to tell users to run
// `pkill tmux`. When the cause is a tmux socket file that was unlinked while
// its server kept running (a refused attach to a busy server), that ends every
// live session, while `kill -USR1 <server pid>` brings them all back.
func TestReviveBreaker_WedgeRemedyNeverAdvisesKillingTmux(t *testing.T) {
	b, _, h := newTestBreaker()
	calls := 0
	r := wedgedReviver(b, &calls)
	a := newReviverTestInstance("a", StatusError)
	c := newReviverTestInstance("c", StatusError)
	for i := 0; i < 5; i++ {
		sweep(r, []*Instance{a, c})
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	var remedy string
	found := false
	for _, rec := range h.recs {
		if rec.Message != "reviver_tmux_wedge_suspected" {
			continue
		}
		found = true
		rec.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "remedy" {
				remedy = attr.Value.String()
			}
			return true
		})
	}
	if !found {
		t.Fatal("no reviver_tmux_wedge_suspected warning was logged")
	}
	for _, banned := range []string{"pkill", "killall", "kill-server", "kill -9", "kill -KILL"} {
		if strings.Contains(remedy, banned) {
			t.Errorf("wedge remedy advises %q, which ends every live tmux session: %q", banned, remedy)
		}
	}
	if !strings.Contains(remedy, "kill -USR1 <server pid>") {
		t.Errorf("wedge remedy does not give the safe recovery for an unlinked socket (`kill -USR1 <server pid>`): %q", remedy)
	}
}
