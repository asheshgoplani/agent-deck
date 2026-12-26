package ui

import (
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
)

// The input-gate tests reach production code through these adapters, so the
// same test files also run against the head before the gate (the red run
// swaps in an adapter that calls that head's code).

// deliverConductor is a watcher/heartbeat delivery with a short budget.
func deliverConductor(p guardableConductorPane, tool, msg string) error {
	opts := send.ComposerGuardOptions{HoldWait: 0, PollInterval: time.Millisecond, ClearWait: 10 * time.Millisecond}
	return deliverToConductorPaneGated(p, tool, msg, opts, 6, time.Millisecond)
}

// sendOutputInto is the TUI "send output to session" paste.
func sendOutputInto(p interface{ SendKeysChunked(string) error }, tool, text string) error {
	return pasteOutputInto(p, tool, text)
}
