package session

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// Conductor .claude/settings.json permission allowlist (issue #1358).
//
// A Claude conductor's core read loop (status -> list -> session output) fires
// on every heartbeat and at startup. With dangerous_mode=false this produces a
// wall of permission prompts. We auto-allow genuinely read-only and safe
// lifecycle CLI commands, and scope file writes to the conductor's own data
// files — deliberately NOT the executable/config files in its directory.
//
// Security tightenings applied (maintainer ruling on #1358):
//   - session start/stop/restart are NOT silently auto-allowed. They replay the
//     session's stored command (which can be a permission-skipping wrapper) and
//     start/restart accept -m/--message prompt injection. They go to the ask
//     list so the user still confirms.
//
//     Ask rules prompt even in auto mode, overriding allow rules and the
//     auto-mode classifier. Users who want the conductor's permission mode to
//     decide set [conductor] permission_ask = false: setup then writes no ask
//     list and removes the entries it wrote before, keeping any the user
//     added. Setup does not track who wrote an entry, so a user rule that is
//     character for character identical to a managed one is removed too. The
//     commands stay off the allow list, so the default mode still prompts for
//     them.
//   - The write-allow is NOT a recursive /** over the conductor dir. A conductor
//     dir holds executables/config that run on spawn/hook (.claude/settings.json
//     = arbitrary hooks, .mcp.json = arbitrary stdio servers, .envrc = injected
//     env, *.sh = scripts). A recursive write-allow would let the conductor
//     silently rewrite any of these for arbitrary code execution on the next
//     hook/spawn, defeating dangerous_mode=false. Writes are scoped to data
//     files (*.md, state.json), and explicit deny rules guard the executable/
//     config paths (deny takes precedence over any broader glob).

// conductorAutoAllowCommands are the read-only / safe CLI commands a conductor
// may run without a prompt. Pure reads plus restart (replays the stored command
// but has no -m injection flag — acceptable per the ruling).
//
// Shell commands must be wrapped in Bash(...) — Claude Code interprets a bare
// string as a tool name, not a command, so an unwrapped entry would silently
// fail to match and the policy would not apply.
var conductorAutoAllowCommands = []string{
	"Bash(agent-deck status *)",
	"Bash(agent-deck list *)",
	"Bash(agent-deck session output *)",
	"Bash(agent-deck session show *)",
	"Bash(agent-deck session current)",
	"Bash(agent-deck inbox *)",
	"Bash(agent-deck mcp list)",
	"Bash(agent-deck version)",
	"Bash(agent-deck session restart *)",
}

// conductorAskCommands are mutating / lifecycle / replay-risk commands that must
// still prompt. Listed explicitly so the policy is auditable and so the user is
// asked rather than silently denied. Wrapped in Bash(...) for the same reason as
// the allow list. Written only while [conductor] permission_ask is on.
var conductorAskCommands = []string{
	"Bash(agent-deck session start *)",
	"Bash(agent-deck session stop *)",
	"Bash(agent-deck session send *)",
	"Bash(agent-deck launch *)",
	"Bash(agent-deck add *)",
	"Bash(agent-deck mcp attach *)",
	"Bash(agent-deck mcp detach *)",
	"Bash(agent-deck session set *)",
	"Bash(agent-deck session move *)",
	"Bash(agent-deck session switch-account *)",
	"Bash(agent-deck session switch-settle *)",
	"Bash(agent-deck session fork *)",
	"Bash(agent-deck session remove *)",
}

// conductorRulePath turns an absolute conductor dir into the absolute-path
// form Claude Code documents for permission rules: "//" followed by the path
// without its leading slash, so /home/u/cd becomes //home/u/cd. Prepending
// "//" to the raw absolute path would give ///home/u/cd, a form the docs do
// not define (https://code.claude.com/docs/en/permissions, "//path").
func conductorRulePath(absDir string) string {
	return "//" + strings.TrimPrefix(filepath.ToSlash(absDir), "/")
}

// conductorLegacyRulePath is the form setups before #3602 wrote: "//" + the
// dir as configured, so ///abs for an absolute dir and //rel for a relative
// one. Only used to strip those entries on re-run.
func conductorLegacyRulePath(dir string) string {
	return "//" + dir
}

// conductorGlobMetaChars are the characters Claude Code's gitignore-style
// path matcher may read as syntax rather than as a literal: * ? [ ] ! \, plus
// ( ) because they delimit the rule itself. A path segment starting with #
// counts too (see isConductorGlobMeta).
const conductorGlobMetaChars = "*?[]!\\()"

// isConductorGlobMeta reports whether the rune r at byte offset i of p is a
// glob metacharacter (see conductorGlobMetaChars).
func isConductorGlobMeta(p string, i int, r rune) bool {
	if strings.ContainsRune(conductorGlobMetaChars, r) {
		return true
	}
	return r == '#' && (i == 0 || p[i-1] == '/')
}

// conductorDirHasGlobMeta reports whether dir contains a glob metacharacter.
// An allow rule built from such a dir could match more than the conductor's
// own files.
func conductorDirHasGlobMeta(dir string) bool {
	slashed := filepath.ToSlash(dir)
	for i, r := range slashed {
		if isConductorGlobMeta(slashed, i, r) {
			return true
		}
	}
	return false
}

// conductorDenyRulePath is conductorRulePath with '?' in place of every glob
// metacharacter in the dir. Used only for deny rules.
//
// Every deny rule must still match the literal conductor dir: a dead deny is
// a hole, since in acceptEdits or bypass mode nothing else stops the write.
// '?' matches any one character, so the rule still covers the literal dir,
// and at most a few same-length siblings too, which is safe for a deny.
//
// Backslash escapes are not used. Claude Code un-escapes "\\" to "\" in rule
// content before matching, and its bundled matcher reads "\?" as a literal
// backslash followed by any character, so escaped denies for dirs with "\" or
// "?" matched nothing. A literal '*' mid-path also makes Claude Code reject
// the .mcp.json and .envrc rules as invalid, and an unbalanced paren rejects
// all four. Writing '?' avoids every one of these: the result uses no
// escapes, no '*' in the dir part and no parens. Every other character was
// checked against Claude Code's own validator, parser and matcher (PR #3608)
// and matches literally as is.
func conductorDenyRulePath(absDir string) string {
	p := conductorRulePath(absDir)
	var b strings.Builder
	for i, r := range p {
		if isConductorGlobMeta(p, i, r) {
			b.WriteByte('?')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// conductorWriteAllowPatterns builds the scoped file-write allowlist for a
// conductor directory (absDir must be absolute). Narrow on purpose: only the
// conductor's data files, never a recursive /** over the dir.
//
// Claude Code checks every built-in file-writing tool (Edit, Write, ...)
// against Edit(path) rules; a Write(path) rule never matches a file write
// (https://code.claude.com/docs/en/permissions, issue #3602). So these are
// Edit rules only.
//
// A dir with gitignore metacharacters gets no allow rules at all: the rule
// could match paths outside the conductor's data files. Writes then prompt.
//
// Claude Code matches these rules case-insensitively, so an allow also covers
// the same file names in a dir whose name differs only in case (on Linux, a
// different dir). Do not rely on letter case to isolate one conductor dir
// from another.
func conductorWriteAllowPatterns(absDir string) []string {
	if conductorDirHasGlobMeta(absDir) {
		return nil
	}
	p := conductorRulePath(absDir)
	return []string{
		"Edit(" + p + "/*.md)",
		"Edit(" + p + "/state.json)",
		"Edit(" + p + "/task-log.md)",
	}
}

// conductorWriteDenyPatterns builds deny rules for the executable/config paths
// inside a conductor directory (absDir must be absolute). Deny takes
// precedence over allow, so even if a broader allow glob is ever introduced
// these stay protected from self-escalation. Edit rules cover all
// file-writing tools (see conductorWriteAllowPatterns). Gitignore
// metacharacters in the dir become '?' so the rules still match the literal
// dir (see conductorDenyRulePath).
func conductorWriteDenyPatterns(absDir string) []string {
	p := conductorDenyRulePath(absDir)
	return []string{
		"Edit(" + p + "/.claude/**)",
		"Edit(" + p + "/.mcp.json)",
		"Edit(" + p + "/.envrc)",
		"Edit(" + p + "/*.sh)",
	}
}

// legacyConductorWriteAllowPatterns and legacyConductorWriteDenyPatterns are
// the rules earlier setups wrote and setup now removes on re-run:
//   - Write(...) rules (issue #3602), which never matched anything;
//   - Edit(...) and Write(...) rules in the ///abs form ("//" + the absolute
//     dir), which the docs do not define, or "//" + a relative dir, which
//     names a path under /. The canonical //abs Edit rules
//     replace them, so an upgraded file ends with exactly one managed set.
//
// A user rule character-for-character identical to one of these is removed
// too, the same trade-off as the ask list.
func legacyConductorWriteAllowPatterns(dir string) []string {
	old := conductorLegacyRulePath(dir)
	return []string{
		"Write(" + old + "/*.md)",
		"Write(" + old + "/state.json)",
		"Write(" + old + "/task-log.md)",
		"Edit(" + old + "/*.md)",
		"Edit(" + old + "/state.json)",
		"Edit(" + old + "/task-log.md)",
	}
}

func legacyConductorWriteDenyPatterns(dir string) []string {
	old := conductorLegacyRulePath(dir)
	return []string{
		"Write(" + old + "/.claude/**)",
		"Write(" + old + "/.mcp.json)",
		"Write(" + old + "/.envrc)",
		"Write(" + old + "/*.sh)",
		"Edit(" + old + "/.claude/**)",
		"Edit(" + old + "/.mcp.json)",
		"Edit(" + old + "/.envrc)",
		"Edit(" + old + "/*.sh)",
	}
}

// conductorPermissionAskEnabled reads [conductor] permission_ask. A config
// that fails to load keeps the ask list, the stricter policy.
func conductorPermissionAskEnabled() bool {
	cfg, err := LoadUserConfig()
	if err != nil || cfg == nil {
		return true
	}
	return cfg.Conductor.PermissionAskEnabled()
}

func writeConductorClaudeSettingsAt(dir string, permissionAsk bool) error {
	// Rules must name an absolute path: a relative dir would otherwise be
	// anchored at the filesystem root by the "//" prefix.
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolve conductor dir %s: %w", dir, err)
	}
	// Claude Code NFC-normalizes the file path it checks, but not the rule,
	// so a rule built from a dir spelled with combining marks (e + U+0301)
	// would match nothing: a dead deny. Rules are built from the NFC form of
	// the dir; files are still read and written at the dir as it is on disk.
	ruleDir := norm.NFC.String(absDir)
	// Setups before #3602 built rules from the dir as configured. For a
	// relative dir those name the wrong path (anchored at /), so strip the
	// legacy rules built from the raw dir as well as from the absolute one.
	legacyAllow := legacyConductorWriteAllowPatterns(absDir)
	legacyDeny := legacyConductorWriteDenyPatterns(absDir)
	if dir != absDir {
		legacyAllow = append(legacyAllow, legacyConductorWriteAllowPatterns(dir)...)
		legacyDeny = append(legacyDeny, legacyConductorWriteDenyPatterns(dir)...)
	}
	// Earlier setups built rules from the dir unnormalized: strip the
	// non-NFC forms, legacy and canonical, so only the NFC set remains.
	if ruleDir != absDir {
		legacyAllow = append(legacyAllow, conductorWriteAllowPatterns(absDir)...)
		legacyDeny = append(legacyDeny, conductorWriteDenyPatterns(absDir)...)
	}
	dir = absDir
	if conductorDirHasGlobMeta(ruleDir) {
		sessionLog.Warn("conductor_dir_has_glob_metacharacters",
			slog.String("dir", dir),
			slog.String("effect", "no file-write allow rules written; deny rules use ? in place of each metacharacter so they still match this dir; conductor data-file writes will prompt"))
	}
	claudeDir := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", claudeDir, err)
	}
	settingsPath := filepath.Join(claudeDir, "settings.json")

	// Preserve any existing top-level keys (and any user-added permissions).
	root := map[string]json.RawMessage{}
	if data, err := os.ReadFile(settingsPath); err == nil {
		if uErr := json.Unmarshal(data, &root); uErr != nil {
			// Don't clobber a file we can't parse — surface the error instead.
			return fmt.Errorf("existing %s is not valid JSON: %w", settingsPath, uErr)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", settingsPath, err)
	}

	// Preserve every nested permissions key (defaultMode, additionalDirectories,
	// disableBypassPermissionsMode, etc.). We only touch the three string arrays
	// we manage — allow, deny, ask — and write the rest back untouched.
	permsObj := map[string]json.RawMessage{}
	if raw, ok := root["permissions"]; ok {
		if err := json.Unmarshal(raw, &permsObj); err != nil {
			return fmt.Errorf("existing permissions in %s is not valid JSON: %w", settingsPath, err)
		}
	}

	existingAllow, err := removeLegacyEntriesRaw(permsObj["allow"], legacyAllow)
	if err != nil {
		return fmt.Errorf("clean permissions.allow in %s: %w", settingsPath, err)
	}
	existingDeny, err := removeLegacyEntriesRaw(permsObj["deny"], legacyDeny)
	if err != nil {
		return fmt.Errorf("clean permissions.deny in %s: %w", settingsPath, err)
	}
	allow, err := mergeUniqueRaw(existingAllow, conductorAutoAllowCommands, conductorWriteAllowPatterns(ruleDir))
	if err != nil {
		return fmt.Errorf("merge permissions.allow in %s: %w", settingsPath, err)
	}
	deny, err := mergeUniqueRaw(existingDeny, conductorWriteDenyPatterns(ruleDir))
	if err != nil {
		return fmt.Errorf("merge permissions.deny in %s: %w", settingsPath, err)
	}
	permsObj["allow"] = allow
	permsObj["deny"] = deny
	if permissionAsk {
		ask, err := mergeUniqueRaw(permsObj["ask"], conductorAskCommands)
		if err != nil {
			return fmt.Errorf("merge permissions.ask in %s: %w", settingsPath, err)
		}
		permsObj["ask"] = ask
	} else if raw, ok := permsObj["ask"]; ok {
		ask, err := removeEntriesRaw(raw, conductorAskCommands)
		if err != nil {
			return fmt.Errorf("clean permissions.ask in %s: %w", settingsPath, err)
		}
		if ask == nil {
			delete(permsObj, "ask")
		} else {
			permsObj["ask"] = ask
		}
	}

	permsJSON, err := json.Marshal(permsObj)
	if err != nil {
		return fmt.Errorf("marshal permissions: %w", err)
	}
	root["permissions"] = permsJSON

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal settings: %w", err)
	}
	out = append(out, '\n')
	if err := atomicfile.WritePrivate(settingsPath, out); err != nil {
		return fmt.Errorf("write %s: %w", settingsPath, err)
	}
	return nil
}

// removeLegacyEntriesRaw is removeEntriesRaw for a list that may be absent: an
// absent list stays absent (nil) and is left for the merge to create.
func removeLegacyEntriesRaw(existing json.RawMessage, remove []string) (json.RawMessage, error) {
	if len(existing) == 0 {
		return nil, nil
	}
	return removeEntriesRaw(existing, remove)
}

// removeEntriesRaw drops the given entries from a JSON string array, keeping the
// rest in their original order. It returns nil when nothing is left.
func removeEntriesRaw(existing json.RawMessage, remove []string) (json.RawMessage, error) {
	var base []string
	if err := json.Unmarshal(existing, &base); err != nil {
		return nil, fmt.Errorf("not a JSON string array: %w", err)
	}
	drop := map[string]bool{}
	for _, r := range remove {
		drop[r] = true
	}
	kept := []string{}
	for _, b := range base {
		if !drop[b] {
			kept = append(kept, b)
		}
	}
	if len(kept) == 0 {
		return nil, nil
	}
	return json.Marshal(kept)
}

// mergeUniqueRaw decodes an existing JSON string array (which may be nil/absent,
// preserving any user-added entries), appends the managed additions skipping
// duplicates, and returns a sorted JSON array for deterministic output. Returns
// an error if the existing value is present but not a JSON string array.
func mergeUniqueRaw(existing json.RawMessage, additions ...[]string) (json.RawMessage, error) {
	var base []string
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &base); err != nil {
			return nil, fmt.Errorf("not a JSON string array: %w", err)
		}
	}
	seen := map[string]bool{}
	merged := []string{}
	appendUnique := func(s string) {
		if !seen[s] {
			seen[s] = true
			merged = append(merged, s)
		}
	}
	for _, b := range base {
		appendUnique(b)
	}
	for _, add := range additions {
		for _, a := range add {
			appendUnique(a)
		}
	}
	sort.Strings(merged)
	return json.Marshal(merged)
}
