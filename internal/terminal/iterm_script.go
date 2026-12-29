package terminal

import (
	"fmt"
	"strings"
)

// Script generation is platform independent so command construction can
// be tested on every host. Only launcher_darwin.go invokes osascript.

// buildITerm2SplitPaneAppleScript returns the AppleScript that splits the
// current iTerm2 pane vertically and runs attachCmd in the new session.
// Kept pure and unexported-but-tested so the script can be exercised without
// invoking osascript.
func buildITerm2SplitPaneAppleScript(attachCmd string) string {
	escaped := strings.ReplaceAll(attachCmd, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return fmt.Sprintf(`tell application "iTerm2"
	tell current window
		tell current session
			set newSession to (split vertically with default profile)
			tell newSession
				write text "%s"
			end tell
		end tell
	end tell
end tell`, escaped)
}

// buildITerm2AppleScript returns the AppleScript that spawns a new
// iTerm2 tab or window (per openAs) with the user's default profile and
// runs attachCmd inside it.
//
// openAs == "window" reproduces the pre-#1100 behavior (new iTerm2
// window). Any other value, including "" and "tab", produces a new tab
// inside the current window — matching iTerm's natural UX.
//
// We keep this pure and exported-to-tests so the script can be exercised
// without invoking osascript.
func buildITerm2AppleScript(attachCmd string, openAs string) string {
	// AppleScript string literals are double-quoted; escape inner quotes
	// and backslashes so a name (or ssh user@host) containing them
	// cannot break out.
	escaped := strings.ReplaceAll(attachCmd, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)

	if strings.EqualFold(strings.TrimSpace(openAs), "window") {
		return fmt.Sprintf(`tell application "iTerm2"
	activate
	set newWindow to (create window with default profile)
	tell current session of newWindow
		write text "%s"
	end tell
end tell`, escaped)
	}

	// Default ("tab" / "" / unknown): open a tab in the frontmost
	// window, falling back to creating a window if no iTerm window
	// exists yet. `create tab with default profile` returns a tab
	// whose current session is where we write the attach command.
	return fmt.Sprintf(`tell application "iTerm2"
	activate
	if (count of windows) = 0 then
		set newWindow to (create window with default profile)
		tell current session of newWindow
			write text "%s"
		end tell
	else
		tell current window
			set newTab to (create tab with default profile)
			tell current session of newTab
				write text "%s"
			end tell
		end tell
	end if
end tell`, escaped, escaped)
}
