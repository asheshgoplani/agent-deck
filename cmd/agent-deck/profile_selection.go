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
	session.SanitizeStorageErrors(profileErrorText)
	session.RequireExistingProfiles(func(opened string, err error) {
		if !errors.Is(err, session.ErrUnknownProfile) && !errors.Is(err, session.ErrStoreExistsElsewhere) {
			return // the caller reports it, in its own terms
		}
		if selected, resolveErr := session.ResolveProfileForStorageQuiet(profile); resolveErr == nil && selected != opened {
			return
		}
		exitProfileError(err)
	})
	session.OnProfileCreated(printProfileCreated)
}

// quietUnknownProfiles is for entry points that tools call on their own
// (status hooks, notify callbacks, statusline and usage feeds): a missing
// profile stays missing and the caller skips its work without printing.
func quietUnknownProfiles() {
	session.RequireExistingProfiles(nil)
}

// profileErrorText is the one sanitizer for every unknown-profile and
// storage-open error the CLI prints, and for the store-layout warning: such
// text carries profile names from flags, the environment or the filesystem
// and paths built from them (including the split-root and later open
// errors), so control characters are removed here, at the final print, and
// nowhere else.
func profileErrorText(s string) string { return termtext.Clean(s) }

// exitProfileError prints err through profileErrorText and exits 1.
func exitProfileError(err error) {
	fmt.Fprintln(os.Stderr, profileErrorText(err.Error()))
	exitCLI(1)
}

// requireExistingProfile refuses a command that reads profile data outside
// the session store (trace, events, cached lists, exports, runtime state)
// when the profile does not exist, with the same error an existing-only store open
// gives. It creates nothing.
func requireExistingProfile(profile string) {
	if err := session.CheckProfileExists(profile); err != nil {
		exitProfileError(err)
	}
}

func printProfileCreated(name string) {
	fmt.Fprintf(os.Stderr, "created new profile %q\n", name)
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
