package agentpaths

import (
	"sync"
)

// homeConfigFileName is the deck's config.toml: it names the commands the
// deck runs, so the home check judges it along with the directory.
const homeConfigFileName = "config.toml"

// fileID is a file's identity (device and inode): the same pathname may name
// a different object later, this may not.
type fileID struct {
	dev, ino uint64
}

// homeDirChecked caches accepted homes: dir -> the fileID of the directory
// that passed checkHomeDir. Only success is cached, so a refusal is
// re-evaluated on the next call (a fixed mode is picked up by a running
// TUI). A cached verdict is reused only while the path still resolves to the
// same directory, so a home swapped after the check is checked again.
var homeDirChecked sync.Map // dir -> fileID

// afterHomeCheckHook, when set (tests only), runs in OpenHomeFile between the
// home check and the open, the window a swapped home would use.
var afterHomeCheckHook func()

// afterHomeCreateHook, when set (tests only), runs in checkHomeDir right
// after a missing home is created and before what was created is judged
// again, the window a racing change would use.
var afterHomeCreateHook func(dir string)

// beforeHomeMkdirHook, when set (tests only), runs in mkdirBelow after the
// folder a missing home is created in was judged and opened, right before
// each missing level name is created in parent, the window a planted name
// would use.
var beforeHomeMkdirHook func(parent, name string)

// prepareHomeDir makes $AGENT_DECK_HOME safe to use as the one root of a
// deck. config.toml in it names the commands the deck runs, so a home that
// another user can write, or replace, would let them run code as this user.
// See checkHomeDir for the rules.
func prepareHomeDir(dir string) error {
	_, err := validatedHome(dir)
	return err
}

// validatedHome returns the identity of the accepted home at dir: from the
// cache while dir still resolves to the directory that passed, else by a
// full checkHomeDir.
func validatedHome(dir string) (fileID, error) {
	if v, ok := homeDirChecked.Load(dir); ok {
		cached := v.(fileID)
		if id, err := statID(dir); err == nil && id == cached {
			return id, nil
		}
		homeDirChecked.CompareAndDelete(dir, cached)
	}
	id, err := checkHomeDir(dir)
	if err != nil {
		return fileID{}, err
	}
	homeDirChecked.Store(dir, id)
	return id, nil
}

// ValidateHome checks the active $AGENT_DECK_HOME (see checkHomeDir) and
// returns why it is refused. It returns nil without an active override.
// Entry points call it to fail fast instead of falling back to other state.
func ValidateHome() error {
	_, ok, err := homeOverrideDir()
	if !ok {
		return nil
	}
	return err
}
