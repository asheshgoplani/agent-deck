package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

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

// conductorWriteAllowPatterns builds the scoped file-write allowlist for a
// conductor directory. Narrow on purpose: only the conductor's data files, never
// a recursive /** over the dir.
//
// Claude Code checks every built-in file-writing tool (Edit, Write, ...)
// against Edit(path) rules; a Write(path) rule never matches a file write
// (https://code.claude.com/docs/en/permissions, issue #3602). So these are
// Edit rules only.
func conductorWriteAllowPatterns(dir string) []string {
	return []string{
		"Edit(//" + dir + "/*.md)",
		"Edit(//" + dir + "/state.json)",
		"Edit(//" + dir + "/task-log.md)",
	}
}

// conductorWriteDenyPatterns builds deny rules for the executable/config paths
// inside a conductor directory. Deny takes precedence over allow, so even if a
// broader allow glob is ever introduced these stay protected from
// self-escalation. Edit rules cover all file-writing tools (see
// conductorWriteAllowPatterns).
func conductorWriteDenyPatterns(dir string) []string {
	return []string{
		"Edit(//" + dir + "/.claude/**)",
		"Edit(//" + dir + "/.mcp.json)",
		"Edit(//" + dir + "/.envrc)",
		"Edit(//" + dir + "/*.sh)",
	}
}

// legacyConductorWriteAllowPatterns and legacyConductorWriteDenyPatterns are
// the Write(...) rules earlier setups wrote (issue #3602). They never matched
// anything; setup removes these exact entries on re-run. Each legacy deny entry
// has an Edit(...) twin in conductorWriteDenyPatterns, so no deny coverage is
// lost. A user rule character-for-character identical to one of these is
// removed too, the same trade-off as the ask list.
func legacyConductorWriteAllowPatterns(dir string) []string {
	return []string{
		"Write(//" + dir + "/*.md)",
		"Write(//" + dir + "/state.json)",
		"Write(//" + dir + "/task-log.md)",
	}
}

func legacyConductorWriteDenyPatterns(dir string) []string {
	return []string{
		"Write(//" + dir + "/.claude/**)",
		"Write(//" + dir + "/.mcp.json)",
		"Write(//" + dir + "/.envrc)",
		"Write(//" + dir + "/*.sh)",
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

	existingAllow, err := removeLegacyEntriesRaw(permsObj["allow"], legacyConductorWriteAllowPatterns(dir))
	if err != nil {
		return fmt.Errorf("clean permissions.allow in %s: %w", settingsPath, err)
	}
	existingDeny, err := removeLegacyEntriesRaw(permsObj["deny"], legacyConductorWriteDenyPatterns(dir))
	if err != nil {
		return fmt.Errorf("clean permissions.deny in %s: %w", settingsPath, err)
	}
	allow, err := mergeUniqueRaw(existingAllow, conductorAutoAllowCommands, conductorWriteAllowPatterns(dir))
	if err != nil {
		return fmt.Errorf("merge permissions.allow in %s: %w", settingsPath, err)
	}
	deny, err := mergeUniqueRaw(existingDeny, conductorWriteDenyPatterns(dir))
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
