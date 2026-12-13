package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// requireExistingProfiles installs the CLI's profile rule (#3579). It is
// enforced where a store is opened, not by command name: an open that does
// not ask for session.MayCreateProfile refuses a named profile that has no
// store and creates nothing. When the refused profile is the one this
// process selected (-p, AGENTDECK_PROFILE or config), the CLI prints the
// error with the existing profiles and exits nonzero. A miss on any other
// profile, such as one named in conductor metadata, is returned to the
// caller, which reports it in its own terms.
//
// The commands that create profiles open their store with
// session.OpenStorage(profile, session.MayCreateProfile); each creation
// prints one notice on stderr, from the process that created the store.
func requireExistingProfiles(profile string) {
	session.RequireExistingProfiles(func(err error) {
		var unknown *session.UnknownProfileError
		if !errors.As(err, &unknown) {
			return
		}
		if selected, resolveErr := session.ResolveProfileForStorageQuiet(profile); resolveErr != nil || selected != unknown.Name {
			return
		}
		fmt.Fprintln(os.Stderr, terminalText(err.Error()))
		exitCLI(1)
	})
	session.OnProfileCreated(printProfileCreated)
}

// quietUnknownProfiles is for entry points that tools call on their own
// (status hooks, notify callbacks, statusline and usage feeds): a missing
// profile stays missing and the caller skips its work without printing.
func quietUnknownProfiles() {
	session.RequireExistingProfiles(nil)
}

// terminalText is the terminal-escaping helper for error text that may hold
// names from flags, the environment or the filesystem.
func terminalText(s string) string { return termtext.Clean(s) }

func printProfileCreated(name string) {
	fmt.Fprintln(os.Stderr, terminalText(fmt.Sprintf("created new profile %q", name)))
}

// hookSyncProfiles lists the profiles a status callback looks in for its
// instance: every existing profile, else the selected one. The callers open
// them ExistingProfileOnly, so an unconfigured name creates nothing.
func hookSyncProfiles() []string {
	profiles, err := session.ListProfiles()
	if err == nil && len(profiles) > 0 {
		return profiles
	}
	p := os.Getenv("AGENTDECK_PROFILE")
	if p == "" {
		p = session.DefaultProfile
	}
	return []string{p}
}
