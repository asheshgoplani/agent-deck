//go:build !unix

package agentpaths

import (
	"errors"
	"fmt"
	"os"
)

// AGENT_DECK_HOME is supported on Unix only. Its safety rests on the Unix
// owner, mode and sticky-bit checks of home_check_unix.go (who else can write
// the home, its config.toml or a directory on the way to them); this build
// has no equivalent, so an active override is refused outright instead of
// being accepted unchecked. Every resolver, and every entry point that calls
// ValidateHome, returns this error.
func checkHomeDir(dir string) (fileID, error) {
	return fileID{}, fmt.Errorf("%s (%s) is supported on Unix systems only; unset it", HomeEnv, DisplayPath(dir))
}

func statID(string) (fileID, error) {
	return fileID{}, errors.New("file identity is not available on this system")
}

// OpenHomeFile always fails here: see checkHomeDir.
func OpenHomeFile(name string) (*os.File, error) {
	dir, ok := HomeOverride()
	if !ok {
		return nil, fmt.Errorf("opening %s: %s is not set", name, HomeEnv)
	}
	_, err := checkHomeDir(dir)
	return nil, err
}
