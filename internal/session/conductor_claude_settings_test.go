package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"
)

// Regression tests for issue #1358: conductor .claude/settings.json auto-allow
// policy with maintainer tightenings (read-only auto-allowed; lifecycle/mutating
// commands prompted; conductor-dir executable/config writes NOT blanket-allowed).

type conductorPermissions struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
	Ask   []string `json:"ask,omitempty"`
}

func loadConductorPerms(t *testing.T, dir string) conductorPermissions {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("settings.json not valid JSON: %v\n%s", err, data)
	}
	raw, ok := root["permissions"]
	if !ok {
		t.Fatalf("settings.json missing permissions key:\n%s", data)
	}
	var perms conductorPermissions
	if err := json.Unmarshal(raw, &perms); err != nil {
		t.Fatalf("permissions not valid JSON: %v", err)
	}
	return perms
}

func permContains(list []string, want string) bool {
	for _, e := range list {
		if e == want {
			return true
		}
	}
	return false
}

// canonRuleDir is the documented absolute-path rule form for dir: "//" then
// the path without its leading slash (/home/u/cd -> //home/u/cd). Spelled out
// here so the tests build on code that predates it.
func canonRuleDir(dir string) string {
	return "//" + strings.TrimPrefix(filepath.ToSlash(dir), "/")
}

// legacyRuleDir is the ///abs form setups before #3602 wrote ("//" + dir).
func legacyRuleDir(dir string) string {
	return "//" + dir
}

func anyHasPrefix(list []string, prefix string) bool {
	for _, e := range list {
		if strings.HasPrefix(e, prefix) {
			return true
		}
	}
	return false
}

// TestConductorClaudeSettings_ReadOnlyAutoAllowed verifies genuinely read-only
// commands are in the allow list with no prompt.
func TestConductorClaudeSettings_ReadOnlyAutoAllowed(t *testing.T) {
	dir := t.TempDir()
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
	}
	perms := loadConductorPerms(t, dir)

	for _, cmd := range []string{
		"Bash(agent-deck status *)",
		"Bash(agent-deck list *)",
		"Bash(agent-deck session output *)",
		"Bash(agent-deck session show *)",
		"Bash(agent-deck inbox *)",
		"Bash(agent-deck session restart *)",
	} {
		if !permContains(perms.Allow, cmd) {
			t.Errorf("expected read-only/safe command auto-allowed: %q\nallow=%v", cmd, perms.Allow)
		}
	}
	// Shell commands must be Bash(...)-wrapped — a bare command string is read by
	// Claude Code as a tool name and silently never matches.
	for _, bare := range []string{"agent-deck status *", "agent-deck list *"} {
		if permContains(perms.Allow, bare) {
			t.Errorf("command must be Bash(...)-wrapped, found bare entry: %q", bare)
		}
	}
}

// TestConductorClaudeSettings_LifecycleAndMutatingPrompt verifies the dangerous
// command-replay / injection surfaces are NOT silently auto-allowed and instead
// go to the ask (prompt) list.
func TestConductorClaudeSettings_LifecycleAndMutatingPrompt(t *testing.T) {
	dir := t.TempDir()
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
	}
	perms := loadConductorPerms(t, dir)

	for _, cmd := range []string{
		"Bash(agent-deck session start *)",
		"Bash(agent-deck session stop *)",
		"Bash(agent-deck session send *)",
		"Bash(agent-deck launch *)",
	} {
		if permContains(perms.Allow, cmd) {
			t.Errorf("mutating/lifecycle command must NOT be auto-allowed: %q\nallow=%v", cmd, perms.Allow)
		}
		if !permContains(perms.Ask, cmd) {
			t.Errorf("mutating/lifecycle command must be in ask list: %q\nask=%v", cmd, perms.Ask)
		}
	}
}

// TestConductorClaudeSettings_NoBlanketDirWrite is the core security guarantee:
// writes are NOT blanket-allowed over the conductor dir, and the executable/
// config paths are explicitly denied (deny takes precedence).
func TestConductorClaudeSettings_NoBlanketDirWrite(t *testing.T) {
	dir := t.TempDir()
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
	}
	perms := loadConductorPerms(t, dir)

	// No recursive write/edit over the whole conductor dir.
	for _, bad := range []string{
		"Write(" + canonRuleDir(dir) + "/**)",
		"Edit(" + canonRuleDir(dir) + "/**)",
	} {
		if permContains(perms.Allow, bad) {
			t.Errorf("must NOT blanket write-allow the conductor dir: %q", bad)
		}
	}
	if anyHasPrefix(perms.Allow, "Write("+canonRuleDir(dir)+"/**") || anyHasPrefix(perms.Allow, "Edit("+canonRuleDir(dir)+"/**") {
		t.Errorf("must NOT have a recursive write-allow glob over the conductor dir\nallow=%v", perms.Allow)
	}

	// The executable/config paths must be explicitly denied. Edit rules cover
	// every file-writing tool (#3602).
	for _, deny := range []string{
		"Edit(" + canonRuleDir(dir) + "/.claude/**)",
		"Edit(" + canonRuleDir(dir) + "/.mcp.json)",
		"Edit(" + canonRuleDir(dir) + "/.envrc)",
		"Edit(" + canonRuleDir(dir) + "/*.sh)",
	} {
		if !permContains(perms.Deny, deny) {
			t.Errorf("expected deny rule for self-escalation path: %q\ndeny=%v", deny, perms.Deny)
		}
	}

	// Scoped data-file writes ARE allowed.
	for _, allow := range []string{
		"Edit(" + canonRuleDir(dir) + "/state.json)",
		"Edit(" + canonRuleDir(dir) + "/task-log.md)",
	} {
		if !permContains(perms.Allow, allow) {
			t.Errorf("expected scoped data-file write allowed: %q\nallow=%v", allow, perms.Allow)
		}
	}
}

// TestConductorClaudeSettings_Idempotent verifies re-running setup does not
// duplicate entries and preserves unmanaged top-level keys plus user-added
// permissions.
func TestConductorClaudeSettings_Idempotent(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// Pre-seed with an unmanaged key and a user-added permission.
	seed := `{"model":"opus","permissions":{"allow":["Bash(ls *)"]}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(seed), 0o644); err != nil {
		t.Fatalf("seed write: %v", err)
	}

	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("second write: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	// Unmanaged key preserved.
	if string(root["model"]) != `"opus"` {
		t.Errorf("unmanaged top-level key must be preserved, got model=%s", root["model"])
	}
	perms := loadConductorPerms(t, dir)
	// User-added permission preserved.
	if !permContains(perms.Allow, "Bash(ls *)") {
		t.Errorf("user-added permission must be preserved\nallow=%v", perms.Allow)
	}
	// No duplicate of a managed entry.
	count := 0
	for _, e := range perms.Allow {
		if e == "Bash(agent-deck status *)" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("managed entry duplicated after re-run: count=%d\nallow=%v", count, perms.Allow)
	}
}

// TestConductorClaudeSettings_PreservesNestedPermissionKeys verifies that
// unmanaged nested keys inside the permissions object (defaultMode,
// additionalDirectories, security-sensitive disableBypassPermissionsMode) are
// preserved across a merge — we only touch allow/ask/deny.
func TestConductorClaudeSettings_PreservesNestedPermissionKeys(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seed := `{"permissions":{"defaultMode":"acceptEdits","disableBypassPermissionsMode":"disable","additionalDirectories":["/tmp/extra"],"allow":["Bash(ls *)"]}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(seed), 0o644); err != nil {
		t.Fatalf("seed write: %v", err)
	}

	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("write: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	var permsObj map[string]json.RawMessage
	if err := json.Unmarshal(root["permissions"], &permsObj); err != nil {
		t.Fatalf("permissions not valid JSON: %v", err)
	}
	// Compare semantically (re-marshal to canonical form) since MarshalIndent
	// reformats whitespace in preserved raw values.
	canon := func(raw json.RawMessage) string {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("re-unmarshal preserved value: %v", err)
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	for key, want := range map[string]string{
		"defaultMode":                  `"acceptEdits"`,
		"disableBypassPermissionsMode": `"disable"`,
		"additionalDirectories":        `["/tmp/extra"]`,
	} {
		got := canon(permsObj[key])
		if got != want {
			t.Errorf("nested permissions key %q must be preserved: want %s, got %s", key, want, got)
		}
	}
	// And the user-added allow entry survives alongside the managed ones.
	perms := loadConductorPerms(t, dir)
	if !permContains(perms.Allow, "Bash(ls *)") {
		t.Errorf("user-added allow entry must survive\nallow=%v", perms.Allow)
	}
	if !permContains(perms.Allow, "Bash(agent-deck status *)") {
		t.Errorf("managed allow entry must be present\nallow=%v", perms.Allow)
	}
}

// TestConductorClaudeSettings_PermissionAskOff verifies [conductor]
// permission_ask = false: a fresh write has no ask list, the mutating commands
// are still not auto-allowed, and allow/deny match the default policy.
func TestConductorClaudeSettings_PermissionAskOff(t *testing.T) {
	dir := t.TempDir()
	if err := writeConductorClaudeSettingsAt(dir, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	perms := loadConductorPerms(t, dir)
	if perms.Ask != nil {
		t.Errorf("permission_ask = false must not write an ask list\nask=%v", perms.Ask)
	}
	for _, cmd := range conductorAskCommands {
		if permContains(perms.Allow, cmd) {
			t.Errorf("mutating/lifecycle command must NOT be auto-allowed: %q", cmd)
		}
	}

	withAsk := t.TempDir()
	if err := writeConductorClaudeSettingsAt(withAsk, true); err != nil {
		t.Fatalf("write: %v", err)
	}
	want := loadConductorPerms(t, withAsk)
	rebase := func(list []string) string {
		return strings.ReplaceAll(strings.Join(list, "\n"), withAsk, dir)
	}
	if strings.Join(perms.Allow, "\n") != rebase(want.Allow) {
		t.Errorf("allow differs from the default policy:\ngot  %v\nwant %v", perms.Allow, want.Allow)
	}
	if strings.Join(perms.Deny, "\n") != rebase(want.Deny) {
		t.Errorf("deny differs from the default policy:\ngot  %v\nwant %v", perms.Deny, want.Deny)
	}
}

// TestConductorClaudeSettings_PermissionAskOffRemovesManagedEntries verifies
// turning permission_ask off over an existing file drops exactly the managed
// ask entries, keeps the user's own, drops an empty ask key, and that turning
// it back on restores the managed entries.
func TestConductorClaudeSettings_PermissionAskOffRemovesManagedEntries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		userAsk []string
	}{
		{name: "user entry kept", userAsk: []string{"Bash(git push *)"}},
		{name: "only managed entries", userAsk: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			claudeDir := filepath.Join(dir, ".claude")
			seed := `{"permissions":{"ask":["Bash(git push *)"]}}`
			if tc.userAsk == nil {
				seed = `{}`
			}
			if err := os.MkdirAll(claudeDir, 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(seed), 0o644); err != nil {
				t.Fatalf("seed write: %v", err)
			}
			if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
				t.Fatalf("write with ask: %v", err)
			}
			before := loadConductorPerms(t, dir)

			if err := writeConductorClaudeSettingsAt(dir, false); err != nil {
				t.Fatalf("write without ask: %v", err)
			}
			got := loadConductorPerms(t, dir)
			if strings.Join(got.Ask, "\n") != strings.Join(tc.userAsk, "\n") {
				t.Errorf("ask = %v, want %v", got.Ask, tc.userAsk)
			}
			if tc.userAsk == nil {
				data, _ := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
				if strings.Contains(string(data), `"ask"`) {
					t.Errorf("empty ask list must be dropped:\n%s", data)
				}
			}
			if strings.Join(got.Allow, "\n") != strings.Join(before.Allow, "\n") {
				t.Errorf("allow changed:\ngot  %v\nwant %v", got.Allow, before.Allow)
			}
			if strings.Join(got.Deny, "\n") != strings.Join(before.Deny, "\n") {
				t.Errorf("deny changed:\ngot  %v\nwant %v", got.Deny, before.Deny)
			}

			if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
				t.Fatalf("write with ask again: %v", err)
			}
			if again := loadConductorPerms(t, dir); strings.Join(again.Ask, "\n") != strings.Join(before.Ask, "\n") {
				t.Errorf("turning permission_ask back on: ask = %v, want %v", again.Ask, before.Ask)
			}
		})
	}
}

// TestWriteConductorClaudeSettings_ReadsPermissionAskFromConfig verifies the
// named-conductor entry point honors [conductor] permission_ask from
// config.toml, and keeps the ask list when the key is absent.
func TestWriteConductorClaudeSettings_ReadsPermissionAskFromConfig(t *testing.T) {
	for _, tc := range []struct {
		name    string
		config  string
		wantAsk bool
	}{
		{name: "absent", config: "", wantAsk: true},
		{name: "true", config: "permission_ask = true\n", wantAsk: true},
		{name: "false", config: "permission_ask = false\n", wantAsk: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, xdgConfigHome, _ := setupSessionXDGPathEnv(t)
			root := t.TempDir()
			cfgDir := filepath.Join(xdgConfigHome, "agent-deck")
			if err := os.MkdirAll(cfgDir, 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			cfg := "[conductor]\ndir = \"" + root + "\"\n" + tc.config
			if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(cfg), 0o600); err != nil {
				t.Fatalf("write config.toml: %v", err)
			}
			ClearUserConfigCache()
			t.Cleanup(ClearUserConfigCache)

			if err := WriteConductorClaudeSettings("alpha"); err != nil {
				t.Fatalf("WriteConductorClaudeSettings: %v", err)
			}
			perms := loadConductorPerms(t, filepath.Join(root, "alpha"))
			if got := permContains(perms.Ask, "Bash(agent-deck session send *)"); got != tc.wantAsk {
				t.Errorf("session send in ask = %v, want %v\nask=%v", got, tc.wantAsk, perms.Ask)
			}
		})
	}
}

// TestConductorClaudeSettings_PermissionAskOffIdenticalUserRule pins the
// documented edge case: setup does not track who wrote an ask entry, so with
// permission_ask = false a user rule identical to a managed one is removed,
// while a narrower user rule for the same command is kept.
func TestConductorClaudeSettings_PermissionAskOffIdenticalUserRule(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seed := `{"permissions":{"ask":["Bash(agent-deck session send *)","Bash(agent-deck session send prod-*)"]}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(seed), 0o644); err != nil {
		t.Fatalf("seed write: %v", err)
	}
	if err := writeConductorClaudeSettingsAt(dir, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	perms := loadConductorPerms(t, dir)
	if permContains(perms.Ask, "Bash(agent-deck session send *)") {
		t.Errorf("identical-to-managed rule is treated as managed and must be removed\nask=%v", perms.Ask)
	}
	if !permContains(perms.Ask, "Bash(agent-deck session send prod-*)") {
		t.Errorf("narrower user rule must be kept\nask=%v", perms.Ask)
	}
}

// Issue #3602: Claude Code checks file writes only against Edit(path) rules; a
// Write(path) rule never matches. The scoped data-file allows must be Edit
// rules and setup must write no Write(...) rule at all.
func TestConductorClaudeSettings_DataFileAllowsAreEditRules(t *testing.T) {
	for _, permissionAsk := range []bool{true, false} {
		dir := t.TempDir()
		if err := writeConductorClaudeSettingsAt(dir, permissionAsk); err != nil {
			t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
		}
		perms := loadConductorPerms(t, dir)
		for _, want := range []string{
			"Edit(" + canonRuleDir(dir) + "/state.json)",
			"Edit(" + canonRuleDir(dir) + "/task-log.md)",
			"Edit(" + canonRuleDir(dir) + "/*.md)",
		} {
			if !permContains(perms.Allow, want) {
				t.Errorf("permission_ask=%v: allow is missing %q\nallow=%v", permissionAsk, want, perms.Allow)
			}
		}
		for name, list := range map[string][]string{"allow": perms.Allow, "deny": perms.Deny, "ask": perms.Ask} {
			if anyHasPrefix(list, "Write(") {
				t.Errorf("permission_ask=%v: %s has a Write(...) rule, which Claude Code never matches\n%s=%v", permissionAsk, name, name, list)
			}
		}
	}
}

// Issue #3602: the file-write allow list is exactly the three scoped data-file
// rules — no wider path, no new glob.
func TestConductorClaudeSettings_FileAllowListNotWidened(t *testing.T) {
	dir := t.TempDir()
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
	}
	perms := loadConductorPerms(t, dir)
	var fileRules []string
	for _, e := range perms.Allow {
		if !strings.HasPrefix(e, "Bash(") {
			fileRules = append(fileRules, e)
		}
	}
	want := []string{
		"Edit(" + canonRuleDir(dir) + "/*.md)",
		"Edit(" + canonRuleDir(dir) + "/state.json)",
		"Edit(" + canonRuleDir(dir) + "/task-log.md)",
	}
	if strings.Join(fileRules, "\n") != strings.Join(want, "\n") {
		t.Errorf("non-Bash allow rules:\ngot  %v\nwant %v", fileRules, want)
	}
}

// oldManagedWriteAllow and oldManagedWriteDeny are the Write(...) rules setup
// wrote before #3602, spelled out here so the tests also build on old code.
func oldManagedWriteAllow(dir string) []string {
	return []string{
		"Write(//" + dir + "/*.md)",
		"Write(//" + dir + "/state.json)",
		"Write(//" + dir + "/task-log.md)",
	}
}

func oldManagedWriteDeny(dir string) []string {
	return []string{
		"Write(//" + dir + "/.claude/**)",
		"Write(//" + dir + "/.mcp.json)",
		"Write(//" + dir + "/.envrc)",
		"Write(//" + dir + "/*.sh)",
	}
}

// Issue #3602: every path an old Write(...) deny named stays denied by an
// Edit(...) rule, so dropping the Write rules loses no coverage.
func TestConductorClaudeSettings_DenyCoverageKept(t *testing.T) {
	dir := t.TempDir()
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
	}
	perms := loadConductorPerms(t, dir)
	for _, old := range oldManagedWriteDeny(dir) {
		twin := "Edit(" + canonRuleDir(dir) + strings.TrimPrefix(old, "Write("+legacyRuleDir(dir))
		if !permContains(perms.Deny, twin) {
			t.Errorf("legacy deny %q has no Edit twin %q in deny=%v", old, twin, perms.Deny)
		}
	}
}

// Issue #3602: re-running setup over a settings.json written by an older
// version removes exactly the managed Write(...) rules and keeps every user
// rule, including user Write(...) rules for other paths. Idempotent.
func TestConductorClaudeSettings_UpgradeStripsManagedWriteRules(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	userAllow := []string{"Bash(ls *)", "Write(//" + dir + "/notes/**)", "Write(//tmp/x)"}
	userDeny := []string{"Write(//" + dir + "/secret.txt)", "Edit(//etc/**)"}
	oldAllow := append(append([]string{}, userAllow...),
		"Edit(//"+dir+"/*.md)",
		"Write(//"+dir+"/*.md)",
		"Write(//"+dir+"/state.json)",
		"Write(//"+dir+"/task-log.md)",
	)
	oldDeny := append(append([]string{}, userDeny...),
		"Write(//"+dir+"/.claude/**)",
		"Edit(//"+dir+"/.claude/**)",
		"Write(//"+dir+"/.mcp.json)",
		"Edit(//"+dir+"/.mcp.json)",
		"Write(//"+dir+"/.envrc)",
		"Edit(//"+dir+"/.envrc)",
		"Write(//"+dir+"/*.sh)",
		"Edit(//"+dir+"/*.sh)",
	)
	seed, _ := json.Marshal(map[string]any{
		"model":       "opus",
		"permissions": map[string]any{"allow": oldAllow, "deny": oldDeny},
	})
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), seed, 0o644); err != nil {
		t.Fatalf("seed write: %v", err)
	}

	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("write: %v", err)
	}
	first := loadConductorPerms(t, dir)
	for _, managed := range append(append(oldManagedWriteAllow(dir), oldManagedWriteDeny(dir)...), oldManagedEditLegacy(dir)...) {
		if permContains(first.Allow, managed) || permContains(first.Deny, managed) {
			t.Errorf("managed legacy rule %q survived the upgrade\nallow=%v\ndeny=%v", managed, first.Allow, first.Deny)
		}
	}
	for _, u := range userAllow {
		if !permContains(first.Allow, u) {
			t.Errorf("user allow rule %q was removed\nallow=%v", u, first.Allow)
		}
	}
	for _, u := range userDeny {
		if !permContains(first.Deny, u) {
			t.Errorf("user deny rule %q was removed\ndeny=%v", u, first.Deny)
		}
	}
	for _, want := range append(conductorWriteAllowPatterns(dir), conductorAutoAllowCommands...) {
		if !permContains(first.Allow, want) {
			t.Errorf("managed allow %q missing after upgrade", want)
		}
	}
	for _, want := range conductorWriteDenyPatterns(dir) {
		if !permContains(first.Deny, want) {
			t.Errorf("managed deny %q missing after upgrade", want)
		}
	}

	settingsPath := filepath.Join(claudeDir, "settings.json")
	firstBytes, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("second write: %v", err)
	}
	secondBytes, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(secondBytes) != string(firstBytes) {
		t.Errorf("re-run not idempotent:\nfirst:\n%s\nsecond:\n%s", firstBytes, secondBytes)
	}
	if !strings.Contains(string(secondBytes), `"model": "opus"`) {
		t.Errorf("unmanaged key lost:\n%s", secondBytes)
	}
}

// oldManagedEditLegacy are the Edit(...) rules setup wrote before the path
// form was fixed: "//" + the absolute dir, giving ///abs, a form the Claude
// Code docs do not define.
func oldManagedEditLegacy(dir string) []string {
	var out []string
	for _, suffix := range []string{"/*.md)", "/state.json)", "/task-log.md)", "/.claude/**)", "/.mcp.json)", "/.envrc)", "/*.sh)"} {
		out = append(out, "Edit("+legacyRuleDir(dir)+suffix)
	}
	return out
}

// managedFileRules returns the non-Bash rules in list that name dir in any
// form, canonical or legacy.
func managedFileRules(list []string, dir string) []string {
	var out []string
	for _, e := range list {
		if strings.Contains(e, strings.TrimPrefix(filepath.ToSlash(dir), "/")) && !strings.HasPrefix(e, "Bash(") {
			out = append(out, e)
		}
	}
	return out
}

// Rules use the documented absolute form //abs (the docs define "//path" as
// the path from the filesystem root). No rule may use the undefined ///abs
// form, in allow, deny or ask.
func TestConductorClaudeSettings_NoTripleSlashRules(t *testing.T) {
	for _, permissionAsk := range []bool{true, false} {
		dir := t.TempDir()
		if err := writeConductorClaudeSettingsAt(dir, permissionAsk); err != nil {
			t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
		}
		perms := loadConductorPerms(t, dir)
		for name, list := range map[string][]string{"allow": perms.Allow, "deny": perms.Deny, "ask": perms.Ask} {
			for _, e := range list {
				if strings.Contains(e, "(///") {
					t.Errorf("permission_ask=%v: %s rule %q uses the undefined ///abs form", permissionAsk, name, e)
				}
			}
		}
	}
}

// The managed file rules are exactly the canonical //abs set, allow and deny.
func TestConductorClaudeSettings_CanonicalAbsoluteForm(t *testing.T) {
	dir := t.TempDir()
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
	}
	perms := loadConductorPerms(t, dir)
	c := canonRuleDir(dir)
	if !strings.HasPrefix(c, "//") || strings.HasPrefix(c, "///") {
		t.Fatalf("test helper built %q", c)
	}
	wantAllow := []string{"Edit(" + c + "/*.md)", "Edit(" + c + "/state.json)", "Edit(" + c + "/task-log.md)"}
	wantDeny := []string{"Edit(" + c + "/*.sh)", "Edit(" + c + "/.claude/**)", "Edit(" + c + "/.envrc)", "Edit(" + c + "/.mcp.json)"}
	if got := managedFileRules(perms.Allow, dir); strings.Join(got, "\n") != strings.Join(wantAllow, "\n") {
		t.Errorf("allow file rules:\ngot  %v\nwant %v", got, wantAllow)
	}
	if got := managedFileRules(perms.Deny, dir); strings.Join(got, "\n") != strings.Join(wantDeny, "\n") {
		t.Errorf("deny file rules:\ngot  %v\nwant %v", got, wantDeny)
	}
}

// Upgrading a settings.json that holds only the old ///abs Edit rules (what
// setup wrote after #3602 was first fixed) leaves exactly one canonical set,
// keeps user rules, and a second run changes no byte.
func TestConductorClaudeSettings_UpgradeFromTripleSlashForm(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	legacy := legacyRuleDir(dir)
	userAllow := []string{"Bash(ls *)", "Edit(" + legacy + "/notes/x.txt)"}
	userDeny := []string{"Edit(//etc/**)"}
	oldAllow := append(append([]string{}, userAllow...),
		"Edit("+legacy+"/*.md)", "Edit("+legacy+"/state.json)", "Edit("+legacy+"/task-log.md)")
	oldDeny := append(append([]string{}, userDeny...),
		"Edit("+legacy+"/.claude/**)", "Edit("+legacy+"/.mcp.json)", "Edit("+legacy+"/.envrc)", "Edit("+legacy+"/*.sh)")
	seed, _ := json.Marshal(map[string]any{
		"permissions": map[string]any{"allow": oldAllow, "deny": oldDeny, "defaultMode": "default"},
	})
	settingsPath := filepath.Join(claudeDir, "settings.json")
	if err := os.WriteFile(settingsPath, seed, 0o644); err != nil {
		t.Fatalf("seed write: %v", err)
	}
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("write: %v", err)
	}
	perms := loadConductorPerms(t, dir)
	c := canonRuleDir(dir)
	wantAllow := []string{"Edit(" + legacy + "/notes/x.txt)", "Edit(" + c + "/*.md)", "Edit(" + c + "/state.json)", "Edit(" + c + "/task-log.md)"}
	wantDeny := []string{"Edit(" + c + "/*.sh)", "Edit(" + c + "/.claude/**)", "Edit(" + c + "/.envrc)", "Edit(" + c + "/.mcp.json)"}
	if got := managedFileRules(perms.Allow, dir); strings.Join(got, "\n") != strings.Join(wantAllow, "\n") {
		t.Errorf("allow file rules after upgrade:\ngot  %v\nwant %v", got, wantAllow)
	}
	if got := managedFileRules(perms.Deny, dir); strings.Join(got, "\n") != strings.Join(wantDeny, "\n") {
		t.Errorf("deny file rules after upgrade:\ngot  %v\nwant %v", got, wantDeny)
	}
	for _, u := range userAllow {
		if !permContains(perms.Allow, u) {
			t.Errorf("user allow rule %q was removed", u)
		}
	}
	for _, u := range userDeny {
		if !permContains(perms.Deny, u) {
			t.Errorf("user deny rule %q was removed", u)
		}
	}
	first, _ := os.ReadFile(settingsPath)
	if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
		t.Fatalf("second write: %v", err)
	}
	second, _ := os.ReadFile(settingsPath)
	if string(first) != string(second) {
		t.Errorf("re-run not idempotent:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
	if !strings.Contains(string(second), `"defaultMode": "default"`) {
		t.Errorf("nested permissions key lost:\n%s", second)
	}
}

// A relative conductor dir is made absolute before rules are built; "//" +
// a relative path would anchor the rule at the filesystem root.
func TestConductorClaudeSettings_RelativeDirIsAbsolutized(t *testing.T) {
	base := t.TempDir()
	t.Chdir(base)
	if err := writeConductorClaudeSettingsAt("cd", true); err != nil {
		t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
	}
	abs := filepath.Join(base, "cd")
	perms := loadConductorPerms(t, abs)
	c := canonRuleDir(abs)
	for _, want := range []string{"Edit(" + c + "/state.json)", "Edit(" + c + "/*.md)"} {
		if !permContains(perms.Allow, want) {
			t.Errorf("allow is missing %q\nallow=%v", want, perms.Allow)
		}
	}
	if !permContains(perms.Deny, "Edit("+c+"/*.sh)") {
		t.Errorf("deny is missing the absolute *.sh rule\ndeny=%v", perms.Deny)
	}
	for _, list := range [][]string{perms.Allow, perms.Deny} {
		for _, e := range list {
			if strings.HasPrefix(e, "Edit(//cd/") || strings.HasPrefix(e, "Edit(///cd/") {
				t.Errorf("rule %q is built from the relative dir", e)
			}
		}
	}
}

// A conductor dir containing gitignore metacharacters gets no file allow
// rules (they could match more than its data files). Its deny rules are kept,
// with '?' in place of each metacharacter: '?' matches any one character, so
// the deny still covers the literal dir (and at most a few siblings, which is
// safe for a deny). Backslash escapes are not used: Claude Code un-escapes
// "\\" itself and its matcher ignores "\?", so an escaped deny was dead.
//
// The want segments are the exact strings proven against Claude Code's own
// rule validator, parser and bundled matcher (PR #3608 harness): each deny
// matches <dir>/x.sh and <dir>/.claude/settings.json.
func TestConductorClaudeSettings_GlobMetacharDir(t *testing.T) {
	base := t.TempDir() // test name has no metacharacters, so neither has base
	cases := []struct{ name, seg string }{
		{"a*b", "a?b"},
		{"a**b", "a??b"},
		{"a:*b", "a:?b"},
		{"a?b", "a?b"},
		{"a[x]b", "a?x?b"},
		{"x]y", "x?y"},
		{"a!b", "a?b"},
		{"!a", "?a"},
		{`a\b`, "a?b"},
		{`ab\`, "ab?"},
		{`a\(b`, "a??b"},
		{"#a", "?a"},
		{"a(b", "a?b"},
		{"a)b", "a?b"},
		{"a(b)c", "a?b?c"},
		{"a()b", "a??b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(base, tc.name)
			if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
				t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
			}
			perms := loadConductorPerms(t, dir)
			for _, e := range perms.Allow {
				if !strings.HasPrefix(e, "Bash(") {
					t.Errorf("metacharacter dir %q got a file allow rule %q", dir, e)
				}
			}
			p := canonRuleDir(base) + "/" + tc.seg
			want := []string{
				"Edit(" + p + "/.claude/**)",
				"Edit(" + p + "/.mcp.json)",
				"Edit(" + p + "/.envrc)",
				"Edit(" + p + "/*.sh)",
			}
			got := append([]string(nil), perms.Deny...)
			sort.Strings(got)
			sort.Strings(want)
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("deny rules:\ngot  %q\nwant %q", perms.Deny, want)
			}
			for _, rule := range perms.Deny {
				for _, file := range []string{"x.sh", ".claude/settings.json", ".mcp.json", ".envrc"} {
					target := filepath.Join(dir, file)
					if strings.HasSuffix(rule, "/*.sh)") != (file == "x.sh") ||
						strings.HasSuffix(rule, "/.claude/**)") != strings.HasPrefix(file, ".claude/") ||
						strings.HasSuffix(rule, "/.mcp.json)") != (file == ".mcp.json") ||
						strings.HasSuffix(rule, "/.envrc)") != (file == ".envrc") {
						continue
					}
					if !denyRuleMatches(t, rule, target) {
						t.Errorf("deny %q does not match the literal %q: a dead deny is a hole", rule, target)
					}
				}
			}
		})
	}
}

// denyRuleMatches models how Claude Code applies an Edit(//abs) rule, for the
// subset of gitignore syntax the conductor deny rules may use. It first
// rejects anything outside that subset, so the model cannot be fooled:
//   - parse: content between the first "(" and the last ")"; Claude Code
//     then un-escapes \( \) and \\ (bundle 2.1.100, l$/zU5);
//   - validate: balanced parens, and a '*' only at a path boundary ("/*.sh"
//     or a trailing "/**"), else Claude Code drops the rule as invalid;
//   - match: "//x" anchors at "/", a trailing "/**" means "anything below",
//     '*' is [^/]*, '?' is [^/], everything else is literal.
func denyRuleMatches(t *testing.T, rule, file string) bool {
	t.Helper()
	if strings.Count(rule, "(") != strings.Count(rule, ")") {
		t.Errorf("rule %q has unbalanced parens; Claude Code rejects it", rule)
		return false
	}
	if !strings.HasPrefix(rule, "Edit(") || !strings.HasSuffix(rule, ")") {
		t.Fatalf("rule %q is not an Edit(...) rule", rule)
	}
	content := strings.TrimSuffix(strings.TrimPrefix(rule, "Edit("), ")")
	content = strings.NewReplacer(`\(`, "(", `\)`, ")", `\\`, `\`).Replace(content)
	if !strings.HasPrefix(content, "//") {
		t.Errorf("rule %q is not in the //abs form", rule)
		return false
	}
	body := strings.TrimPrefix(content, "/")
	recursive := strings.HasSuffix(body, "/**")
	body = strings.TrimSuffix(body, "/**")
	dirPart, last := body[:strings.LastIndex(body, "/")], body[strings.LastIndex(body, "/")+1:]
	if strings.ContainsAny(dirPart, `\*[]!()`) || strings.ContainsAny(last, `\[]!()`) ||
		(strings.Contains(last, "*") && last != "*.sh") {
		t.Errorf("rule %q uses syntax outside the proven subset", rule)
		return false
	}
	var re strings.Builder
	re.WriteString("(?s)^")
	for _, r := range body {
		switch r {
		case '?':
			re.WriteString("[^/]")
		case '*':
			re.WriteString("[^/]*")
		default:
			re.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	if recursive {
		re.WriteString("/.+")
	}
	re.WriteString("$")
	return regexp.MustCompile(re.String()).MatchString(filepath.ToSlash(file))
}

// Before #3602 setup built rules as "//" + the configured dir, unresolved. A
// relative [conductor].dir gave Edit(//rel/...) rules anchored at the
// filesystem root. Setup now strips those too, so only the absolute rules
// remain.
func TestConductorClaudeSettings_UpgradeStripsRelativeDirLegacyRules(t *testing.T) {
	base := t.TempDir()
	t.Chdir(base)
	abs := filepath.Join(base, "cd")
	if err := os.MkdirAll(filepath.Join(abs, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	var oldAllow, oldDeny []string
	for _, tool := range []string{"Write", "Edit"} {
		oldAllow = append(oldAllow, tool+"(//cd/*.md)", tool+"(//cd/state.json)", tool+"(//cd/task-log.md)")
		oldDeny = append(oldDeny, tool+"(//cd/.claude/**)", tool+"(//cd/.mcp.json)", tool+"(//cd/.envrc)", tool+"(//cd/*.sh)")
	}
	seed, _ := json.Marshal(map[string]any{"permissions": map[string]any{"allow": oldAllow, "deny": oldDeny}})
	if err := os.WriteFile(filepath.Join(abs, ".claude", "settings.json"), seed, 0o644); err != nil {
		t.Fatal(err)
	}
	userRules := []string{"Bash(ls *)", "Edit(//srv/other/*.md)"}
	seedAllow := append(append([]string(nil), oldAllow...), userRules...)
	seed, _ = json.Marshal(map[string]any{"permissions": map[string]any{"allow": seedAllow, "deny": oldDeny}})
	if err := os.WriteFile(filepath.Join(abs, ".claude", "settings.json"), seed, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeConductorClaudeSettingsAt("cd", true); err != nil {
		t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
	}
	settingsPath := filepath.Join(abs, ".claude", "settings.json")
	first, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeConductorClaudeSettingsAt("cd", true); err != nil {
		t.Fatalf("second writeConductorClaudeSettingsAt: %v", err)
	}
	second, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Errorf("upgrade from a relative dir is not idempotent:\nfirst  %s\nsecond %s", first, second)
	}
	perms := loadConductorPerms(t, abs)
	for _, u := range userRules {
		if !permContains(perms.Allow, u) {
			t.Errorf("user rule %q was removed by the upgrade: allow=%v", u, perms.Allow)
		}
	}
	for _, list := range [][]string{perms.Allow, perms.Deny} {
		for _, e := range list {
			if strings.Contains(e, "(//cd/") {
				t.Errorf("legacy relative-dir rule %q survived the upgrade", e)
			}
		}
	}
	c := canonRuleDir(abs)
	if !permContains(perms.Allow, "Edit("+c+"/state.json)") || !permContains(perms.Deny, "Edit("+c+"/*.sh)") {
		t.Errorf("absolute rules missing\nallow=%v\ndeny=%v", perms.Allow, perms.Deny)
	}
}

// Claude Code NFC-normalizes the file path before matching, but not the rule.
// A conductor dir spelled with a combining mark (e + U+0301, A + U+030A) would
// get rules that match nothing, so the deny side would be dead. Rules are
// built from the NFC form of the dir, and the non-NFC forms earlier setups
// wrote are stripped on upgrade.
func TestConductorClaudeSettings_NonNFCDirGetsNFCRules(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"e\u0301", "A\u030A/cd"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(base, name)
			if norm.NFC.IsNormalString(dir) {
				t.Fatalf("test dir %q is already NFC", dir)
			}
			nfcDir := norm.NFC.String(dir)
			if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o755); err != nil {
				t.Fatal(err)
			}
			// Seed every non-NFC form earlier setups could have written (the
			// ///abs Write and Edit rules, and the //abs Edit rules of earlier
			// heads of #3608), plus user rules that must survive.
			var oldAllow, oldDeny []string
			add := func(tool, p string) {
				oldAllow = append(oldAllow, tool+"("+p+"/*.md)", tool+"("+p+"/state.json)", tool+"("+p+"/task-log.md)")
				oldDeny = append(oldDeny, tool+"("+p+"/.claude/**)", tool+"("+p+"/.mcp.json)", tool+"("+p+"/.envrc)", tool+"("+p+"/*.sh)")
			}
			add("Write", legacyRuleDir(dir))
			add("Edit", legacyRuleDir(dir))
			add("Edit", canonRuleDir(dir))
			userAllow := "Edit(//srv/other/*.md)"
			userDeny := "Read(//etc/hosts)"
			seed, _ := json.Marshal(map[string]any{"permissions": map[string]any{
				"allow": append(oldAllow, userAllow), "deny": append(oldDeny, userDeny)}})
			settingsPath := filepath.Join(dir, ".claude", "settings.json")
			if err := os.WriteFile(settingsPath, seed, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
				t.Fatalf("writeConductorClaudeSettingsAt: %v", err)
			}
			first, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatal(err)
			}
			perms := loadConductorPerms(t, dir)
			for _, list := range [][]string{perms.Allow, perms.Deny, perms.Ask} {
				for _, e := range list {
					if !norm.NFC.IsNormalString(e) {
						t.Errorf("rule %q is not NFC; Claude Code matches it against the NFC path, so it is dead", e)
					}
				}
			}
			if !permContains(perms.Allow, userAllow) || !permContains(perms.Deny, userDeny) {
				t.Errorf("user rules removed: allow=%v deny=%v", perms.Allow, perms.Deny)
			}
			c := canonRuleDir(nfcDir)
			wantAllow := []string{"Edit(" + c + "/*.md)", "Edit(" + c + "/state.json)", "Edit(" + c + "/task-log.md)", userAllow}
			wantDeny := []string{"Edit(" + c + "/.claude/**)", "Edit(" + c + "/.mcp.json)", "Edit(" + c + "/.envrc)", "Edit(" + c + "/*.sh)", userDeny}
			var gotAllow []string
			for _, e := range perms.Allow {
				if !strings.HasPrefix(e, "Bash(") {
					gotAllow = append(gotAllow, e)
				}
			}
			for _, pair := range [][2][]string{{gotAllow, wantAllow}, {perms.Deny, wantDeny}} {
				got, want := append([]string(nil), pair[0]...), append([]string(nil), pair[1]...)
				sort.Strings(got)
				sort.Strings(want)
				if strings.Join(got, "\n") != strings.Join(want, "\n") {
					t.Errorf("file rules:\ngot  %q\nwant %q", got, want)
				}
			}
			// Claude Code normalizes the path it checks to NFC; every deny must
			// match that path.
			for _, rule := range perms.Deny {
				if rule == userDeny {
					continue
				}
				file := map[bool]string{true: ".claude/settings.json", false: "x.sh"}[strings.HasSuffix(rule, "/.claude/**)")]
				switch {
				case strings.HasSuffix(rule, "/.mcp.json)"):
					file = ".mcp.json"
				case strings.HasSuffix(rule, "/.envrc)"):
					file = ".envrc"
				}
				target := norm.NFC.String(filepath.Join(dir, file))
				if !denyRuleMatches(t, rule, target) {
					t.Errorf("deny %q does not match the NFC path %q: a dead deny is a hole", rule, target)
				}
			}
			if err := writeConductorClaudeSettingsAt(dir, true); err != nil {
				t.Fatalf("second writeConductorClaudeSettingsAt: %v", err)
			}
			second, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(first) != string(second) {
				t.Errorf("not idempotent:\nfirst  %s\nsecond %s", first, second)
			}
		})
	}
}
