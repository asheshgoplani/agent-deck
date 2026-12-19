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
		// The error may wrap an os error that names the raw path (a
		// failed mkdir), so the whole message goes through DisplayPath.
		fmt.Fprintf(stderr, "Error: %s\n", agentpaths.DisplayPath(err.Error()))
		return 1
	}
	return 0
}

// homeDisplay renders text that may hold a path under AGENT_DECK_HOME for a
// human output line: through agentpaths.DisplayPath while the override is
// active, so a control character in the home cannot forge output or drive
// the terminal; as is without it, so default output stays byte for byte
// what it was.
func homeDisplay(s string) string {
	if _, ok := agentpaths.HomeOverride(); !ok {
		return s
	}
	return agentpaths.DisplayPath(s)
}
