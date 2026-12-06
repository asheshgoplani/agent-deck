package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// PreAcceptClaudeTrust adds a `projects[parentDir].hasTrustDialogAccepted = true`
// entry to the Claude config at claudeJSONPath, preserving all existing
// top-level fields and project entries.
//
// Why this exists (#1149): multi-repo worktree parent dirs live at synthetic
// paths under ~/.agent-deck/multi-repo-worktrees/ with no .claude/ or .git
// markers, so Claude Code prompts "do you trust this directory?" on every
// launch. The trust state is keyed by the literal parentDir string in
// ~/.claude.json — pre-seeding the entry skips the prompt the same way that
// accepting it in the UI would.
//
// If claudeJSONPath does not exist, it is created with the new entry. If it
// exists but is malformed, an error is returned without touching the file.
func PreAcceptClaudeTrust(claudeJSONPath, parentDir string) error {
	if claudeJSONPath == "" {
		return fmt.Errorf("claudeJSONPath is empty")
	}
	if parentDir == "" {
		return fmt.Errorf("parentDir is empty")
	}
	// Locked and verified: parallel callers on one account must not lose
	// each other's entries (SWFB1018).
	granted := false
	err := updateClaudeJSONLocked(claudeJSONPath, func(cfg map[string]any) {
		projects, _ := cfg["projects"].(map[string]any)
		if projects == nil {
			projects = map[string]any{}
		}
		entry, _ := projects[parentDir].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		if accepted, _ := entry["hasTrustDialogAccepted"].(bool); !accepted {
			granted = true
		}
		entry["hasTrustDialogAccepted"] = true
		projects[parentDir] = entry
		cfg["projects"] = projects
	})
	if err == nil && granted {
		logFolderTrustGranted("claude", parentDir, "config", claudeJSONPath)
	}
	return err
}

// ClaudeTrustJSONPaths returns every .claude.json a trust seed for inst must
// reach: the home root, plus <dir>/.claude.json when inst runs on an explicit
// config root (account, conductor, group, env, profile or global config_dir),
// since Claude then runs with CLAUDE_CONFIG_DIR=<dir> and reads trust there
// (#2673).
func ClaudeTrustJSONPaths(inst *Instance) []string {
	var out []string
	root := GetUserMCPRootPath()
	if root != "" {
		out = append(out, root)
	}
	if inst != nil && IsClaudeConfigDirExplicitForInstance(inst) {
		if dir := GetClaudeConfigDirForInstance(inst); dir != "" {
			if p := filepath.Join(dir, ".claude.json"); p != root {
				out = append(out, p)
			}
		}
	}
	return out
}

// preAcceptClaudeTrustForInstance seeds trust for dir in every file
// ClaudeTrustJSONPaths(inst) names and returns the joined failures.
func preAcceptClaudeTrustForInstance(inst *Instance, dir string) error {
	var errs []error
	for _, p := range ClaudeTrustJSONPaths(inst) {
		if err := PreAcceptClaudeTrust(p, dir); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
		}
	}
	return errors.Join(errs...)
}

// WriteMultiRepoParentClaudeMD writes a .claude/CLAUDE.md to parentDir telling
// Claude that this is a multi-repo session, which subdirectories contain real
// repos, how to scope commands, and @path imports for each child project's
// CLAUDE.md (front-loading full project context at session start).
//
// Why (#1149): without this hint Claude treats parentDir as a single project
// and runs build/test commands at the parent — where there is no makefile,
// no package.json, no .git — so every project-specific command fails until
// the user manually cds in. The generated file is plain markdown that Claude
// reads on session start.
func WriteMultiRepoParentClaudeMD(parentDir string, repoNames []string) error {
	if parentDir == "" {
		return fmt.Errorf("parentDir is empty")
	}
	if len(repoNames) == 0 {
		return fmt.Errorf("repoNames is empty")
	}

	claudeDir, err := ensureOwnedParentClaudeDir(parentDir)
	if err != nil {
		return err
	}

	var b strings.Builder
	b.WriteString("# Multi-Repo Session\n\n")
	b.WriteString("This directory is an agent-deck multi-repo worktree parent. ")
	b.WriteString("It contains one subdirectory per project repository — there is no source code at this level.\n\n")
	b.WriteString("## Repositories\n\n")
	for _, name := range repoNames {
		fmt.Fprintf(&b, "- `%s/`\n", name)
	}
	b.WriteString("\n## Command scoping\n\n")
	b.WriteString("Every Bash call must be scoped to its target project:\n\n")
	b.WriteString("- Git operations: `git -C <project-dir> <command>`\n")
	b.WriteString("- Non-git commands: `cd <project-dir> && <command>`\n")

	// @path imports for child CLAUDE.md files.
	var imports []string
	for _, name := range repoNames {
		mdPath := findChildClaudeMD(parentDir, name)
		if mdPath != "" {
			imports = append(imports, mdPath)
		}
	}
	if len(imports) > 0 {
		b.WriteString("\n## Project instructions\n\n")
		for _, imp := range imports {
			fmt.Fprintf(&b, "@%s\n", imp)
		}
	}

	if err := writeOwnedParentFile(claudeDir, "CLAUDE.md", []byte(b.String()), false, isGeneratedMultiRepoClaudeMD); err != nil {
		return err
	}

	// Remove legacy root-level CLAUDE.md from initial #1155 implementation,
	// but only a regular file this code generated.
	legacy := filepath.Join(parentDir, "CLAUDE.md")
	if fi, err := os.Lstat(legacy); err == nil && fi.Mode().IsRegular() {
		if data, err := os.ReadFile(legacy); err == nil && isGeneratedMultiRepoClaudeMD(data) {
			_ = os.Remove(legacy)
		}
	}

	return nil
}

// multiRepoClaudeMDHeader starts every CLAUDE.md WriteMultiRepoParentClaudeMD
// generates; it marks a file as ours to refresh.
const multiRepoClaudeMDHeader = "# Multi-Repo Session\n"

func isGeneratedMultiRepoClaudeMD(data []byte) bool {
	return strings.HasPrefix(string(data), multiRepoClaudeMDHeader)
}

// ensureOwnedParentClaudeDir creates <parentDir>/.claude and verifies it is a
// real directory, not a symlink. A link there points outside the parent (for
// example at the user's ~/.claude, #3041) and must never be written through.
func ensureOwnedParentClaudeDir(parentDir string) (string, error) {
	claudeDir := filepath.Join(parentDir, ".claude")
	if err := os.Mkdir(claudeDir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("mkdir %s: %w", claudeDir, err)
	}
	fi, err := os.Lstat(claudeDir)
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", claudeDir, err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return "", fmt.Errorf("refusing to write into %s: not a directory agent-deck created", claudeDir)
	}
	return claudeDir, nil
}

// writeOwnedParentFile atomically writes dir/name. An existing entry is
// replaced only when it is a regular file and canReplace (nil means any
// regular file) accepts its contents; a symlink is never followed or replaced.
//
// private writes the file 0600 (stricter existing mode kept) through
// atomicfile.ReplacePrivate: the generated settings.json carries permission
// rules copied from the child repos' settings. CLAUDE.md is plain
// instructions and stays 0644.
func writeOwnedParentFile(dir, name string, data []byte, private bool, canReplace func([]byte) bool) error {
	path := filepath.Join(dir, name)
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("refusing to overwrite %s: not a regular file", path)
		}
		if canReplace != nil {
			existing, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("read %s: %w", path, err)
			}
			if !canReplace(existing) {
				return fmt.Errorf("refusing to overwrite %s: not generated by agent-deck", path)
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if private {
		if err := atomicfile.ReplacePrivate(path, data); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
		return nil
	}
	tmp, err := os.CreateTemp(dir, name+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("chmod %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename %s: %w", path, err)
	}
	return nil
}

// findChildClaudeMD returns the relative path (from parentDir) to the child
// project's CLAUDE.md. Checks .claude/CLAUDE.md first, then root CLAUDE.md.
// Returns "" if neither exists.
func findChildClaudeMD(parentDir, repoName string) string {
	candidates := []string{
		filepath.Join(repoName, ".claude", "CLAUDE.md"),
		filepath.Join(repoName, "CLAUDE.md"),
	}
	for _, rel := range candidates {
		if _, err := os.Stat(filepath.Join(parentDir, rel)); err == nil {
			return rel
		}
	}
	return ""
}

// WriteMultiRepoParentSettings writes a .claude/settings.json to parentDir
// containing the intersection of all child projects' permissions.allow and the
// union of permissions.deny and permissions.ask.
//
// Intersection for allow ensures no command is auto-approved in the parent that
// would be unsafe in any child project. Union for deny/ask ensures safety
// boundaries from any child are always enforced.
func WriteMultiRepoParentSettings(parentDir string, repoNames []string) error {
	if parentDir == "" {
		return fmt.Errorf("parentDir is empty")
	}
	if len(repoNames) == 0 {
		return fmt.Errorf("repoNames is empty")
	}

	claudeDir, err := ensureOwnedParentClaudeDir(parentDir)
	if err != nil {
		return err
	}

	type permissions struct {
		Allow []string `json:"allow,omitempty"`
		Deny  []string `json:"deny,omitempty"`
		Ask   []string `json:"ask,omitempty"`
	}
	type settingsFile struct {
		Permissions *permissions `json:"permissions,omitempty"`
	}

	var allAllow []map[string]bool
	denySet := map[string]bool{}
	askSet := map[string]bool{}

	for _, name := range repoNames {
		childSettings := findChildSettings(parentDir, name)
		if childSettings == "" {
			// If any child has no settings, intersection of allow is empty.
			allAllow = append(allAllow, map[string]bool{})
			continue
		}

		data, err := os.ReadFile(childSettings)
		if err != nil {
			allAllow = append(allAllow, map[string]bool{})
			continue
		}

		var sf settingsFile
		if err := json.Unmarshal(data, &sf); err != nil || sf.Permissions == nil {
			allAllow = append(allAllow, map[string]bool{})
			continue
		}

		allowSet := map[string]bool{}
		for _, a := range sf.Permissions.Allow {
			allowSet[a] = true
		}
		allAllow = append(allAllow, allowSet)

		for _, d := range sf.Permissions.Deny {
			denySet[d] = true
		}
		for _, a := range sf.Permissions.Ask {
			askSet[a] = true
		}
	}

	// Intersection of allow: only entries present in ALL child projects.
	var allowIntersection []string
	if len(allAllow) > 0 {
		for entry := range allAllow[0] {
			inAll := true
			for i := 1; i < len(allAllow); i++ {
				if !allAllow[i][entry] {
					inAll = false
					break
				}
			}
			if inAll {
				allowIntersection = append(allowIntersection, entry)
			}
		}
	}
	sort.Strings(allowIntersection)

	var denyList []string
	for d := range denySet {
		denyList = append(denyList, d)
	}
	sort.Strings(denyList)

	var askList []string
	for a := range askSet {
		askList = append(askList, a)
	}
	sort.Strings(askList)

	// Only write if there's something to configure.
	if len(allowIntersection) == 0 && len(denyList) == 0 && len(askList) == 0 {
		return nil
	}

	sf := settingsFile{
		Permissions: &permissions{
			Allow: allowIntersection,
			Deny:  denyList,
			Ask:   askList,
		},
	}

	out, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal settings: %w", err)
	}

	return writeOwnedParentFile(claudeDir, "settings.json", out, true, nil)
}

// findChildSettings returns the absolute path to a child project's
// .claude/settings.json, or "" if it doesn't exist.
func findChildSettings(parentDir, repoName string) string {
	p := filepath.Join(parentDir, repoName, ".claude", "settings.json")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// ApplyMultiRepoClaudeContext is the single integration point called from
// home.go after creating a multi-repo parent dir. It pre-accepts the trust
// dialog, writes a parent .claude/CLAUDE.md describing the layout (with @path
// imports for child project instructions), and generates a .claude/settings.json
// with the intersection of allowed permissions across all child projects.
//
// Only acts when tool == "claude" AND multiRepoEnabled is true. For any other
// combination it is a no-op, leaving claudeJSONPath untouched.
//
// repoNames is the list of subdirectory names inside parentDir (one per
// repo). The caller is responsible for deriving them from the multi-repo
// worktree result (see DeduplicateDirnames + CreateMultiRepoWorktrees).
func ApplyMultiRepoClaudeContext(tool string, multiRepoEnabled bool, claudeJSONPath, parentDir string, repoNames []string) error {
	if tool != "claude" || !multiRepoEnabled {
		return nil
	}
	if err := PreAcceptClaudeTrust(claudeJSONPath, parentDir); err != nil {
		return fmt.Errorf("pre-accept trust: %w", err)
	}
	// Sort for stable output across runs (map iteration in callers).
	sorted := append([]string(nil), repoNames...)
	sort.Strings(sorted)
	if err := WriteMultiRepoParentClaudeMD(parentDir, sorted); err != nil {
		return fmt.Errorf("write parent CLAUDE.md: %w", err)
	}
	if err := WriteMultiRepoParentSettings(parentDir, sorted); err != nil {
		return fmt.Errorf("write parent settings.json: %w", err)
	}
	return nil
}
