package recall

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// OpenSidecar opens a queue or sweep lock, tightening files left by
// previous runs. Only the dedicated recall directory belongs to us.
func OpenSidecar(path string, flags int) (*os.File, error) {
	dir := filepath.Dir(path)
	if flags&os.O_CREATE != 0 {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	if filepath.Base(dir) == DirName {
		d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
		if err != nil {
			return nil, err
		}
		defer d.Close()
		info, err := d.Stat()
		if err != nil {
			return nil, err
		}
		if info.Mode().Perm() != 0o700 {
			if err := d.Chmod(0o700); err != nil {
				return nil, err
			}
		}
	}
	f, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("recall: %s is not a regular file", path)
	}
	if err == nil && info.Mode().Perm() != 0o600 {
		err = f.Chmod(0o600)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
