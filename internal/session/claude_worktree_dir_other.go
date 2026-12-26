//go:build !unix

package session

import "os"

// dirsInside returns the names of the real directories in the directory path
// when it resolves strictly inside base. Without Unix handles the check and
// the listing are separate steps.
func dirsInside(path, base string) ([]string, error) {
	if entryExists(path) && !resolvesInside(path, base) {
		return nil, errWorktreesOutside
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, entry.Name())
		}
	}
	return dirs, nil
}

func entryExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
