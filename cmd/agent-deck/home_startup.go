package main

import (
	"fmt"
	"io"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// checkHomeAtStartup fails every command fast when an active AGENT_DECK_HOME
// fails its safety check (agentpaths.ValidateHome): it prints
// "Error: <why>" to stderr and returns exit code 1, before the first config
// load, so no command runs against defaults or a temp-dir fallback instead
// of the deck the user chose. Without an active override (unset, empty or
// relative) it checks and prints nothing and returns 0.
func checkHomeAtStartup(stderr io.Writer) int {
	if _, ok := agentpaths.HomeOverride(); !ok {
		return 0
	}
	if err := agentpaths.ValidateHome(); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}
