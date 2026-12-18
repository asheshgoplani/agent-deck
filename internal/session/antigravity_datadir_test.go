package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

func setupAntigravityDataDirEnv(t *testing.T, tomlConfig string) (home, workDir string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENT_DECK_HOME", "")
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	t.Setenv("AGENTDECK_ACCOUNT", "")

	workDir = filepath.Join(home, "project")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if tomlConfig != "" {
		cfgDir := filepath.Join(home, ".config", "agent-deck")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(tomlConfig), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)

	prev := statedb.GetGlobal()
	statedb.SetGlobal(nil)
	t.Cleanup(func() { statedb.SetGlobal(prev) })
	return home, workDir
}

// Exercise the launch and disk paths together using APIs available on main.
func checkAntigravityDataDir(t *testing.T, inst *Instance, dir string) {
	t.Helper()
	id := "conv-" + filepath.Base(dir)
	writeAntigravityMetadata(t, dir, map[string]any{
		id: antigravityTestConversationEntry(id, inst.ProjectPath, time.Now(), false),
	})
	if cmd := inst.buildAntigravityLaunchCommand("agy"); !strings.Contains(cmd, "export ANTIGRAVITY_DATA_DIR="+shellescape.Quote(dir)+";") {
		t.Errorf("missing data_dir %q in %q", dir, cmd)
	}
	if !inst.antigravityKnownConversations()[id] {
		t.Errorf("fork snapshot did not read %q", dir)
	}
}

func TestAntigravityDataDirPrecedence(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[antigravity]
data_dir = "~/global-agy"

[profiles.work.antigravity]
data_dir = "~/profile-work-agy"

[profiles.agy2.antigravity]
data_dir = "~/account-agy2"
`)

	// Default profile with global override.
	inst := NewInstance("agy-global", workDir)
	inst.Tool = "antigravity"
	checkAntigravityDataDir(t, inst, filepath.Join(home, "global-agy"))

	// Active profile override beats global.
	t.Setenv("AGENTDECK_PROFILE", "work")
	checkAntigravityDataDir(t, inst, filepath.Join(home, "profile-work-agy"))

	// Process ANTIGRAVITY_DATA_DIR beats active profile and global.
	envDir := filepath.Join(home, "env-agy")
	t.Setenv("ANTIGRAVITY_DATA_DIR", envDir)
	checkAntigravityDataDir(t, inst, envDir)

	// Per-session Account slot beats ANTIGRAVITY_DATA_DIR, profile, and global.
	inst.Account = "agy2"
	checkAntigravityDataDir(t, inst, filepath.Join(home, "account-agy2"))
}

func TestAntigravityRelativeDataDirMatchesLaunch(t *testing.T) {
	home, project := setupAntigravityDataDirEnv(t, "")
	t.Chdir(home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "relative-agy")
	inst := NewInstanceWithTool("relative", project, "antigravity")
	checkAntigravityDataDir(t, inst, filepath.Join(home, "relative-agy"))
}

func TestValidateAccountSlotAntigravity(t *testing.T) {
	setupAntigravityDataDirEnv(t, `
[tools.agclaude]
command = "claude"
compatible_with = "antigravity"

[profiles.empty]
[profiles.claude-work.claude]
config_dir = "~/.claude-work"
[profiles.agy2.antigravity]
data_dir = "~/.gemini2/antigravity-cli"
`)

	if err := ValidateAccountSlot("agy2", "antigravity"); err != nil {
		t.Fatalf("expected configured antigravity account to validate, got: %v", err)
	}
	if err := ValidateAccountSlot("empty", "antigravity"); err == nil || !strings.Contains(err.Error(), "Antigravity data_dir") {
		t.Fatalf("expected Antigravity data_dir error for empty slot, got: %v", err)
	}
	// Dual Claude+Antigravity custom tools (e.g. command="claude",
	// compatible_with="antigravity") must keep validating against their Claude
	// slot without requiring an Antigravity data_dir.
	if err := ValidateAccountSlot("claude-work", "agclaude"); err != nil {
		t.Fatalf("dual Claude+Antigravity tool should not require Antigravity data_dir, got: %v", err)
	}
}

func TestAntigravityAccountDataDirBindsIndependentlyInSharedWorkspace(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.agy2.antigravity]
data_dir = "~/.gemini2/antigravity-cli"
`)

	defaultDir := filepath.Join(home, ".gemini", "antigravity-cli")
	secondDir := filepath.Join(home, ".gemini2", "antigravity-cli")
	now := time.Now()
	writeAntigravityMetadata(t, defaultDir, map[string]any{
		"conv-account-a": antigravityTestConversationEntry("conv-account-a", workDir, now, false),
	})
	writeAntigravityMetadata(t, secondDir, map[string]any{
		"conv-account-b": antigravityTestConversationEntry("conv-account-b", workDir, now, false),
	})

	st := newAntigravityProfileStorage(t, "default")
	statedb.SetGlobal(st.GetDB())

	sessA := NewInstance("proj-agyA", workDir)
	sessA.Tool, sessA.Command = "antigravity", "agy"
	sessA.AntigravityStartedAt = now.Add(-time.Minute).UnixMilli()

	sessB := NewInstance("proj-agyB", workDir)
	sessB.Tool, sessB.Command = "antigravity", "agy"
	sessB.Account = "agy2"
	sessB.Wrapper = "/usr/local/bin/agy2 --agent-deck-command {command}"
	sessB.AntigravityStartedAt = now.Add(-time.Minute).UnixMilli()

	if err := st.SaveWithGroups([]*Instance{sessA, sessB}, NewGroupTreeWithGroups([]*Instance{sessA, sessB}, nil)); err != nil {
		t.Fatalf("save sessions: %v", err)
	}

	// Both sessions share workDir, but point at distinct data_dirs: neither
	// should treat the other as an ambiguous sibling, and each must bind its
	// own account's conversation.
	sessA.antigravitySpawnKnownIDs = map[string]bool{} // spawned by this process (#3622)
	sessA.persistAntigravitySpawnKnown(sessA.antigravitySpawnKnownIDs)
	gotA := sessA.WaitForAntigravitySession(AntigravityConfirmWait)
	if gotA != "conv-account-a" {
		t.Fatalf("sessA bound %q, want %q", gotA, "conv-account-a")
	}
	sessB.antigravitySpawnKnownIDs = map[string]bool{} // spawned by this process (#3622)
	sessB.persistAntigravitySpawnKnown(sessB.antigravitySpawnKnownIDs)
	gotB := sessB.WaitForAntigravitySession(AntigravityConfirmWait)
	if gotB != "conv-account-b" {
		t.Fatalf("sessB bound %q, want %q", gotB, "conv-account-b")
	}
}

func TestAntigravitySameCustomDataDirSiblingsStayAmbiguous(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.agy2.antigravity]
data_dir = "~/.gemini2/antigravity-cli"
`)

	secondDir := filepath.Join(home, ".gemini2", "antigravity-cli")
	now := time.Now()
	writeAntigravityMetadata(t, secondDir, map[string]any{
		"conv-shared-b": antigravityTestConversationEntry("conv-shared-b", workDir, now, false),
	})

	st := newAntigravityProfileStorage(t, "default")
	statedb.SetGlobal(st.GetDB())

	b1 := NewInstance("proj-agyB-1", workDir)
	b1.Tool, b1.Command, b1.Account = "antigravity", "agy", "agy2"
	b1.AntigravityStartedAt = now.Add(-time.Minute).UnixMilli()

	b2 := NewInstance("proj-agyB-2", workDir)
	b2.Tool, b2.Command, b2.Account = "antigravity", "agy", "agy2"
	b2.AntigravityStartedAt = now.Add(-time.Minute).UnixMilli()

	if err := st.SaveWithGroups([]*Instance{b1, b2}, NewGroupTreeWithGroups([]*Instance{b1, b2}, nil)); err != nil {
		t.Fatalf("save sessions: %v", err)
	}

	if got := b1.WaitForAntigravitySession(AntigravityConfirmWait); got != "" {
		t.Fatalf("unbound sibling sharing custom data_dir bound %q, want empty", got)
	}
}

func TestAntigravityCanForkAndForkInheritsAccountDataDir(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.agy2.antigravity]
data_dir = "~/.gemini2/antigravity-cli"
`)

	secondDir := filepath.Join(home, ".gemini2", "antigravity-cli")
	convDir := filepath.Join(secondDir, "conversations")
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "conv-b-1.db"), []byte("sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}

	parent := NewInstance("proj-agyB", workDir)
	parent.Tool = "antigravity"
	parent.Command = "agy"
	parent.Account = "agy2"
	parent.Wrapper = "/usr/local/bin/agy2 --agent-deck-command {command}"
	parent.AntigravitySessionID = "conv-b-1"
	// Older than the 5-minute freshness shortcut so CanForkAntigravity must
	// check disk inside the account's custom data_dir.
	parent.AntigravityDetectedAt = time.Now().Add(-10 * time.Minute)

	if !parent.CanForkAntigravity() {
		t.Fatal("CanForkAntigravity() = false, want true when conversation db exists in account data_dir")
	}

	forked, _, err := parent.CreateForkedAntigravityInstanceWithOptions("proj-agyB-fork", "", nil)
	if err != nil {
		t.Fatalf("CreateForkedAntigravityInstanceWithOptions: %v", err)
	}
	if forked.Account != "agy2" {
		t.Fatalf("forked.Account = %q, want %q", forked.Account, "agy2")
	}
	checkAntigravityDataDir(t, forked, secondDir)
}

func TestAntigravityLaunchCommandExportsExplicitDataDir(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.work.antigravity]
data_dir = "~/profile-work-agy"

[profiles.agy2.antigravity]
data_dir = "~/.gemini2/antigravity-cli"
`)

	defaultSess := NewInstance("proj-agyA", workDir)
	defaultSess.Tool = "antigravity"
	if cmd := defaultSess.buildAntigravityLaunchCommand("agy"); strings.Contains(cmd, "ANTIGRAVITY_DATA_DIR=") {
		t.Fatalf("default session unexpectedly exported ANTIGRAVITY_DATA_DIR: %s", cmd)
	}

	acctSess := NewInstance("proj-agyB", workDir)
	acctSess.Tool = "antigravity"
	acctSess.Account = "agy2"
	wantExport := "export ANTIGRAVITY_DATA_DIR=" + shellescape.Quote(filepath.Join(home, ".gemini2", "antigravity-cli")) + ";"
	if cmd := acctSess.buildAntigravityLaunchCommand("agy"); !strings.Contains(cmd, wantExport) {
		t.Fatalf("account session launch command missing %q: %s", wantExport, cmd)
	}

	// Process ANTIGRAVITY_DATA_DIR beats active profile config for both launch
	// export and disk discovery so the two cannot disagree.
	envDir := filepath.Join(home, "env-override-agy")
	t.Setenv("AGENTDECK_PROFILE", "work")
	t.Setenv("ANTIGRAVITY_DATA_DIR", envDir)
	profileSess := NewInstance("proj-work", workDir)
	profileSess.Tool = "antigravity"
	wantEnvExport := "export ANTIGRAVITY_DATA_DIR=" + shellescape.Quote(envDir) + ";"
	if cmd := profileSess.buildAntigravityLaunchCommand("agy"); !strings.Contains(cmd, wantEnvExport) {
		t.Fatalf("launch command disagreed with ANTIGRAVITY_DATA_DIR env: got %s, want %q", cmd, wantEnvExport)
	}
	checkAntigravityDataDir(t, profileSess, envDir)
}

func TestAntigravityCrossProfileDistinctDataDirsBindIndependently(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.profile-b.antigravity]
data_dir = "~/.gemini2/antigravity-cli"
`)

	defaultDir := filepath.Join(home, ".gemini", "antigravity-cli")
	secondDir := filepath.Join(home, ".gemini2", "antigravity-cli")
	now := time.Now()
	writeAntigravityMetadata(t, defaultDir, map[string]any{
		"conv-prof-a": antigravityTestConversationEntry("conv-prof-a", workDir, now, false),
	})
	writeAntigravityMetadata(t, secondDir, map[string]any{
		"conv-prof-b": antigravityTestConversationEntry("conv-prof-b", workDir, now, false),
	})

	storageA := newAntigravityProfileStorage(t, "profile-a")
	a := saveAntigravityProfileSession(t, storageA, "agy-profile-a", workDir, "")
	storageB := newAntigravityProfileStorage(t, "profile-b")
	b := saveAntigravityProfileSession(t, storageB, "agy-profile-b", workDir, "")

	statedb.SetGlobal(storageA.GetDB())
	a.antigravitySpawnKnownIDs = map[string]bool{} // spawned by this process (#3622)
	a.persistAntigravitySpawnKnown(a.antigravitySpawnKnownIDs)
	if got := a.WaitForAntigravitySession(AntigravityConfirmWait); got != "conv-prof-a" {
		t.Fatalf("profile-a bound %q, want %q", got, "conv-prof-a")
	}
	statedb.SetGlobal(storageB.GetDB())
	b.antigravitySpawnKnownIDs = map[string]bool{} // spawned by this process (#3622)
	b.persistAntigravitySpawnKnown(b.antigravitySpawnKnownIDs)
	if got := b.WaitForAntigravitySession(AntigravityConfirmWait); got != "conv-prof-b" {
		t.Fatalf("profile-b bound %q, want %q", got, "conv-prof-b")
	}
}

func TestAntigravityNamedAccountFailsClosedWhenUnconfiguredOrCorruptConfig(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.claude-only.claude]
config_dir = "~/.claude-only"

[profiles.agy2.antigravity]
data_dir = "~/.gemini2/antigravity-cli"
`)

	defaultDir := filepath.Join(home, ".gemini", "antigravity-cli")
	now := time.Now()
	writeAntigravityMetadata(t, defaultDir, map[string]any{
		"conv-account-a": antigravityTestConversationEntry("conv-account-a", workDir, now, false),
	})
	envDir := filepath.Join(home, "env-agy")
	writeAntigravityMetadata(t, envDir, map[string]any{
		"conv-env": antigravityTestConversationEntry("conv-env", workDir, now, false),
	})
	t.Setenv("ANTIGRAVITY_DATA_DIR", envDir)

	// Named account slot with no [profiles.<account>.antigravity].data_dir must
	// fail closed rather than falling back to ANTIGRAVITY_DATA_DIR or ~/.gemini.
	inst := NewInstance("proj-bad-account", workDir)
	inst.Tool, inst.Command = "antigravity", "agy"
	inst.Account = "claude-only"
	inst.AntigravityStartedAt = now.Add(-time.Minute).UnixMilli()
	if got := inst.antigravityKnownConversations(); len(got) != 0 {
		t.Fatalf("unconfigured account conversations = %v, want empty (fail closed)", got)
	}
	if got := inst.SyncAntigravitySessionID(); got != "" {
		t.Fatalf("unconfigured account bound %q, want empty", got)
	}
	inst.AntigravitySessionID = "conv-account-a"
	inst.AntigravityDetectedAt = now.Add(-10 * time.Minute)
	if inst.CanForkAntigravity() {
		t.Fatal("CanForkAntigravity() = true for unconfigured account, want false")
	}

	// Corrupt config.toml must also fail closed for an otherwise valid named
	// account instead of crossing into ~/.gemini/antigravity-cli.
	cfgPath := filepath.Join(home, ".config", "agent-deck", "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[broken toml"), 0o600); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()

	acctInst := NewInstance("proj-agy2-corrupt", workDir)
	acctInst.Tool, acctInst.Command = "antigravity", "agy"
	acctInst.Account = "agy2"
	acctInst.AntigravityStartedAt = now.Add(-time.Minute).UnixMilli()
	if got := acctInst.antigravityKnownConversations(); len(got) != 0 {
		t.Fatalf("corrupt config named account conversations = %v, want empty (fail closed)", got)
	}
	if got := acctInst.SyncAntigravitySessionID(); got != "" {
		t.Fatalf("corrupt config named account bound %q, want empty", got)
	}
}

func TestAntigravityCrossProfileEnvFailsClosedForNonAntigravityAccount(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.claude-only.claude]
config_dir = "~/.claude-only"

[profiles.agy2.antigravity]
data_dir = "~/.gemini2/antigravity-cli"
`)

	sharedDir := filepath.Join(home, "shared-env-agy")
	now := time.Now()
	writeAntigravityMetadata(t, sharedDir, map[string]any{
		"conv-shared": antigravityTestConversationEntry("conv-shared", workDir, now, false),
	})
	t.Setenv("ANTIGRAVITY_DATA_DIR", sharedDir)

	storageA := newAntigravityProfileStorage(t, "profile-a")
	a := saveAntigravityProfileSession(t, storageA, "agy-profile-a", workDir, "")

	// Sibling in profile-b has a non-empty Account, but that account has no
	// [profiles.<account>.antigravity].data_dir, so we cannot rule out that
	// profile-b's daemon also inherits ANTIGRAVITY_DATA_DIR. Must fail closed.
	storageB := newAntigravityProfileStorage(t, "profile-b")
	b := NewInstance("agy-profile-b-claude-slot", workDir)
	b.Tool, b.Command, b.Account = "antigravity", "agy", "claude-only"
	b.AntigravityStartedAt = now.Add(-time.Minute).UnixMilli()
	if err := storageB.SaveWithGroups([]*Instance{b}, NewGroupTreeWithGroups([]*Instance{b}, nil)); err != nil {
		t.Fatalf("save profile-b session: %v", err)
	}

	statedb.SetGlobal(storageA.GetDB())
	if !a.antigravityUnboundSiblingSharesWorkspace() {
		t.Fatal("expected fail-closed ambiguity when cross-profile sibling has non-Antigravity account under ANTIGRAVITY_DATA_DIR")
	}

	// Once profile-b's sibling binds an explicit Antigravity account data_dir
	// (which outranks env and points elsewhere), profile-a can prove they are
	// disjoint.
	b.Account = "agy2"
	if err := storageB.SaveWithGroups([]*Instance{b}, NewGroupTreeWithGroups([]*Instance{b}, nil)); err != nil {
		t.Fatalf("update profile-b session: %v", err)
	}
	a.mu.Lock()
	a.antigravityBlockedAt = nil
	a.mu.Unlock()
	if a.antigravityUnboundSiblingSharesWorkspace() {
		t.Fatal("expected disjoint caches when cross-profile sibling binds explicit Antigravity account data_dir")
	}
}

func TestAntigravityLaunchCommandProfileMatchesDataDir(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.default.antigravity]
data_dir = "~/default-agy"

[profiles.work.antigravity]
data_dir = "~/work-agy"
`)

	// Even when statedb.GetGlobal() points at default, explicit AGENTDECK_PROFILE
	// must win consistently for both AGENTDECK_PROFILE and ANTIGRAVITY_DATA_DIR.
	defaultStorage := newAntigravityProfileStorage(t, "default")
	statedb.SetGlobal(defaultStorage.GetDB())
	t.Setenv("AGENTDECK_PROFILE", "work")

	inst := NewInstance("proj-work-consistent", workDir)
	inst.Tool = "antigravity"
	cmd := inst.buildAntigravityLaunchCommand("agy")
	wantProfile := "export AGENTDECK_PROFILE=work;"
	wantDir := "export ANTIGRAVITY_DATA_DIR=" + shellescape.Quote(filepath.Join(home, "work-agy")) + ";"
	if !strings.Contains(cmd, wantProfile) {
		t.Fatalf("launch command missing %q: %s", wantProfile, cmd)
	}
	if !strings.Contains(cmd, wantDir) {
		t.Fatalf("launch command missing %q: %s", wantDir, cmd)
	}
}

func TestAntigravityInheritedAccountLaunchAndReload(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.parent.claude]
config_dir = "~/.claude-parent"
[antigravity]
data_dir = "~/agy-global"
`)
	t.Setenv("AGENTDECK_ACCOUNT", "parent")
	dataDir := filepath.Join(home, "agy-global")
	writeAntigravityMetadata(t, dataDir, map[string]any{
		"conv-inherited": antigravityTestConversationEntry("conv-inherited", workDir, time.Now(), false),
	})
	st := newAntigravityProfileStorage(t, "default")
	statedb.SetGlobal(st.GetDB())
	inst := saveAntigravityProfileSession(t, st, "child", workDir, "")
	typed := NewInstanceWithTool("typed", workDir, "antigravity")
	t.Setenv("AGENTDECK_ACCOUNT", "")
	loaded, err := st.Load()
	if err != nil || len(loaded) != 1 {
		t.Fatalf("reload: got %d sessions, %v", len(loaded), err)
	}
	for _, child := range []*Instance{inst, typed, loaded[0]} {
		if err := child.ValidateAccount(); err != nil {
			t.Errorf("%s: inherited slot blocked launch: %v", child.Title, err)
		}
		if cmd := child.buildAntigravityLaunchCommand("agy"); !strings.Contains(cmd, "export ANTIGRAVITY_DATA_DIR="+shellescape.Quote(dataDir)+";") {
			t.Errorf("%s: missing global data_dir export in %q", child.Title, cmd)
		}
		if !child.antigravityKnownConversations()["conv-inherited"] {
			t.Errorf("%s: fork snapshot did not read the launch directory", child.Title)
		}
	}
	inst.antigravitySpawnKnownIDs = map[string]bool{} // spawned by this process (#3622)
	inst.persistAntigravitySpawnKnown(inst.antigravitySpawnKnownIDs)
	if got := inst.WaitForAntigravitySession(AntigravityConfirmWait); got != "conv-inherited" {
		t.Fatalf("bound %q, want conv-inherited", got)
	}
}

func TestAntigravityLegacyAndNamedAccountReload(t *testing.T) {
	home, workDir := setupAntigravityDataDirEnv(t, `
[profiles.work.claude]
config_dir = "~/.claude-work"
[profiles.work.antigravity]
data_dir = "~/agy-work"
`)
	inst := NewInstanceWithTool("named", workDir, "antigravity")
	inst.Account = "work"
	row, err := instanceToRow(inst)
	if err != nil {
		t.Fatal(err)
	}
	// Removing data_dir from a dual-purpose slot must not turn a named
	// Antigravity session into one using the default account.
	path := filepath.Join(home, ".config", "agent-deck", "config.toml")
	if err := os.WriteFile(path, []byte("[profiles.work.claude]\nconfig_dir = '~/.claude-work'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	named := instanceDataFromRow(row)
	if err := ValidateAccountSlot(named.Account, named.Tool); err == nil {
		t.Error("named slot accepted after removing its data_dir")
	}
	// Earlier versions persisted AGENTDECK_ACCOUNT before data_dir existed.
	legacy := instanceDataFromRow(&statedb.InstanceRow{Tool: "antigravity", Account: "work"})
	if legacy.Account != "" {
		t.Errorf("legacy session retained unrelated account %q", legacy.Account)
	}
	t.Setenv("AGENTDECK_ACCOUNT", "work")
	if err := os.WriteFile(path, []byte("[broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	if err := NewInstanceWithTool("broken", workDir, "antigravity").ValidateAccount(); err == nil {
		t.Error("corrupt config must not be mistaken for an unrelated slot")
	}
}

func TestAntigravityParsedCachesKeepMultiplePathsAndEvict(t *testing.T) {
	// Both readers accept {}. A malformed file with the same size and mtime
	// lets us distinguish a cache hit from a fresh read without mutating maps.
	read := func(path string) bool {
		_, _, metadataOK := readAntigravityMetadata(path)
		_, lastOK := readAntigravityLastConversations(path)
		if metadataOK != lastOK {
			t.Fatalf("cache results disagree for %s", path)
		}
		return metadataOK
	}
	newPath := func() string {
		path := filepath.Join(t.TempDir(), "cache.json")
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !read(path) {
			t.Fatal("reading valid cache failed")
		}
		return path
	}
	a, b := newPath(), newPath()
	// Warm both again in case adding b crossed the eviction boundary.
	if !read(a) || !read(b) {
		t.Fatal("warming cache failed")
	}
	info, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, []byte("!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(a, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if !read(a) {
		t.Fatal("reading a second account evicted the first")
	}
	for range 32 {
		newPath()
	}
	if read(a) {
		t.Fatal("cached entry survived 32 more distinct paths")
	}
}
