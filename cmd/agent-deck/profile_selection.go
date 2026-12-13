package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// applyProfileFlag has already applied -p over AGENTDECK_PROFILE. Only
// explicit selections are subject to the typo check. Inferred names still
// go through ResolveProfileForStorage's warning and fallback (#1790).
func checkSelectedProfile(args []string) error {
	name := os.Getenv("AGENTDECK_PROFILE")
	if name == "" || name == session.DefaultProfile || len(args) == 0 || !commandRegistry[args[0]] {
		return nil
	}
	// Only exempt help in command position. An option value or a message
	// containing --help must never bypass the profile check.
	if isProfileHelp(args) {
		return nil
	}
	switch args[0] {
	case "add", "launch", "web": // session creation and dashboard startup
		return nil
	case "hook-handler", "codex-notify":
		// Tool callbacks write status by instance ID, independent of the session store.
		return nil
	case "usage":
		// Hook feeds name account slots, which need not have a session
		// store (#1790). Reads still require an existing profile.
		if len(args) >= 2 && (args[1] == "ingest" || args[1] == "statusline-wrap") {
			return nil
		}
	case "profile", "hooks", "help", "--help", "-h", "version", "--version", "-v",
		"completion", "mcp-proxy", "update", "migrate-paths", "uninstall", "telemetry":
		// Global commands, including profile management, do not target the selection.
		return nil
	}
	exists, err := session.ProfileExists(name)
	if err != nil {
		return fmt.Errorf("checking profile %q: %w", name, err)
	}
	if exists {
		return nil
	}
	profiles, err := session.ListProfiles()
	if err != nil {
		return fmt.Errorf("listing profiles: %w", err)
	}
	for i, p := range profiles {
		profiles[i] = printableProfile(p)
	}
	known := "none yet"
	if len(profiles) > 0 {
		known = strings.Join(profiles, ", ")
	}
	return fmt.Errorf("unknown profile %q; existing profiles: %s. Create it with: agent-deck profile create %s",
		name, known, shellescape.Quote(printableProfile(name)))
}

func isProfileHelp(args []string) bool {
	if len(args) == 2 {
		return helpRequested(args[1:])
	}
	if len(args) < 3 || !helpRequested(args[len(args)-1:]) || strings.HasPrefix(args[1], "-") {
		return false
	}
	if len(args) == 3 {
		return true
	}
	// The command families with a second level of subcommands.
	switch args[0] + " " + args[1] {
	case "mcp server", "session ownership", "session window", "skill source", "worktree checkpoint":
		return len(args) == 4 && !strings.HasPrefix(args[2], "-")
	}
	return false
}

// Keep control characters out of the terminal, including in names read from disk.
func printableProfile(name string) string {
	if strings.IndexFunc(name, func(r rune) bool { return !strconv.IsPrint(r) }) >= 0 {
		return strconv.Quote(name)
	}
	return name
}

// profileCreationNotice records first use before any storage open, including
// the TUI's background reviver. Call the returned function on the main
// goroutine after opening the store. A group lookup can open it first.
func profileCreationNotice() func() {
	name := os.Getenv("AGENTDECK_PROFILE")
	if name == "" || name == session.DefaultProfile {
		return func() {}
	}
	if exists, err := session.ProfileExists(name); err != nil || exists {
		return func() {}
	}
	return func() {
		if name == "" {
			return
		}
		if exists, err := session.ProfileExists(name); err == nil && exists {
			printProfileCreated(name)
			name = ""
		}
	}
}

func printProfileCreated(name string) {
	fmt.Fprintf(os.Stderr, "created new profile %q\n", name)
}

// hookSyncProfiles keeps the legacy default-store fallback for metadata
// sync. A status callback with an unconfigured name must not create a
// database while looking for an instance to update.
func hookSyncProfiles() []string {
	profiles, err := session.ListProfiles()
	if err == nil && len(profiles) > 0 {
		return profiles
	}
	name := os.Getenv("AGENTDECK_PROFILE")
	if name == "" || name == session.DefaultProfile {
		return []string{session.DefaultProfile}
	}
	if exists, err := session.ProfileExists(name); err == nil && exists {
		return []string{name}
	}
	return nil
}
