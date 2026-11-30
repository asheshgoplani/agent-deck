package session

import "github.com/asheshgoplani/agent-deck/internal/update"

// AutomaticUpdatesOff returns why no automatic update check or install may
// run with these settings, or "" when it may (update.AutomaticUpdatesOff).
// Settings GetUpdateSettings returned for an unreadable config.toml are
// off: that file may say check_enabled = false.
func (u UpdateSettings) AutomaticUpdatesOff() string {
	if u.configUnreadable {
		return update.ConfigUnreadableReason
	}
	return update.AutomaticUpdatesOff(u.GetCheckEnabled())
}

// AutomaticUpdatesOff is the shared gate every automatic update check,
// install, timer heal and remote sweep asks first; it reads [updates]
// from config.toml on each call, so a changed setting applies at once.
func AutomaticUpdatesOff() string {
	return GetUpdateSettings().AutomaticUpdatesOff()
}
