package agentpaths

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Resolve existing links even when the last components are absent.
func physicalPath(path string) (string, error) {
	path = strings.TrimRight(path, "/")
	if path == "" {
		return "/", nil
	}
	var tail string
	for {
		if _, err := os.Lstat(path); err == nil {
			base, err := filepath.EvalSymlinks(path)
			if err != nil {
				return "", err
			}
			return filepath.Join(base, tail), nil
		} else if !os.IsNotExist(err) || filepath.Dir(path) == path {
			return "", err
		}
		tail = filepath.Join(filepath.Base(path), tail)
		path = filepath.Dir(path)
	}
}

func checkSeparate(dir string) error {
	legacy, err := HomeLegacyDir()
	if err != nil {
		return err
	}
	roots := []string{legacy}
	for env, parts := range map[string][]string{"XDG_CONFIG_HOME": {".config"}, "XDG_DATA_HOME": {".local", "share"}, "XDG_CACHE_HOME": {".cache"}} {
		root, err := ordinaryXDG(env, parts...)
		if err != nil {
			return err
		}
		roots = append(roots, root)
	}
	for _, root := range roots {
		other, err := physicalPath(root)
		if err != nil {
			return err
		}
		a, b := strings.ToLower(dir)+"/", strings.ToLower(other)+"/"
		if dir == "/" || other == "/" || strings.HasPrefix(a, b) || strings.HasPrefix(b, a) {
			return fmt.Errorf("overlaps the ordinary deck")
		}
	}
	return nil
}

// PrepareHome runs before config, logging or any operation that creates state.
func PrepareHome(create bool) error {
	raw := os.Getenv(HomeEnv)
	if raw == "" {
		return nil
	}
	if !filepath.IsAbs(raw) {
		return fmt.Errorf("must be an absolute path")
	}
	if err := ensureSafeForTest(raw); err != nil {
		return err
	}
	dir, err := physicalPath(raw)
	if err != nil {
		return err
	}
	if err = ensureSafeForTest(dir); err != nil {
		return err
	}
	if err = checkSeparate(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) && create {
		if err = os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(stat.Uid) != os.Getuid() || info.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("must be a directory you own without group or other write access")
	}
	return os.Setenv(HomeEnv, dir)
}

// A 192-bit prefix in 32 portable characters leaves room for Darwin's socket path.
func HomeSocket() string {
	dir, ok := HomeOverride()
	if !ok {
		return ""
	}
	sum := sha256.Sum256([]byte(dir))
	return "ad-" + base64.RawURLEncoding.EncodeToString(sum[:24])
}
