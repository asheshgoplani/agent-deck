package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"al.essio.dev/pkg/shellescape"
)

// ProfileCreation says whether opening a profile's store may create it.
//
// Only commands whose job is to create something in the selected profile
// (add, launch, try, conductor setup, profile create, group and watcher
// creation, openclaw sync, the TUI and web dashboard) open with
// MayCreateProfile. Every other open is ExistingProfileOnly: a missing named
// profile is an *UnknownProfileError and nothing is written. The default
// profile is the implicit one and is always created on first use, so a fresh
// install keeps working.
type ProfileCreation int

const (
	// ExistingProfileOnly refuses a named profile that has no store.
	ExistingProfileOnly ProfileCreation = iota
	// MayCreateProfile creates the profile's store when it is missing.
	MayCreateProfile
)

// ErrUnknownProfile is wrapped by *UnknownProfileError.
var ErrUnknownProfile = errors.New("unknown profile")

// UnknownProfileError is returned by an ExistingProfileOnly open of a named
// profile that has no store. Known lists the profiles of the active data
// root and Elsewhere those found only under the other root, so the message
// names every profile the user could have meant.
type UnknownProfileError struct {
	Name      string
	Known     []string
	Elsewhere []string
}

func (e *UnknownProfileError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "unknown profile %s; existing profiles: ", quoteProfile(e.Name))
	if len(e.Known) == 0 {
		b.WriteString("none yet")
	} else {
		b.WriteString(joinProfiles(e.Known))
	}
	if len(e.Elsewhere) > 0 {
		fmt.Fprintf(&b, "; under the other data root: %s (run 'agent-deck migrate-paths' to consolidate)",
			joinProfiles(e.Elsewhere))
	}
	if creatableProfileName(e.Name) {
		fmt.Fprintf(&b, ". Create it with: agent-deck profile create %s", shellescape.Quote(e.Name))
	} else {
		b.WriteString(". A profile name cannot contain a path separator or control characters")
	}
	return b.String()
}

func (e *UnknownProfileError) Unwrap() error { return ErrUnknownProfile }

// quoteProfile is %q: control characters are escaped, never sent raw.
func quoteProfile(name string) string { return strconv.Quote(name) }

// displayProfile keeps a plain name as is and quotes one with characters a
// terminal would interpret, including names read from disk.
func displayProfile(name string) string {
	if strings.IndexFunc(name, func(r rune) bool { return !strconv.IsPrint(r) }) >= 0 {
		return strconv.Quote(name)
	}
	return name
}

func joinProfiles(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = displayProfile(n)
	}
	return strings.Join(out, ", ")
}

// creatableProfileName reports whether `profile create <name>` would create
// exactly this name: GetProfileDir keeps only the last path element, and a
// name with control characters cannot be copied from the hint.
func creatableProfileName(name string) bool {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsRune(name, '/') {
		return false
	}
	return strings.IndexFunc(name, func(r rune) bool { return !strconv.IsPrint(r) }) < 0
}

var (
	profileHooksMu   sync.Mutex
	implicitCreation = MayCreateProfile
	unknownReporter  func(error)
	createdReporter  func(name string)
)

// RequireExistingProfiles makes NewStorageWithProfile open ExistingProfileOnly
// for the rest of the process. report, when not nil, is called with the
// *UnknownProfileError before it is returned; the CLI prints it and exits.
// Library callers and tests keep the creating default.
func RequireExistingProfiles(report func(error)) {
	profileHooksMu.Lock()
	defer profileHooksMu.Unlock()
	implicitCreation = ExistingProfileOnly
	unknownReporter = report
}

// OnProfileCreated sets fn to be called after an open created the store of
// a named (non-default) profile. Only the process that created the store
// is told, so two first-use processes never both announce it.
func OnProfileCreated(fn func(name string)) {
	profileHooksMu.Lock()
	defer profileHooksMu.Unlock()
	createdReporter = fn
}

func implicitProfileCreation() (ProfileCreation, func(error)) {
	profileHooksMu.Lock()
	defer profileHooksMu.Unlock()
	return implicitCreation, unknownReporter
}

func reportProfileCreated(name string) {
	profileHooksMu.Lock()
	fn := createdReporter
	profileHooksMu.Unlock()
	if fn != nil {
		fn(name)
	}
}

// profileStoreState reports whether profileDir holds a store (state.db or a
// pre-SQLite sessions.json). A stat error other than not-exist is returned
// without its path, so the message is about the profile, not the file.
func profileStoreState(profileDir string) (hasDB, hasJSON bool, err error) {
	if _, err := os.Stat(filepath.Join(profileDir, "state.db")); err == nil {
		return true, false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, false, pathlessError(err)
	}
	if _, err := os.Stat(filepath.Join(profileDir, "sessions.json")); err == nil {
		return false, true, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, false, pathlessError(err)
	}
	return false, false, nil
}

func pathlessError(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	return err
}

// unknownProfileError builds the refusal for a missing profile. When the
// profile has a store under the other data root, that is the real problem
// and its error (which explains how to consolidate) is returned instead.
func unknownProfileError(name, profileDir string) error {
	if _, err := storeElsewhere(name, profileDir); errors.Is(err, ErrStoreExistsElsewhere) {
		return err
	}
	activeProfiles := filepath.Dir(profileDir)
	known := listProfilesBestEffort(activeProfiles)
	var elsewhere []string
	if other, err := otherStoreRoot(filepath.Dir(activeProfiles)); err == nil {
		inActive := make(map[string]bool, len(known))
		for _, k := range known {
			inActive[k] = true
		}
		for _, p := range listProfilesBestEffort(filepath.Join(other, ProfilesDirName)) {
			if !inActive[p] {
				elsewhere = append(elsewhere, p)
			}
		}
	}
	return &UnknownProfileError{Name: name, Known: known, Elsewhere: elsewhere}
}

// listProfilesBestEffort lists the profiles under one profiles directory,
// skipping entries it cannot inspect, so one unreadable entry does not hide
// the rest of the catalog from an error message.
func listProfilesBestEffort(profilesDir string) []string {
	entries, err := os.ReadDir(profilesDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if hasDB, hasJSON, err := profileStoreState(filepath.Join(profilesDir, e.Name())); err == nil && (hasDB || hasJSON) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// ProfileStoreExists reports whether the selected profile can be opened
// ExistingProfileOnly: the default profile always can. Hook callbacks use it
// to skip work for a profile that does not exist instead of creating it.
func ProfileStoreExists(profile string) bool {
	effective, err := ResolveProfileForStorageQuiet(profile)
	if err != nil {
		return false
	}
	if effective == DefaultProfile {
		return true
	}
	exists, err := ProfileExists(effective)
	return err == nil && exists
}

// CheckProfileExists returns nil when profile can be opened
// ExistingProfileOnly, and otherwise the error such an open would return,
// for a command that reads profile data other than the session store. It
// creates nothing.
func CheckProfileExists(profile string) error {
	effective, err := ResolveProfileForStorage(profile)
	if err != nil {
		return err
	}
	if effective == DefaultProfile {
		return nil
	}
	profileDir, err := GetProfileDir(effective)
	if err != nil {
		return err
	}
	hasDB, hasJSON, err := profileStoreState(profileDir)
	if err != nil {
		return fmt.Errorf("checking profile %s: %w", quoteProfile(effective), err)
	}
	if hasDB || hasJSON {
		return nil
	}
	return unknownProfileError(effective, profileDir)
}
