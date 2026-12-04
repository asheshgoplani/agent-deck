// Package darkmode reports the OS light/dark appearance preference.
//
// On macOS and Windows it is github.com/thiagokokada/dark-mode-go. On Linux
// that library (v0.0.2) sends its portal query to the bus name
// "org.freedesktop.appearance", which is the settings namespace, not a bus
// name. No service owns it, so detection always fails there and every caller
// falls back to dark. The Linux implementation here sends the same query to
// the portal itself, org.freedesktop.portal.Desktop.
package darkmode

// IsDarkMode reports whether the OS prefers a dark appearance. A non-nil error
// means no preference could be read; callers decide what to assume.
func IsDarkMode() (bool, error) { return isDarkMode() }

// colorSchemeIsDark maps an org.freedesktop.appearance color-scheme value:
// 0 no preference, 1 prefer dark, 2 prefer light. No preference counts as
// dark, as it does in dark-mode-go.
func colorSchemeIsDark(scheme uint32) bool { return scheme == 0 || scheme == 1 }
