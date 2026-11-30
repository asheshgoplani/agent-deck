package session

import "github.com/asheshgoplani/agent-deck/internal/update"

// AutomaticUpdatesOff returns why no automatic update check or install may
// run with these settings, or "" when it may (update.AutomaticUpdatesOff).
func (u UpdateSettings) AutomaticUpdatesOff() string {
	return update.AutomaticUpdatesOff(u.GetCheckEnabled())
}

// AutomaticUpdatesOff is the shared gate every automatic update check,
// install, timer heal and remote sweep asks first; it reads [updates]
// from config.toml on each call, so a changed setting applies at once.
func AutomaticUpdatesOff() string {
	return GetUpdateSettings().AutomaticUpdatesOff()
}
