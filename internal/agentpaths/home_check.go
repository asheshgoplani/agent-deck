package agentpaths

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
)

// homeDirChecked caches prepareHomeDir's verdict per directory: every path
// resolver goes through it, so the stat runs once per process and home.
var homeDirChecked sync.Map // dir -> error (nil when accepted)

var homeDirWarned sync.Map // dir -> struct{}

// prepareHomeDir makes $AGENT_DECK_HOME safe to use as the one root of a
// deck. config.toml in it names the commands the deck runs, so a home that
// another user can write would let them run code as this user:
//
//   - missing: created 0700 (with any missing parents), so no later
//     MkdirAll with a looser mode can create it world-readable;
//   - not a directory, owned by another uid or world-writable: refused, every
//     resolver returns the error;
//   - group-writable: accepted with one warning on stderr.
//
// The check follows a symlink and judges its target, the same way
// ~/.agent-deck may be a symlink today. An existing home's mode is never
// changed, and nothing inside it is touched.
func prepareHomeDir(dir string) error {
	if v, ok := homeDirChecked.Load(dir); ok {
		if v == nil {
			return nil
		}
		return v.(error)
	}
	err := checkHomeDir(dir)
	if err == nil {
		homeDirChecked.Store(dir, nil)
		return nil
	}
	homeDirChecked.Store(dir, err)
	return err
}

func checkHomeDir(dir string) error {
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("creating %s %s: %w", HomeEnv, dir, err)
		}
		info, err = os.Stat(dir)
	}
	if err != nil {
		return fmt.Errorf("checking %s %s: %w", HomeEnv, dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s %s is not a directory", HomeEnv, dir)
	}
	if err := checkHomeOwner(dir, info); err != nil {
		return err
	}
	perm := info.Mode().Perm()
	if perm&0o002 != 0 {
		return fmt.Errorf("%s %s is world-writable (mode %04o): another user could plant its config.toml; chmod 700 it", HomeEnv, dir, perm)
	}
	if perm&0o020 != 0 {
		if _, seen := homeDirWarned.LoadOrStore(dir, struct{}{}); !seen {
			fmt.Fprintf(os.Stderr, "agent-deck: warning: %s %s is group-writable (mode %04o); chmod 700 it\n", HomeEnv, dir, perm)
		}
	}
	return nil
}
