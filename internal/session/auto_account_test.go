package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/quota"
)

func TestAutoAccountForNewSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	isolateConfigHomeXDG(t)
	newAccountUsageTestHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	cfg := &UserConfig{Claude: ClaudeSettings{DefaultAccount: "auto"}, Profiles: map[string]ProfileSettings{
		"ai":   {Claude: ProfileClaudeSettings{ConfigDir: t.TempDir()}},
		"work": {Claude: ProfileClaudeSettings{ConfigDir: t.TempDir()}},
	}}
	for _, profile := range cfg.Profiles {
		if err := os.WriteFile(filepath.Join(profile.Claude.ConfigDir, credentialsFileName), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		if got := DefaultAccountForNewSession(cfg, "", nil); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	set := func(name string, h, d float64, reset *int64) {
		saveClaudeSnapshot(t, name, quota.Snapshot{UpdatedAt: time.Now().Unix(), Windows: []quota.Window{
			{Kind: quota.WindowFiveHour, UsedPercentage: h, ResetsAt: reset},
			{Kind: quota.WindowSevenDay, UsedPercentage: d},
		}})
	}
	check("")
	set("work", 12, 40, nil)
	set("ai", 55, 1, nil)
	check("work")
	set("work", 12, 100, nil)
	check("ai")
	set("ai", 100, 1, nil)
	check("")
	past := time.Now().Add(-time.Hour).Unix()
	set("work", 100, 35, &past)
	check("")
	cfg.Groups = map[string]GroupSettings{"ops": {Claude: GroupClaudeSettings{ConfigDir: t.TempDir()}}}
	if got := DefaultAccountForNewSession(cfg, "ops/app", nil); got != "" {
		t.Errorf("overrode group with %q", got)
	}
	cfg.Claude.DefaultAccount = "ai"
	check("ai")
}

func TestAutoAccountBlock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	isolateConfigHomeXDG(t)
	newAccountUsageTestHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	cfg := &UserConfig{Claude: ClaudeSettings{DefaultAccount: "auto"}, Profiles: map[string]ProfileSettings{
		"ai":   {Claude: ProfileClaudeSettings{ConfigDir: t.TempDir()}},
		"work": {Claude: ProfileClaudeSettings{ConfigDir: t.TempDir()}},
	}}
	for _, profile := range cfg.Profiles {
		if err := os.WriteFile(filepath.Join(profile.Claude.ConfigDir, credentialsFileName), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	real := cfg.GetProfileClaudeConfigDir("work")
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	cfg.Profiles["work"] = ProfileSettings{Claude: ProfileClaudeSettings{ConfigDir: alias}}
	cfg.Groups = map[string]GroupSettings{"ops": {Claude: GroupClaudeSettings{ConfigDir: real}}}
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	for name, pct := range map[string]float64{"ai": 25, "work": 10} {
		saveClaudeSnapshot(t, name, quota.Snapshot{UpdatedAt: time.Now().Unix(), Windows: []quota.Window{{Kind: quota.WindowFiveHour, UsedPercentage: pct}, {Kind: quota.WindowSevenDay, UsedPercentage: pct}}})
	}
	inst := &Instance{Tool: "claude", Status: StatusRunning, Account: "work", ClaudeSessionID: "id", usageLimitSessionID: "id", lastUsageLimitScanAt: time.Now(), usageLimitedCached: true, usageLimitVerdict: limitVerdict{Kind: SubstateAccountBlocked}}
	if got, _ := NewSessionAccountChoice(cfg, "", nil, []*Instance{inst}); got != "ai" {
		t.Errorf("blocked account selected: %q", got)
	}
	if inst.Account != "work" {
		t.Fatal("moved existing session")
	}
	inst.Account = ""
	inst.GroupPath = "ops"
	if got, _ := NewSessionAccountChoice(cfg, "", nil, []*Instance{inst}); got != "ai" {
		t.Errorf("blocked symlink slot via group selected: %q", got)
	}
	inst.Status = StatusStopped
	if got, _ := NewSessionAccountChoice(cfg, "", nil, []*Instance{inst}); got != "work" {
		t.Errorf("stopped session still blocks: %q", got)
	}
}

func TestAutoAccountKeychainOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	isolateConfigHomeXDG(t)
	newAccountUsageTestHome(t)
	dir := t.TempDir()
	cfg := &UserConfig{Profiles: map[string]ProfileSettings{
		"work":    {Claude: ProfileClaudeSettings{ConfigDir: dir}},
		"missing": {Claude: ProfileClaudeSettings{ConfigDir: filepath.Join(dir, "missing")}},
	}}
	now := time.Now().Truncate(time.Second)
	reset := now.Add(time.Hour)
	saveClaudeSnapshot(t, "missing", autoSnapshotAt(now, 0, 0, reset, reset))
	for _, tc := range []struct {
		name, platform string
		age            time.Duration
		incomplete     bool
		want           string
	}{
		{"fresh", "darwin", 0, false, "work"},
		{"boundary", "darwin", 30 * time.Minute, false, "work"},
		{"old", "darwin", 30*time.Minute + time.Second, false, ""},
		{"incomplete", "darwin", 0, true, ""},
		{"file required", "linux", 0, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := autoSnapshotAt(now.Add(-tc.age), 10, 20, reset, reset)
			if tc.incomplete {
				snapshot.Windows = snapshot.Windows[:1]
			}
			saveClaudeSnapshot(t, "work", snapshot)
			if got, _ := pickAutoAccountOn(cfg, nil, now, tc.platform); got != tc.want {
				t.Errorf("picked %q, want %q", got, tc.want)
			}
		})
	}
}
