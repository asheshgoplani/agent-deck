package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

type uninstallFoundItem struct {
	itemType    string
	path        string
	description string
}

// uninstallDataCandidate is a data-location path that a real uninstall would
// consider for removal (XDG config/data/cache + legacy). Candidates are
// resolved from the SAME source whether or not they exist on disk, so the
// not-installed "Checked locations" preview and the actual removal stay in
// sync (Codex round-2 P2).
type uninstallDataCandidate struct {
	itemType string
	label    string
	path     string
}

// uninstallDataCandidates resolves every data-location path an uninstall would
// remove, independent of whether the path currently exists. The not-installed
// dry-run preview uses this so it accurately lists XDG config/data/cache for
// XDG-only installs (not just legacy + ~/.tmux.conf).
func uninstallDataCandidates() []uninstallDataCandidate {
	if home, ok := agentpaths.HomeOverride(); ok {
		// AGENT_DECK_HOME is the user's directory, not one agent-deck owns
		// by name: it is never a whole-directory removal candidate. Only the
		// agent-deck artifacts inside it are removed (Codex finding 2).
		return []uninstallDataCandidate{{itemType: uninstallHomeItemType, label: "Agent Deck home (" + agentpaths.HomeEnv + ")", path: home}}
	}
	var candidates []uninstallDataCandidate
	if path, err := agentpaths.ConfigDir(); err == nil {
		candidates = append(candidates, uninstallDataCandidate{itemType: "config", label: "Config directory", path: path})
	}
	if path, err := agentpaths.DataDir(); err == nil {
		candidates = append(candidates, uninstallDataCandidate{itemType: "data", label: "Data directory", path: path})
	}
	if path, err := agentpaths.CacheDir(); err == nil {
		candidates = append(candidates, uninstallDataCandidate{itemType: "cache", label: "Cache directory", path: path})
	}
	if path, err := agentpaths.LegacyDir(); err == nil {
		candidates = append(candidates, uninstallDataCandidate{itemType: "legacy", label: "Legacy directory", path: path})
	}
	return candidates
}

func collectUninstallDataLocations() []uninstallFoundItem {
	if home, ok := agentpaths.HomeOverride(); ok {
		return collectUninstallHomeArtifacts(home)
	}
	candidates := uninstallDataCandidates()

	seen := make(map[string]struct{}, len(candidates))
	items := make([]uninstallFoundItem, 0, len(candidates))
	for _, c := range candidates {
		cleanPath := filepath.Clean(c.path)
		if _, ok := seen[cleanPath]; ok {
			continue
		}
		seen[cleanPath] = struct{}{}

		info, err := os.Lstat(cleanPath)
		if err != nil {
			continue
		}
		desc := describeUninstallLocation(cleanPath, info)
		items = append(items, uninstallFoundItem{
			itemType:    c.itemType,
			path:        cleanPath,
			description: desc,
		})
		fmt.Printf("Found: %s at %s\n", c.label, cleanPath)
		if desc != "" {
			fmt.Printf("       %s\n", desc)
		}
	}
	return items
}

func describeUninstallLocation(path string, info os.FileInfo) string {
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "symlink"
		}
		return fmt.Sprintf("symlink -> %s", target)
	}

	sessionCount := 0
	profileCount := 0
	profilesDir := filepath.Join(path, "profiles")
	if entries, err := os.ReadDir(profilesDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dbFile := filepath.Join(profilesDir, entry.Name(), "state.db")
			jsonFile := filepath.Join(profilesDir, entry.Name(), "sessions.json")
			if _, err := os.Stat(dbFile); err == nil {
				profileCount++
			} else if data, err := os.ReadFile(jsonFile); err == nil {
				profileCount++
				sessionCount += strings.Count(string(data), `"id"`)
			}
		}
	}

	var totalSize int64
	_ = filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			totalSize += info.Size()
		}
		return nil
	})

	if profileCount > 0 || sessionCount > 0 {
		return fmt.Sprintf("%d profiles, %d sessions, %s", profileCount, sessionCount, formatSize(totalSize))
	}
	return formatSize(totalSize)
}

func isUninstallDataLocation(itemType string) bool {
	return itemType == "config" || itemType == "data" || itemType == "cache" || itemType == "legacy" ||
		itemType == uninstallHomeArtifactType
}

// backupUninstallDataLocations archives EVERY data location that will be
// deleted (XDG config + data + cache + legacy) into a single tarball before
// any removal happens. It returns the backup file path on success.
//
// Data-safety contract (Blocker 1, 2026-06-04 incident family): the old code
// tar'd only legacy ~/.agent-deck, then deleted XDG locations too — so an
// XDG-only install lost data with no backup. This function backs up ALL the
// real, existing data-location paths so nothing is removed un-backed-up.
//
// Symlinks and non-existent paths are skipped (nothing irreplaceable to
// archive). If there is no real data to back up, it returns ("", nil) so the
// caller can proceed (deleting empty/symlink locations is safe).
func backupUninstallDataLocations(items []uninstallFoundItem, homeDir string) (string, error) {
	// Collect the real (non-symlink, existing) data directories to archive.
	var paths []string
	for _, item := range items {
		if !isUninstallDataLocation(item.itemType) {
			continue
		}
		info, err := os.Lstat(item.path)
		if err != nil {
			continue // already gone — nothing to back up
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue // symlink: target lives elsewhere, don't archive blindly
		}
		paths = append(paths, filepath.Clean(item.path))
	}
	if len(paths) == 0 {
		return "", nil
	}

	backupFile := filepath.Join(
		homeDir,
		fmt.Sprintf("agent-deck-backup-%s.tar.gz", time.Now().Format("20060102-150405")),
	)

	// Archive each path by its full path. -C / keeps absolute-ish layout
	// (tar strips the leading slash) so config/data/cache/legacy all coexist
	// in one archive without collisions, even across different roots.
	args := []string{"-czf", backupFile, "-C", "/"}
	for _, p := range paths {
		rel := strings.TrimPrefix(p, "/")
		args = append(args, rel)
	}

	cmd := exec.Command("tar", args...)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		// Don't leave a partial/corrupt archive masquerading as a good backup.
		_ = os.Remove(backupFile)
		return "", fmt.Errorf("failed to create backup of data locations: %w", err)
	}
	return backupFile, nil
}

func removeUninstallLocation(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return os.Remove(path)
	}
	return os.RemoveAll(path)
}

// With AGENT_DECK_HOME set, uninstall removes only what agent-deck itself
// writes there and keeps the home directory and everything else in it: the
// override may be a directory that also holds the user's own files, so it
// must never be handed to os.RemoveAll (Codex finding 2).
const (
	// uninstallHomeItemType marks the home in the not-installed preview. It
	// is NOT a data location: the home itself is never removed.
	uninstallHomeItemType = "home"
	// uninstallHomeArtifactType is one recognized agent-deck entry directly
	// inside the home.
	uninstallHomeArtifactType = "home-artifact"
)

// uninstallHomeArtifactNames are the top-level names agent-deck writes in its
// config, data and cache dirs, which AGENT_DECK_HOME folds into one flat
// directory. The base list mirrors agentpaths migrationItems; the rest are
// the other fixed names resolved via agentpaths (ConfigDir, DataDir,
// CacheDir, EffectiveDataPath, CachePath) or session.GetAgentDeckDir. An
// entry missing here is left in place and reported, never removed.
var uninstallHomeArtifactNames = map[string]struct{}{
	// config (migrationItems)
	"config.toml": {}, "config.json": {}, "skills": {},
	// data (migrationItems)
	"profiles": {}, "sessions.json": {}, "hooks": {}, "locks": {}, "cost-events": {},
	"events": {}, "runtime": {}, "inboxes": {}, "conductor": {}, "watcher": {},
	"watchers": {}, "triage": {}, "logs": {}, "feedback-state.json": {},
	"ack-signal": {}, ".ack-signal-legacy": {}, "badge-updates": {},
	"worker-scratch": {}, "recall.db": {}, "recall": {},
	// data (other fixed names)
	"sockets": {}, "multi-repo-worktrees": {}, "pages": {}, "bus": {}, "comms": {},
	"agents": {}, "sandboxes": {}, "reports.json": {}, "telemetry-state.json": {},
	"worktree-script-consent.json": {}, "macos-plugin-warning-state.json": {},
	"web-default-token": {}, ".nav-hint-v1760-shown": {}, ".onboarding-hints-seen": {},
	".onboarding-welcome-seen": {},
	// cache (migrationItems)
	"update-cache.json": {}, "pricing.json": {}, "debug.log": {}, "cost-debug.log": {},
	// cache (other fixed names)
	"model-probe": {}, "remote-sync": {}, "remote-versions.json": {},
	"statusline-owners.json": {}, "update.log": {}, "update.lock": {},
	"update-cache.lock": {}, "launchd-rebootstrap-pending.json": {}, "tui": {},
}

// uninstallHomeArtifactPatterns are the glob-named artifacts: migrationItems'
// globs, the rotated debug.log backups lumberjack writes and the voice home
// cache.
var uninstallHomeArtifactPatterns = []string{
	"sessions.json*",
	"debug-dump-*.jsonl",
	"crash-dump-*.jsonl",
	"debug-*.log",
	"debug-*.log.gz",
	// voiceHomeCachePath: under the override the voice home cache (and its
	// atomic-write temp file) sits directly in the home.
	"voice-home-*.json",
	".voice-home-*",
}

func isUninstallHomeArtifact(name string) bool {
	if _, ok := uninstallHomeArtifactNames[name]; ok {
		return true
	}
	for _, pattern := range uninstallHomeArtifactPatterns {
		if ok, _ := filepath.Match(pattern, name); ok {
			return true
		}
	}
	return false
}

// scanUninstallHome lists the entries directly inside home, sorted, split
// into recognized agent-deck artifacts (full paths) and the names of
// everything else. It reads only the top level and follows no symlink.
func scanUninstallHome(home string) (artifacts, others []string, err error) {
	entries, err := os.ReadDir(home)
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s %s: %w", agentpaths.HomeEnv, home, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		if isUninstallHomeArtifact(name) {
			artifacts = append(artifacts, filepath.Join(home, name))
		} else {
			others = append(others, name)
		}
	}
	return artifacts, others, nil
}

// collectUninstallHomeArtifacts is collectUninstallDataLocations under
// AGENT_DECK_HOME: one item per recognized artifact, never the home. A
// missing home is not created; a home that fails the ownership and mode
// checks is skipped with a warning.
func collectUninstallHomeArtifacts(home string) []uninstallFoundItem {
	shown := agentpaths.DisplayPath(home)
	if _, err := os.Lstat(home); err != nil {
		return nil
	}
	if _, err := agentpaths.LegacyDir(); err != nil {
		fmt.Printf("Warning: skipping %s %s: %s\n", agentpaths.HomeEnv, shown, agentpaths.DisplayPath(err.Error()))
		return nil
	}
	artifacts, others, err := scanUninstallHome(home)
	if err != nil {
		fmt.Printf("Warning: %s\n", agentpaths.DisplayPath(err.Error()))
		return nil
	}
	fmt.Printf("Found: Agent Deck home (%s) at %s\n", agentpaths.HomeEnv, shown)
	fmt.Printf("       %d agent-deck entries, %d other entries (kept)\n", len(artifacts), len(others))
	items := make([]uninstallFoundItem, 0, len(artifacts))
	for _, path := range artifacts {
		info, err := os.Lstat(path)
		if err != nil {
			continue
		}
		items = append(items, uninstallFoundItem{
			itemType:    uninstallHomeArtifactType,
			path:        path,
			description: describeUninstallLocation(path, info),
		})
	}
	return items
}

// printUninstallHomeKept tells the user what uninstall leaves in
// AGENT_DECK_HOME. indent prefixes every line. Without an override it
// prints nothing.
func printUninstallHomeKept(indent string) {
	home, ok := agentpaths.HomeOverride()
	if !ok {
		return
	}
	if _, err := os.Lstat(home); err != nil {
		return
	}
	shown := agentpaths.DisplayPath(home)
	fmt.Printf("%s○ Agent Deck home: %s (keeping the directory and everything agent-deck did not create in it)\n", indent, shown)
	_, others, err := scanUninstallHome(home)
	if err != nil {
		return
	}
	for _, name := range others {
		fmt.Printf("%s  left in place: %s\n", indent, agentpaths.DisplayPath(filepath.Join(home, name)))
	}
	fmt.Printf("%s  %s itself is never removed; you may remove it yourself after reviewing it.\n", indent, shown)
}

// removeUninstallHomeArtifact removes one recognized artifact directly
// inside home. It re-checks that path is such an artifact and never the
// home itself, then removes a symlink or file as the entry itself and a
// real directory recursively (os.RemoveAll does not follow symlinks
// inside it).
func removeUninstallHomeArtifact(home, path string) error {
	clean := filepath.Clean(path)
	if clean == filepath.Clean(home) || filepath.Dir(clean) != filepath.Clean(home) || !isUninstallHomeArtifact(filepath.Base(clean)) {
		return fmt.Errorf("refusing to remove %s: not an agent-deck entry of %s", agentpaths.DisplayPath(clean), agentpaths.HomeEnv)
	}
	return removeUninstallLocation(clean)
}
