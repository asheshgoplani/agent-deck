package session

import (
	"log/slog"
	"os"
	"path/filepath"
)

// ensureConductorDir creates dir (and missing parents) with conductorDirPerm
// and tightens the dirs an older version created 0755: dir itself, the
// conductor base dir when dir is inside it, and the data root when the base
// dir is the default <data-dir>/conductor. MkdirAll alone only sets the mode
// on dirs it creates, so upgraded installs would stay listable by other users.
// A dir that is a symlink or is not owned by the current user is left alone.
func ensureConductorDir(dir string) error {
	if err := os.MkdirAll(dir, conductorDirPerm); err != nil {
		return err
	}
	targets := []string{dir}
	if base, err := ConductorDir(); err == nil {
		base = filepath.Clean(base)
		if base != filepath.Clean(dir) && isPathWithin(base, dir) {
			targets = append(targets, base)
		}
		if def, err := dataPath("conductor", "conductor"); err == nil && filepath.Clean(def) == base {
			targets = append(targets, filepath.Dir(base))
		}
	}
	for _, t := range targets {
		if err := tightenPrivateDir(t); err != nil {
			eventLog.Warn("conductor_dir_tighten_failed", slog.String("dir", t), slog.String("error", err.Error()))
		}
	}
	return nil
}
