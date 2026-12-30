package update

import "github.com/asheshgoplani/agent-deck/internal/agentpaths"

// The [updates] check_enabled switch.
//
// check_enabled = false means agent-deck never checks for or installs an
// update on its own: not the TUI's periodic check, not the notify daemon
// or `web --no-tui`, not the daily timer's `update --unattended`, not a
// controller's nudge (`update --check-now`), not the update timer heal and
// not the unattended remote sweep. Every one of those asks
// AutomaticUpdatesOff first (through session.AutomaticUpdatesOff, which
// reads config.toml). Commands a person types (`agent-deck update`,
// `update --install-timer`, `remote update`) are not automatic and keep
// working. A config.toml that exists but does not parse, or whose path
// cannot be resolved (config dir not searchable, HOME unknown), closes the
// gate too (ConfigUnreadableReason). The key is per host: what a controller
// pushes to its remotes follows the controller's [updates].

// ConfigUnreadableReason is the skip reason when config.toml exists but
// cannot be read or parsed: it may say check_enabled = false, so the gate
// stays closed until it parses again (the telemetry opt-out does the same).
const ConfigUnreadableReason = "config.toml could not be read; automatic updates stay off until it parses"

// ChecksDisabledReason is the skip reason every automatic path reports
// when [updates] check_enabled = false.
const ChecksDisabledReason = "[updates] check_enabled = false"

// AutomaticUpdatesOff returns why no automatic update check or install
// may run, or "" when it may. checkEnabled is [updates] check_enabled.
func AutomaticUpdatesOff(checkEnabled bool) string {
	if _, ok := agentpaths.HomeOverride(); ok {
		return "updates not supported with AGENT_DECK_HOME yet"
	}

	if !checkEnabled {
		return ChecksDisabledReason
	}
	return ""
}
