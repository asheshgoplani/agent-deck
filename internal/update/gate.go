package update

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
// working.

// ChecksDisabledReason is the skip reason every automatic path reports
// when [updates] check_enabled = false.
const ChecksDisabledReason = "[updates] check_enabled = false"

// AutomaticUpdatesOff returns why no automatic update check or install
// may run, or "" when it may. checkEnabled is [updates] check_enabled.
func AutomaticUpdatesOff(checkEnabled bool) string {
	if !checkEnabled {
		return ChecksDisabledReason
	}
	return ""
}
