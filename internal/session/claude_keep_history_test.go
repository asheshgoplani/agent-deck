package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// keepHistoryHome isolates HOME and writes config.toml with the given body.
func keepHistoryHome(t *testing.T, toml string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENT_DECK_HOME", "")
	t.Setenv("AGENT_DECK_PROFILE", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	cfgDir := filepath.Join(home, ".agent-deck")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	return home
}

func khReadSettings(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func khWriteSettings(t *testing.T, dir, body string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), perm); err != nil {
		t.Fatal(err)
	}
}

func TestKeepHistory_NewDirGets36500(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "acct")
	changed, err := ensureClaudeKeepsHistory(dir)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	got := khReadSettings(t, dir)
	if !strings.Contains(got, `"cleanupPeriodDays": 36500`) || !strings.HasSuffix(got, "\n") {
		t.Fatalf("bad settings: %q", got)
	}
	info, _ := os.Stat(filepath.Join(dir, "settings.json"))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("perm = %v, want 0600", info.Mode().Perm())
	}
}

func TestKeepHistory_ExistingDirKeepsItsPerms(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureClaudeKeepsHistory(dir); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(dir)
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("dir perm changed to %v", info.Mode().Perm())
	}
}

func TestKeepHistory_RaisesLowerValue(t *testing.T) {
	dir := t.TempDir()
	khWriteSettings(t, dir, `{"cleanupPeriodDays": 30}`+"\n", 0o644)
	changed, err := ensureClaudeKeepsHistory(dir)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if !strings.Contains(khReadSettings(t, dir), `"cleanupPeriodDays": 36500`) {
		t.Fatalf("not raised: %s", khReadSettings(t, dir))
	}
	// The rewrite narrows a world-readable settings.json to 0600 (qa3: user
	// config files are never left wider than 0600).
	info, _ := os.Stat(filepath.Join(dir, "settings.json"))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("existing 0644 file rewritten with mode %v, want 0600", info.Mode().Perm())
	}
}

func TestKeepHistory_LargerValueUntouched(t *testing.T) {
	dir := t.TempDir()
	body := `{"cleanupPeriodDays":50000}`
	khWriteSettings(t, dir, body, 0o600)
	changed, err := ensureClaudeKeepsHistory(dir)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if khReadSettings(t, dir) != body {
		t.Fatalf("file rewritten: %q", khReadSettings(t, dir))
	}
}

func TestKeepHistory_OtherKeysPreservedInOrder(t *testing.T) {
	dir := t.TempDir()
	khWriteSettings(t, dir, `{"zeta":{"a":[1,2]},"model":"opus","alpha":true}`, 0o600)
	if _, err := ensureClaudeKeepsHistory(dir); err != nil {
		t.Fatal(err)
	}
	got := khReadSettings(t, dir)
	iz, im, ia, ic := strings.Index(got, `"zeta"`), strings.Index(got, `"model"`), strings.Index(got, `"alpha"`), strings.Index(got, "cleanupPeriodDays")
	if iz < 0 || !(iz < im && im < ia && ia < ic) {
		t.Fatalf("keys lost or reordered: %s", got)
	}
	if !strings.Contains(got, `"opus"`) || !strings.Contains(got, "true") {
		t.Fatalf("values lost: %s", got)
	}
}

func TestKeepHistory_MalformedJSONLeftUntouched(t *testing.T) {
	dir := t.TempDir()
	body := `{"model": "opus",`
	khWriteSettings(t, dir, body, 0o600)
	changed, err := ensureClaudeKeepsHistory(dir)
	if err == nil || changed {
		t.Fatalf("want error and no change, got changed=%v err=%v", changed, err)
	}
	if khReadSettings(t, dir) != body {
		t.Fatalf("malformed file clobbered: %q", khReadSettings(t, dir))
	}
}

func TestKeepHistory_NonNumericLeftUntouched(t *testing.T) {
	dir := t.TempDir()
	body := `{"cleanupPeriodDays":"thirty"}`
	khWriteSettings(t, dir, body, 0o600)
	if changed, err := ensureClaudeKeepsHistory(dir); err == nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if khReadSettings(t, dir) != body {
		t.Fatal("file was modified")
	}
}

func TestKeepHistory_IdempotentNoRewrite(t *testing.T) {
	dir := t.TempDir()
	if _, err := ensureClaudeKeepsHistory(dir); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "settings.json")
	before, _ := os.Stat(p)
	changed, err := ensureClaudeKeepsHistory(dir)
	after, _ := os.Stat(p)
	if err != nil || changed || !os.SameFile(before, after) {
		t.Fatalf("second call rewrote: changed=%v err=%v", changed, err)
	}
}

func TestKeepHistory_DefaultOffWritesNothing(t *testing.T) {
	keepHistoryHome(t, "")
	dir := filepath.Join(t.TempDir(), "acct")
	EnsureClaudeKeepsHistory(dir)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("default-off created %s (err=%v)", dir, err)
	}
	existing := t.TempDir()
	khWriteSettings(t, existing, `{"cleanupPeriodDays":30}`, 0o600)
	EnsureClaudeKeepsHistory(existing)
	if khReadSettings(t, existing) != `{"cleanupPeriodDays":30}` {
		t.Fatal("default-off modified settings.json")
	}
}

func TestKeepHistory_ExplicitFalseWritesNothing(t *testing.T) {
	keepHistoryHome(t, "[claude]\nkeep_history = false\n")
	dir := filepath.Join(t.TempDir(), "acct")
	EnsureClaudeKeepsHistory(dir)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("keep_history=false wrote")
	}
}

func TestKeepHistory_OptInSets36500(t *testing.T) {
	keepHistoryHome(t, "[claude]\nkeep_history = true\n")
	dir := filepath.Join(t.TempDir(), "acct")
	EnsureClaudeKeepsHistory(dir)
	if !strings.Contains(khReadSettings(t, dir), `"cleanupPeriodDays": 36500`) {
		t.Fatalf("opt-in did not set 36500: %s", khReadSettings(t, dir))
	}
}

func spawnKeepHistoryInstance(t *testing.T, tomlBody string) (*Instance, string) {
	t.Helper()
	acct := filepath.Join(t.TempDir(), "claude-acct")
	if err := os.MkdirAll(acct, 0o700); err != nil {
		t.Fatal(err)
	}
	keepHistoryHome(t, "[claude]\nconfig_dir = \""+acct+"\"\n"+tomlBody)
	return &Instance{ID: "keep-hist-1", Tool: "claude"}, acct
}

func TestKeepHistory_SpawnPrepOptIn(t *testing.T) {
	inst, acct := spawnKeepHistoryInstance(t, "keep_history = true\n")
	inst.prepareWorkerScratchConfigDirForSpawn()
	if !strings.Contains(khReadSettings(t, acct), `"cleanupPeriodDays": 36500`) {
		t.Fatalf("spawn prep did not set 36500 in %s", acct)
	}
}

func TestKeepHistory_SpawnPrepDefaultOff(t *testing.T) {
	inst, acct := spawnKeepHistoryInstance(t, "")
	inst.prepareWorkerScratchConfigDirForSpawn()
	if _, err := os.Stat(filepath.Join(acct, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("default-off spawn prep wrote settings.json (err=%v)", err)
	}
}

func TestKeepHistory_SpawnPrepSkipsNonClaude(t *testing.T) {
	inst, acct := spawnKeepHistoryInstance(t, "keep_history = true\n")
	inst.Tool = "shell"
	inst.prepareWorkerScratchConfigDirForSpawn()
	if _, err := os.Stat(filepath.Join(acct, "settings.json")); !os.IsNotExist(err) {
		t.Fatal("non-claude spawn wrote settings.json")
	}
}
