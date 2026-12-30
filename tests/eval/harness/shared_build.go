package harness

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

// go test executes each package as $WORK/bNNN/name.test. Only share in
// that invocation's private directory, never in the checkout or Go cache.
func goTestWorkDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	pkg := filepath.Dir(exe)
	dir := filepath.Dir(pkg)
	if !regexp.MustCompile(`^go-build[0-9]+/b[0-9]+/.+\.test$`).MatchString(filepath.Join(filepath.Base(dir), filepath.Base(pkg), filepath.Base(exe))) {
		return ""
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return ""
	}
	return dir
}

// Package processes may arrive together. A failed builder must never leave
// a usable partial executable. Publish the digest last, under the same lock.
func sharedBinary(dir string, build func(string) error) (built string, err error) {
	path := filepath.Join(dir, "agent-deck")
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	// The digest is written through this handle, so a failed close may have lost it.
	defer func() {
		if closeErr := lock.Close(); closeErr != nil && err == nil {
			built, err = "", closeErr
		}
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return "", err
	}
	want, err := io.ReadAll(lock)
	if err != nil {
		return "", err
	}
	if len(want) == 0 {
		if err := build(path); err != nil {
			return "", err
		}
	}
	bin, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer bin.Close()
	h := sha256.New()
	if _, err := io.Copy(h, bin); err != nil {
		return "", err
	}
	sum := h.Sum(nil)
	if len(want) == 0 {
		if _, err := lock.Write(sum); err != nil {
			return "", err
		}
	} else if !bytes.Equal(sum, want) {
		return "", fmt.Errorf("eval binary changed during this run: %s", path)
	}
	return path, nil
}
