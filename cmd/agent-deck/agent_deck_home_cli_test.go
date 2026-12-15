package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// Two decks with their own AGENT_DECK_HOME share the per-user dashboard host
// socket; with the same profile name they must not attach to one dashboard,
// and the hosted dashboard must run with this launch's home.
func TestAgentDeckHome_HostedDashboardIsPerHome(t *testing.T) {
	t.Setenv(agentpaths.HomeEnv, "")
	if got := dashboardHostHomeSuffix(); got != "" {
		t.Fatalf("suffix without AGENT_DECK_HOME = %q, want none (names unchanged)", got)
	}
	t.Setenv(agentpaths.HomeEnv, "relative/deck")
	if got := dashboardHostHomeSuffix(); got != "" {
		t.Fatalf("suffix for an ignored relative home = %q, want none", got)
	}
	t.Setenv(agentpaths.HomeEnv, "/decks/a")
	a := dashboardHostHomeSuffix()
	t.Setenv(agentpaths.HomeEnv, "/decks/b")
	b := dashboardHostHomeSuffix()
	if a == "" || b == "" || a == b || strings.ContainsAny(a+b, ".:/ ") {
		t.Fatalf("home suffixes %q and %q: want two distinct tmux-safe suffixes", a, b)
	}
	if !slices.Contains(dashboardHostPassEnv, agentpaths.HomeEnv) {
		t.Fatalf("dashboardHostPassEnv lacks %s: a host server started by another deck would run its home", agentpaths.HomeEnv)
	}
}

func TestAgentDeckHome_DoctorLine(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"", "Home: default (XDG dirs / ~/.agent-deck; AGENT_DECK_HOME not set)"},
		{"rel", `Home: default (XDG dirs / ~/.agent-deck); AGENT_DECK_HOME="rel" ignored: not an absolute path`},
		{"/decks/a/", "Home: /decks/a (AGENT_DECK_HOME; config, data and cache all live here)"},
	} {
		t.Setenv(agentpaths.HomeEnv, tc.value)
		if got := deckHome().line(); got != tc.want {
			t.Errorf("AGENT_DECK_HOME=%q: doctor line %q, want %q", tc.value, got, tc.want)
		}
	}
}
