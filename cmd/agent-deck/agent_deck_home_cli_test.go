package main

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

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
