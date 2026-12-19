package agentpaths

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"unicode"
)

// homeDigestBytes is the length of HomeDigest in bytes: 8 bytes = 64 bits,
// so distinct homes of one user cannot plausibly collide.
const homeDigestBytes = 8

// HomeDigest is a short, stable, tmux- and filename-safe identifier of an
// AGENT_DECK_HOME value: the first 64 bits of its SHA-256, in hex. Use it to
// scope names that live outside the home (tmux sockets and session names,
// per-user runtime caches) to one custom deck.
func HomeDigest(home string) string {
	sum := sha256.Sum256([]byte(home))
	return hex.EncodeToString(sum[:homeDigestBytes])
}

// HomeSocketPrefix starts the tmux socket name a custom home gets by default
// (see HomeSocketName). No socket a default deck uses starts with it unless a
// user names one so on purpose.
const HomeSocketPrefix = "agent-deck-home-"

// HomeSocketName returns the dedicated tmux socket name of the active
// AGENT_DECK_HOME ("agent-deck-home-<HomeDigest>") and true, or "" and false
// when no override is active. A custom deck runs on it unless [tmux]
// socket_name says otherwise, so a default deck and a custom deck never share
// a tmux server (and with it its global environment).
func HomeSocketName() (string, bool) {
	home, ok := HomeOverride()
	if !ok {
		return "", false
	}
	return HomeSocketPrefix + HomeDigest(home), true
}

// DefaultDeckOnly returns nil without an active AGENT_DECK_HOME, and an error
// naming what is refused otherwise. Host-wide singletons (the conductor
// bridge/heartbeat/notifier units, the orders daemon, the notify daemon, the
// update timer and its service healing) have one fixed unit name or label per
// user and serve the default deck; a custom deck must never install, repoint,
// heal or restart them, or it would overwrite the default deck's units.
//
// what names the refused action, e.g. "conductor setup".
func DefaultDeckOnly(what string) error {
	home, ok := HomeOverride()
	if !ok {
		return nil
	}
	return fmt.Errorf("%s manages host-wide services that belong to the default deck; it is not available while %s is set (%s). Run it from a shell without %s", what, HomeEnv, DisplayPath(home), HomeEnv)
}

// DisplayPath renders a path for a terminal message: as is when it holds
// only printable characters, otherwise Go-quoted so a control character
// (newline, escape, ...) in a user-supplied value cannot forge output or
// drive the terminal.
func DisplayPath(p string) string {
	for _, r := range p {
		if !unicode.IsPrint(r) {
			return strconv.Quote(p)
		}
	}
	return p
}

// RefusedHomePath stands in for a path under an active AGENT_DECK_HOME that
// failed its safety check (ValidateHome says why; main refuses to start on
// it). It lies under os.DevNull, which is not a directory, so every create,
// open or read through it fails and no state lands anywhere else.
func RefusedHomePath(parts ...string) string {
	all := append([]string{os.DevNull, "agent-deck-home-refused"}, parts...)
	return filepath.Join(all...)
}

// TempFallbackPath is the last-resort path a caller uses when its data path
// does not resolve: <TempDir>/<parts...> without an active AGENT_DECK_HOME
// (as before), and RefusedHomePath(parts...) with one. Under an override the
// data dir is the home and fails only when the home was refused; moving the
// deck's state to a temp dir other users and decks share would run it
// against a different store.
func TempFallbackPath(parts ...string) string {
	if _, ok := HomeOverride(); ok {
		return RefusedHomePath(parts...)
	}
	all := append([]string{os.TempDir()}, parts...)
	return filepath.Join(all...)
}
