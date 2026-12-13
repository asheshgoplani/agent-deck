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
	fmt.Fprintf(&b, "unknown profile %q; existing profiles: ", e.Name)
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
		b.WriteString(". This name cannot be created: a profile name cannot contain a path separator or control characters, or be one of " + strings.Join(reservedProfileArgs, ", "))
	}
	return b.String()
}

func (e *UnknownProfileError) Unwrap() error { return ErrUnknownProfile }

// joinProfiles lists names as they are on disk. The CLI prints every
// profile and storage error through one terminal sanitizer.
func joinProfiles(names []string) string { return strings.Join(names, ", ") }

// reservedProfileArgs are words `agent-deck profile create <name>` reads as
// help or output flags, so it cannot create a profile with that name.
var reservedProfileArgs = []string{"help", "-h", "--help", "--json", "-q", "--quiet"}

// creatableProfileName reports whether `profile create <name>` would create
// exactly this name: GetProfileDir keeps only the last path element, the
// profile command reads some words as flags, and a name with control
// characters cannot be copied from the hint.
func creatableProfileName(name string) bool {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsRune(name, '/') {
		return false
	}
	for _, r := range reservedProfileArgs {
		if name == r {
			return false
		}
	}
	return strings.IndexFunc(name, func(r rune) bool { return !strconv.IsPrint(r) }) < 0
}

var (
	profileHooksMu   sync.Mutex
	implicitCreation = MayCreateProfile
	unknownReporter  func(profile string, err error)
	createdReporter  func(name string)
	storageErrorText func(string) string
)

// SanitizeStorageErrors makes OpenStorage (and NewStorageWithProfile) return
// errors whose text has gone through clean. The CLI passes its one terminal
// sanitizer, so every storage-open error (unknown profile, split root, a
// later open failure) is safe to print wherever a caller prints it.
func SanitizeStorageErrors(clean func(string) string) {
	profileHooksMu.Lock()
	defer profileHooksMu.Unlock()
	storageErrorText = clean
}

type sanitizedError struct {
	err  error
	text string
}

func (e *sanitizedError) Error() string { return e.text }
func (e *sanitizedError) Unwrap() error { return e.err }

func sanitizeStorageError(err error) error {
	profileHooksMu.Lock()
	clean := storageErrorText
	profileHooksMu.Unlock()
	if clean == nil {
		return err
	}
	return &sanitizedError{err: err, text: clean(err.Error())}
}

// RequireExistingProfiles makes NewStorageWithProfile open ExistingProfileOnly
// for the rest of the process. report, when not nil, is called with the
// resolved profile and every error NewStorageWithProfile is about to return;
// the CLI prints an unknown-profile or split-root error and exits when that
// profile is the selected one, and leaves any other error to the caller.
// Library callers and tests keep the creating default.
func RequireExistingProfiles(report func(profile string, err error)) {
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

func implicitProfileCreation() (ProfileCreation, func(string, error)) {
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
// pre-SQLite sessions.json). A stat error other than not-exist is returned.
func profileStoreState(profileDir string) (hasDB, hasJSON bool, err error) {
	if _, err := os.Stat(filepath.Join(profileDir, "state.db")); err == nil {
		return true, false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, false, err
	}
	if _, err := os.Stat(filepath.Join(profileDir, "sessions.json")); err == nil {
		return false, true, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, false, err
	}
	return false, false, nil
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
		return fmt.Errorf("checking profile %q: %w", effective, err)
	}
	if hasDB || hasJSON {
		return nil
	}
	return unknownProfileError(effective, profileDir)
}
