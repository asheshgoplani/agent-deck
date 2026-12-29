package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/quota"
)

func autoLoginSetup(t *testing.T) (home string, cfg *UserConfig, dirs map[string]string) {
	skipIfLoginAssumed(t)
	home = t.TempDir()
	t.Setenv("HOME", home)
	isolateConfigHomeXDG(t)
	newAccountUsageTestHome(t)
	for _, k := range append([]string{"CLAUDE_CONFIG_DIR", "AGENTDECK_PROFILE"}, claudeAuthEnvSignals...) {
		t.Setenv(k, "")
	}
	dirs = map[string]string{"old": filepath.Join(home, "acct-old"), "work": filepath.Join(home, "acct-work")}
	cfg = &UserConfig{Claude: ClaudeSettings{DefaultAccount: "auto"}, Profiles: map[string]ProfileSettings{
		"old": {Claude: ProfileClaudeSettings{ConfigDir: dirs["old"]}}, "work": {Claude: ProfileClaudeSettings{ConfigDir: dirs["work"]}}}}
	_ = os.MkdirAll(dirs["work"], 0o755)
	if err := os.WriteFile(filepath.Join(dirs["work"], ".credentials.json"), []byte(`{"claudeAiOauth":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	return
}

func autoSnapshotAt(updated time.Time, h, d float64, hr, dr time.Time) quota.Snapshot {
	a, b := hr.Unix(), dr.Unix()
	return quota.Snapshot{UpdatedAt: updated.Unix(), Windows: []quota.Window{
		{Kind: quota.WindowFiveHour, UsedPercentage: h, ResetsAt: &a}, {Kind: quota.WindowSevenDay, UsedPercentage: d, ResetsAt: &b}}}
}

// old: last used 60 days ago; dir gone / logged out. work: logged in, 5% used.
func TestAutoAccountLoggedOutSlotWins(t *testing.T) {
	for _, mode := range []string{"dir-missing", "logged-out-dir"} {
		t.Run(mode, func(t *testing.T) {
			_, cfg, dirs := autoLoginSetup(t)
			if mode == "logged-out-dir" {
				_ = os.MkdirAll(dirs["old"], 0o755)
				_ = os.WriteFile(filepath.Join(dirs["old"], ".claude.json"), []byte(`{"hasCompletedOnboarding":true}`), 0o600)
			}
			now := time.Now()
			ago := now.Add(-60 * 24 * time.Hour)
			saveClaudeSnapshot(t, "old", autoSnapshotAt(ago, 99, 99, ago.Add(time.Hour), ago.Add(48*time.Hour)))
			saveClaudeSnapshot(t, "work", autoSnapshotAt(now, 5, 5, now.Add(time.Hour), now.Add(48*time.Hour)))
			got, note := NewSessionAccountChoice(cfg, "", nil, nil)
			t.Logf("picked %q (%s); positive login old=%v work=%v", got, note, claudeConfigDirHasPositiveLogin(dirs["old"]), claudeConfigDirHasPositiveLogin(dirs["work"]))
			if got != "work" {
				t.Errorf("auto picked the logged-out slot %q", got)
			}
		})
	}
}

// Fresh ~/.claude, one logged-in slot, no usage: what does each setting do?
func TestAutoAccountNoDataLosesLoginFallback(t *testing.T) {
	for _, def := range []string{"", "auto"} {
		t.Run("default="+def, func(t *testing.T) {
			home, cfg, _ := autoLoginSetup(t)
			_ = os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
			cfg.Claude.DefaultAccount = def
			got, err := ResolveNewSessionAccount(cfg, "claude", "projects", nil)
			t.Logf("got %q err %v", got, err)
			if got != "work" {
				t.Errorf("session would open on unlogged ~/.claude")
			}
		})
	}
}

func TestAutoAccountIncompleteOrStale(t *testing.T) {
	_, cfg, dirs := autoLoginSetup(t)
	if err := os.MkdirAll(dirs["old"], 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirs["old"], ".credentials.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	future := now.Add(time.Hour)
	saveClaudeSnapshot(t, "work", autoSnapshotAt(now, 40, 50, future, future))
	for name, s := range map[string]quota.Snapshot{
		"stale":   autoSnapshotAt(now.Add(-AccountUsageStaleAfter-time.Minute), 1, 1, future, future),
		"expired": autoSnapshotAt(now, 1, 1, now.Add(-time.Hour), future),
		"missing": {UpdatedAt: now.Unix(), Windows: []quota.Window{{Kind: quota.WindowFiveHour, UsedPercentage: 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			saveClaudeSnapshot(t, "old", s)
			if got, _ := NewSessionAccountChoice(cfg, "", nil, nil); got != "work" {
				t.Fatalf("picked %q", got)
			}
		})
	}
}

func TestAutoAccountFallbackSkipsUnavailable(t *testing.T) {
	for _, kind := range []string{"blocked", "exhausted", "blocked incomplete", "exhausted incomplete"} {
		t.Run(kind, func(t *testing.T) {
			_, cfg, _ := autoLoginSetup(t)
			now := time.Now()
			pct := 5.0
			if kind == "exhausted" || kind == "exhausted incomplete" {
				pct = 100
			}
			snapshot := autoSnapshotAt(now, pct, 5, now.Add(time.Hour), now.Add(time.Hour))
			if kind == "blocked incomplete" || kind == "exhausted incomplete" {
				snapshot.Windows = snapshot.Windows[:1]
			}
			saveClaudeSnapshot(t, "work", snapshot)
			var instances []*Instance
			if kind == "blocked" || kind == "blocked incomplete" {
				instances = []*Instance{{Tool: "claude", Status: StatusRunning, Account: "work", ClaudeSessionID: "id", usageLimitSessionID: "id", lastUsageLimitScanAt: now, usageLimitedCached: true, usageLimitVerdict: limitVerdict{Kind: SubstateAccountBlocked}}}
			}
			got, note := NewSessionAccountChoice(cfg, "", nil, instances)
			if got != "" || note != "auto: only login blocked or exhausted" {
				t.Fatalf("unavailable account chosen: %q, %q", got, note)
			}
		})
	}
}

func TestAutoAccountUntrustedUsageKeepsLoginFallback(t *testing.T) {
	now := time.Now()
	for name, updated := range map[string]time.Time{"stale": now.Add(-AccountUsageStaleAfter - time.Minute), "future": now.Add(time.Hour)} {
		t.Run(name, func(t *testing.T) {
			_, cfg, _ := autoLoginSetup(t)
			saveClaudeSnapshot(t, "work", quota.Snapshot{UpdatedAt: updated.Unix(), Windows: []quota.Window{
				{Kind: quota.WindowFiveHour, UsedPercentage: 100},
				{Kind: quota.WindowSevenDay, UsedPercentage: 5},
			}})
			if got, err := ResolveNewSessionAccount(cfg, "claude", "", nil); err != nil || got != "work" {
				t.Errorf("untrusted usage blocked login fallback: %q, %v", got, err)
			}
			if got, note := NewSessionAccountChoice(cfg, "", nil, nil); got != "work" || note != "auto: no eligible reading, using login fallback" {
				t.Errorf("expected ordinary login fallback, got %q %q", got, note)
			}
		})
	}
}
