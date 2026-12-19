package agentpaths

import (
	"os"
	"path/filepath"
	"strings"
)

// DefaultDeckDir is one directory of the default deck: the deck that runs
// without AGENT_DECK_HOME.
type DefaultDeckDir struct {
	Label string // "Config directory", "Data directory", ...
	Path  string
}

// DefaultDeckDirs returns the default deck's config, data, cache and legacy
// dirs whatever AGENT_DECK_HOME says, deduplicated, in that order. They are
// what ConfigDir, DataDir, CacheDir and LegacyDir return without the
// override. Only for telling the user about that deck (uninstall under an
// override leaves it in place); resolve paths with the resolvers.
func DefaultDeckDirs() []DefaultDeckDir {
	var dirs []DefaultDeckDir
	seen := map[string]bool{}
	add := func(label string, path string, err error) {
		if err != nil || path == "" || seen[path] {
			return
		}
		seen[path] = true
		dirs = append(dirs, DefaultDeckDir{Label: label, Path: path})
	}
	path, err := defaultXDGDir("XDG_CONFIG_HOME", ".config")
	add("Config directory", path, err)
	path, err = defaultXDGDir("XDG_DATA_HOME", ".local", "share")
	add("Data directory", path, err)
	path, err = defaultXDGDir("XDG_CACHE_HOME", ".cache")
	add("Cache directory", path, err)
	path, err = HomeLegacyDir()
	add("Legacy directory", path, err)
	return dirs
}

// defaultXDGDir is xdgDir without the AGENT_DECK_HOME override.
func defaultXDGDir(envName string, fallbackParts ...string) (string, error) {
	var dir string
	if value := strings.TrimSpace(os.Getenv(envName)); value != "" && filepath.IsAbs(value) {
		dir = filepath.Join(value, AppDirName)
	} else {
		home, err := homeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(append(append([]string{home}, fallbackParts...), AppDirName)...)
	}
	if err := ensureSafeForTest(dir); err != nil {
		return "", err
	}
	return dir, nil
}
