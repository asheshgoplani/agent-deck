package atomicfile

import (
	"fmt"
	"os"
)

// privateMaxPerm is the widest mode WritePrivate ever gives a file: owner read
// and write. User config files (settings.json with hooks and env values,
// config.toml with provider tokens, their backups) must not be readable by
// other users.
const privateMaxPerm os.FileMode = 0o600

// WritePrivate atomically and durably writes data to path, a user config file
// that may hold tokens, so it is never readable by group or others.
//
// The written file's mode is 0600 for a new file; an existing file keeps a
// stricter mode (0400 stays 0400) but is never left wider than 0600 (0644
// becomes 0600): the mode is the existing permission bits masked with 0600.
// The temp file is created in the target's directory with O_CREATE|O_EXCL and
// mode 0600 and is chmod'ed through its descriptor to the final mode before
// any byte is written, then fsync'd and renamed. Nothing is chmod'ed after the
// rename, so a target that is removed or replaced while WritePrivate runs can
// never end up wider than 0600.
//
// A symlink at path is followed and preserved, exactly like WriteFile.
func WritePrivate(path string, data []byte) error {
	return writePrivate(path, data, true, nil)
}

// ReplacePrivate is WritePrivate for a path whose symlink, if any, must not be
// followed: the entry at path itself is replaced. Callers that refuse a
// symlink (and check that before calling) use it so a link that appears in
// between is replaced rather than written through.
func ReplacePrivate(path string, data []byte) error {
	return writePrivate(path, data, false, nil)
}

// privateHooks are test-only points inside one writePrivate call. They are
// passed per call, never stored in a package variable.
type privateHooks struct {
	// afterMode runs once the final mode is decided, before the temp file
	// exists.
	afterMode func(target string, mode os.FileMode)
	// beforeRename runs after the temp file is written, synced and closed,
	// right before it is renamed onto target.
	beforeRename func(tmpPath, target string)
}

func writePrivate(path string, data []byte, follow bool, hooks *privateHooks) error {
	target := path
	if follow {
		resolved, err := resolveTarget(path)
		if err != nil {
			return err
		}
		target = resolved
	}
	mode, err := privateMode(target, follow)
	if err != nil {
		return err
	}
	if hooks != nil && hooks.afterMode != nil {
		hooks.afterMode(target, mode)
	}

	// Missing parent directories are created 0700 (writeAtomic uses 0755):
	// they hold private config.
	o := tempOpts{perm: mode, durable: true, dirPerm: 0o700}
	if hooks != nil {
		o.beforeRename = hooks.beforeRename
	}
	return writeTemp(target, data, o)
}

// privateMode is the mode WritePrivate gives target: 0600 when it does not
// exist (or is not a regular file), else its permission bits masked with
// 0600. follow=false looks at the entry itself (Lstat) rather than a link's
// target.
func privateMode(target string, follow bool) (os.FileMode, error) {
	stat := os.Stat
	if !follow {
		stat = os.Lstat
	}
	info, err := stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return privateMaxPerm, nil
		}
		return 0, fmt.Errorf("atomicfile: stat %s: %w", target, err)
	}
	if !info.Mode().IsRegular() {
		return privateMaxPerm, nil
	}
	return info.Mode().Perm() & privateMaxPerm, nil
}
