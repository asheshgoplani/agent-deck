package docker

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SandboxDir returns the shared sandbox directory path for a tool's config.
func SandboxDir(homeDir string, hostRel string) string {
	return filepath.Join(homeDir, hostRel, "sandbox")
}

// keychainReader reads a secret from the platform credential store.
// Overridable in tests so no real Keychain is touched.
var keychainReader = readKeychainSecret

// extractKeychainCredential seeds destPath from the Keychain credential for
// service, but only when no sandbox credential exists yet.
//
// Single-owner rule (#2153): an OAuth refresh token is single-use and rotates
// on every refresh, so every copy of it starts a competing refresh chain and
// whichever side refreshes first invalidates the other. The Keychain entry is
// owned by the host's Claude; the sandbox file is owned by the containers and
// is normally created by a /login inside the sandbox. This opt-in path copies
// the Keychain entry exactly once, to seed a sandbox that has no credential of
// its own, and that single copy still forks the host chain once. From then on
// the sandbox file is canonical: it is never overwritten by a later sync and
// never removed on session teardown. The write is O_EXCL so a start that races
// another one cannot replace the file the winner now owns. An absent Keychain
// entry is not an error.
func extractKeychainCredential(service string, destPath string) error {
	if _, err := os.Stat(destPath); err == nil {
		return nil // Sandbox already owns a refresh chain; do not fork it.
	}
	secret, err := keychainReader(service)
	if err != nil {
		return err
	}
	if secret == "" {
		return nil // No Keychain entry (e.g. API-key auth); nothing to seed.
	}
	slog.Warn("Seeding sandbox credential from the macOS Keychain; this forks the host OAuth refresh chain once (#2153). Prefer /login inside the sandbox.", "path", destPath)
	f, err := os.OpenFile(destPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil // Another sync seeded it first; that copy is canonical.
		}
		return fmt.Errorf("creating %s: %w", destPath, err)
	}
	_, writeErr := f.WriteString(secret)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(destPath) // Never leave a truncated credential behind.
		if writeErr != nil {
			return fmt.Errorf("writing %s: %w", destPath, writeErr)
		}
		return fmt.Errorf("closing %s: %w", destPath, closeErr)
	}
	return nil
}

// SyncOption tunes a host-to-sandbox sync.
type SyncOption func(*syncOptions)

type syncOptions struct {
	seedFromKeychain bool
}

// WithKeychainSeed opts in to a one-time copy of the macOS Keychain credential
// into a sandbox that has none. Off by default: every copy of an OAuth refresh
// token forks the host's refresh chain (#2153).
func WithKeychainSeed() SyncOption {
	return func(o *syncOptions) { o.seedFromKeychain = true }
}

// SyncAgentConfig syncs host tool config into a shared sandbox directory.
// Seed files use write-once semantics: they are written only if they don't
// already exist, preserving any state accumulated by the container.
// Top-level files from the host dir are always copied (overwriting previous copies).
func SyncAgentConfig(homeDir string, mount AgentConfigMount, opts ...SyncOption) (string, error) {
	var o syncOptions
	for _, opt := range opts {
		opt(&o)
	}
	hostDir := filepath.Join(homeDir, mount.hostRel)
	sandboxDir := SandboxDir(homeDir, mount.hostRel)

	if err := os.MkdirAll(sandboxDir, 0o700); err != nil {
		return "", fmt.Errorf("creating sandbox dir %s: %w", sandboxDir, err)
	}

	// Containers can write to sandboxDir: work through a handle on it.
	sandbox, err := os.OpenRoot(sandboxDir)
	if err != nil {
		return "", fmt.Errorf("opening sandbox dir %s: %w", sandboxDir, err)
	}
	defer sandbox.Close()

	// Write seed files only if they don't already exist (write-once).
	// Sorted iteration for deterministic logging and debugging.
	for _, name := range slices.Sorted(maps.Keys(mount.seedFiles)) {
		if err := writeSeedOnce(sandbox, name, mount.seedFiles[name]); err != nil {
			slog.Warn("Writing seed file", "file", name, "error", err)
		}
	}

	// Copy top-level files from host dir (skip directories and skipEntries).
	// Tolerate a missing host dir — seed files above still apply, and the
	// caller (RefreshAgentConfigs) already pre-checks, but be defensive.
	entries, err := os.ReadDir(hostDir)
	if err != nil {
		if os.IsNotExist(err) {
			return sandboxDir, nil
		}
		return "", fmt.Errorf("reading host dir %s: %w", hostDir, err)
	}

	skipSet := make(map[string]bool, len(mount.skipEntries))
	for _, s := range mount.skipEntries {
		skipSet[s] = true
	}

	copyDirSet := make(map[string]bool, len(mount.copyDirs))
	for _, d := range mount.copyDirs {
		copyDirSet[d] = true
	}

	preserveSet := make(map[string]bool, len(mount.preserveFiles))
	for _, f := range mount.preserveFiles {
		preserveSet[f] = true
	}

	for _, entry := range entries {
		name := entry.Name()
		if skipSet[name] {
			continue
		}

		src := filepath.Join(hostDir, name)

		// Resolve symlinks and verify the target is within the host dir tree.
		resolved, err := resolveAndValidateSymlink(src, hostDir)
		if err != nil {
			slog.Warn("Skipping entry", "path", src, "error", err)
			continue
		}

		info, err := os.Stat(resolved)
		if err != nil {
			slog.Warn("Skipping entry (cannot stat)", "path", src, "error", err)
			continue
		}

		if info.IsDir() {
			// Only copy directories that are in copyDirs.
			// Use resolved path to follow validated symlinks.
			if copyDirSet[name] {
				if err := copyDirRecursive(resolved, sandbox, name); err != nil {
					slog.Warn("Copying directory", "src", resolved, "error", err)
				}
			}
			continue
		}

		// Skip preserved files that already exist in the sandbox.
		if preserveSet[name] {
			if _, statErr := sandbox.Lstat(name); statErr == nil {
				continue
			}
		}

		// Copy regular file using the resolved path to follow validated symlinks.
		if err := copyFile(resolved, sandbox, name); err != nil {
			slog.Warn("Copying file", "src", resolved, "error", err)
		}
	}

	// The sandbox owns its own credential (#2153). Seeding it from the macOS
	// Keychain is opt-in because the copy forks the host's OAuth refresh chain.
	if mount.keychainCredential != nil {
		dest := filepath.Join(sandboxDir, mount.keychainCredential.filename)
		if o.seedFromKeychain {
			if err := extractKeychainCredential(mount.keychainCredential.service, dest); err != nil {
				slog.Warn("Extracting keychain credential", "service", mount.keychainCredential.service, "error", err)
			}
		}
		if _, err := os.Stat(dest); os.IsNotExist(err) {
			slog.Info("Sandbox has no credential file yet; run /login once inside the sandbox session, or pass CLAUDE_CODE_OAUTH_TOKEN via [docker] environment", "path", dest)
		}
	}

	return sandboxDir, nil
}

// writeSeedOnce creates name in the sandbox folder unless an entry of that name
// exists. Any entry, a link included, is state of the container and is kept as
// it is, never written through.
func writeSeedOnce(sandbox *os.Root, name, content string) error {
	f, err := sandbox.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	return errors.Join(err, f.Close())
}

// RefreshAgentConfigs syncs all tool configs into shared sandbox directories.
// Called on every session start to pick up credential changes and new files.
// On container reuse (exists=true), the existing container keeps its bind mounts
// but gets refreshed sandbox directory contents via the shared host directory.
// cHome is the container's home directory (e.g. "/root" for root images).
// seedDir is a folder for this container's home-level seed files. Docker resolves
// a mount source by name after agent-deck wrote it, so seedDir must not be below a
// folder that is mounted into containers. Empty means no home seed mounts.
// Returns bind mounts for tool config dirs and home-level seed file mounts.
func RefreshAgentConfigs(homeDir string, seedDir string, cHome string, opts ...SyncOption) (bindMounts []VolumeMount, homeMounts []VolumeMount) {
	if cHome == "" {
		cHome = containerHome
	}
	for _, mount := range agentConfigMounts {
		hostDir := filepath.Join(homeDir, mount.hostRel)

		if _, err := os.Stat(hostDir); err != nil {
			slog.Debug("Host config dir missing, skipping", "dir", hostDir)
			continue
		}

		sandboxDir, err := SyncAgentConfig(homeDir, mount, opts...)
		if err != nil {
			slog.Warn("Sandbox sync failed, skipping",
				"tool", mount.hostRel, "error", err)
			continue
		}

		// Bind mount the sandbox dir into the container.
		bindMounts = append(bindMounts, VolumeMount{
			hostPath:      sandboxDir,
			containerPath: mount.ContainerPath(cHome),
		})

		// Write home-level seed files into a folder of their own.
		// Always written on every sync (not write-once) because agents may
		// overwrite the file during a session, dropping required bootstrap flags.
		if len(mount.homeSeedFiles) > 0 {
			for _, name := range slices.Sorted(maps.Keys(mount.homeSeedFiles)) {
				content := mount.homeSeedFiles[name]
				// Containers made by older versions have the copy in the shared
				// folder mounted: keep it fresh for them.
				if writeErr := writeHomeSeed(sandboxDir, homeSeedDir, name, content); writeErr != nil {
					slog.Warn("Writing shared home seed file", "file", name, "error", writeErr)
				}
				if seedDir == "" {
					slog.Warn("No folder for home seed files, skipping", "file", name)
					continue
				}
				parent, folder := filepath.Split(filepath.Clean(seedDir))
				writeErr := os.MkdirAll(parent, 0o700)
				if writeErr == nil {
					writeErr = writeHomeSeed(parent, folder, name, content)
				}
				if writeErr != nil {
					slog.Warn("Writing home seed file", "file", name, "error", writeErr)
					continue
				}
				homeMounts = append(homeMounts, VolumeMount{
					hostPath:      filepath.Join(seedDir, name),
					containerPath: cHome + "/" + name,
					content:       content,
				})
			}
		}
	}

	return bindMounts, homeMounts
}

// homeSeedDir held the home-level seed files of every container, below the shared
// sandbox dir. Only containers made by older versions still have them mounted.
const homeSeedDir = ".home-seeds"

// writeHomeSeed writes one home seed file to folder below parent. Containers can
// write to a sandbox dir, so everything goes through a handle, and a link found in
// place of the seed folder or file is replaced, not followed: agent-deck creates
// both as plain entries. An existing file is rewritten in place because running
// containers have that file mounted.
func writeHomeSeed(parent, folder, name, content string) error {
	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer root.Close()
	if fi, err := root.Lstat(folder); err == nil && !fi.IsDir() {
		if err := root.Remove(folder); err != nil {
			return err
		}
	}
	if err := root.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	seeds, err := root.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer seeds.Close()
	if fi, err := seeds.Lstat(name); err == nil && !fi.Mode().IsRegular() {
		if err := seeds.Remove(name); err != nil {
			return err
		}
	}
	f, err := seeds.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	return errors.Join(err, f.Close())
}

// resolveAndValidateSymlink resolves a symlink and verifies the target is within
// boundaryDir. Returns the resolved path or an error if the symlink is broken or
// escapes the boundary.
//
// Note: a TOCTOU window exists between resolution and the subsequent copy/stat.
// This is acceptable because the files being synced are user-owned config dirs
// (local-user threat model) — an attacker with write access to those dirs already
// has full control of the user's session.
func resolveAndValidateSymlink(entryPath string, boundaryDir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(entryPath)
	if err != nil {
		return "", fmt.Errorf("cannot resolve %s: %w", entryPath, err)
	}
	if !pathWithin(resolved, boundaryDir) {
		return "", fmt.Errorf("symlink %s resolves outside boundary %s to %s", entryPath, boundaryDir, resolved)
	}
	return resolved, nil
}

// copyDirRecursive copies a directory tree from src to dst, following symlinks.
// Broken symlinks are skipped with a warning. Symlinks that resolve outside the
// source tree are rejected to prevent credential exfiltration.
// Directories are created with 0700 to protect credential files in sandbox copies.
//
// The copy lands in name below parent. Containers can write there, so a link in
// place of a folder is replaced by a real one instead of followed.
func copyDirRecursive(src string, parent *os.Root, name string) error {
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return fmt.Errorf("resolving source %s: %w", src, err)
	}

	if _, err := os.Stat(absSrc); err != nil {
		return fmt.Errorf("stat %s: %w", src, err)
	}

	if fi, err := parent.Lstat(name); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if err := parent.Remove(name); err != nil {
			return fmt.Errorf("replacing link %s: %w", name, err)
		}
	}
	if err := parent.MkdirAll(name, 0o700); err != nil {
		return fmt.Errorf("creating dir %s: %w", name, err)
	}
	dst, err := parent.OpenRoot(name)
	if err != nil {
		return fmt.Errorf("opening dir %s: %w", name, err)
	}
	defer dst.Close()

	entries, err := os.ReadDir(absSrc)
	if err != nil {
		return fmt.Errorf("reading dir %s: %w", src, err)
	}

	for _, entry := range entries {
		srcPath := filepath.Join(absSrc, entry.Name())

		// Resolve symlinks and verify the target is within the source tree.
		resolved, err := resolveAndValidateSymlink(srcPath, absSrc)
		if err != nil {
			slog.Warn("Skipping entry in recursive copy", "path", srcPath, "error", err)
			continue
		}

		info, err := os.Stat(resolved)
		if err != nil {
			slog.Warn("Skipping entry in recursive copy", "path", srcPath, "error", err)
			continue
		}

		// Use the resolved path for recursion and copy to ensure symlinks
		// cannot shift the boundary on the next recursion level.
		if info.IsDir() {
			if err := copyDirRecursive(resolved, dst, entry.Name()); err != nil {
				return err
			}
		} else {
			if err := copyFile(resolved, dst, entry.Name()); err != nil {
				return fmt.Errorf("copying %s: %w", resolved, err)
			}
		}
	}

	return nil
}

// pathWithin returns true if child is equal to or a descendant of parent.
// Both paths are resolved through EvalSymlinks to handle macOS /var → /private/var.
func pathWithin(child string, parent string) bool {
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		resolvedParent = parent
	}
	resolvedChild, err := filepath.EvalSymlinks(child)
	if err != nil {
		resolvedChild = child
	}
	rel, err := filepath.Rel(resolvedParent, resolvedChild)
	if err != nil {
		return false
	}
	// Check for ".." as a complete path component, not just a prefix.
	// A bare HasPrefix("..") would reject valid directory names like "..foo".
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// copyFile copies src to name in the folder dst atomically using temp+rename.
// This prevents partial writes to credential files if the process is interrupted.
// Containers can change dst meanwhile, so every step uses the handle on it or on
// the temp file; a link at name is replaced, not followed.
func copyFile(src string, dst *os.Root, name string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("opening source %s: %w", src, err)
	}
	defer func() { _ = in.Close() }()

	info, err := in.Stat()
	if err != nil {
		return fmt.Errorf("stat source %s: %w", src, err)
	}

	// Write to a temp file in the same directory, then rename for atomicity.
	// os.Root has no CreateTemp; this matches its exclusive creation and mode.
	tmpName := ".copy-" + rand.Text()
	tmp, err := dst.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("creating temp file for %s: %w", name, err)
	}

	_, copyErr := io.Copy(tmp, in)
	// Cap permissions at 0700 — sandbox copies may contain credentials, but
	// executable scripts (plugins, hooks) need their execute bit preserved.
	chmodErr := tmp.Chmod(min(info.Mode().Perm(), 0o700))
	closeErr := tmp.Close()
	if err := errors.Join(copyErr, chmodErr, closeErr); err != nil {
		_ = dst.Remove(tmpName)
		return fmt.Errorf("copying to %s: %w", name, err)
	}

	if renameErr := dst.Rename(tmpName, name); renameErr != nil {
		_ = dst.Remove(tmpName)
		return fmt.Errorf("renaming temp to %s: %w", name, renameErr)
	}

	return nil
}
