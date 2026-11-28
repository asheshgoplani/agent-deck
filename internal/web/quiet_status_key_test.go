package web

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestLoadMenuSnapshot_QuietReuseYieldsToAnyHookRecordChange: a quiet verdict
// must not survive a hook record change that keeps the status, event, session
// id and time. UpdateHookStatus also reads the Codex generations and the
// sequence, so a change there forces a real check on the next reload.
func TestLoadMenuSnapshot_QuietReuseYieldsToAnyHookRecordChange(t *testing.T) {
	const n = 4
	profile, hooks := quietHookFleet(t, n)
	svc := NewSessionDataService(profile)
	svc.loadHookStatuses = func() map[string]*session.HookStatus { return hooks }
	if _, err := svc.LoadMenuSnapshot(); err != nil {
		t.Fatal(err)
	}
	quiet, _ := reloadCharged(t, svc)

	changed := *hooks["mp-0001"]
	changed.CodexCompletedGeneration = "g2"
	changed.Sequence = 7
	hooks["mp-0001"] = &changed
	after, _ := reloadCharged(t, svc)
	t.Logf("tmux processes: quiet reload %d, reload after a hook generation/sequence change %d", quiet, after)
	if after <= quiet {
		t.Fatalf("a hook record change (Codex generation, sequence) did not force a status check: %d tmux processes, quiet reload %d", after, quiet)
	}
}
