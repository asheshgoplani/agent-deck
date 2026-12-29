package session

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/quota"
)

// AutoAccountEnabled preserves a pre-existing fixed slot literally named auto.
func AutoAccountEnabled(cfg *UserConfig) bool {
	return cfg != nil && strings.TrimSpace(cfg.Claude.DefaultAccount) == "auto" && cfg.GetProfileClaudeConfigDir("auto") == ""
}

// Match limits' account-blocked verdict by resolved directory first, stored
// account second. Aliases of the same login must not bypass a block.
func blockedAccountDirs(cfg *UserConfig, instances []*Instance) map[string]bool {
	blocked := map[string]bool{}
	if len(instances) == 0 {
		return blocked
	}
	slots := ClaudeAccountSlotsByDir(cfg)
	for _, inst := range VisibleInstances(instances) {
		if inst == nil || !IsClaudeCompatible(inst.Tool) || inst.GetStatusThreadSafe() == StatusStopped {
			continue
		}
		if kind, _ := inst.TranscriptLimit(); kind != SubstateAccountBlocked {
			continue
		}
		dir := accountDir(GetClaudeConfigDirForFields(inst, inst.DisplayFieldsThreadSafe()))
		if _, known := slots[dir]; !known {
			dir = accountDir(cfg.GetProfileClaudeConfigDir(inst.GetAccountThreadSafe()))
		}
		if dir != "" {
			blocked[dir] = true
		}
	}
	return blocked
}

func accountDir(dir string) string {
	if dir == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return filepath.Clean(dir)
}

// A stale or future reading can neither rank a login nor exclude it.
func freshAutoUsage(name string, now time.Time) AccountUsage {
	store, err := quota.NewStore(name)
	if err != nil {
		return AccountUsage{}
	}
	usage := loadAccountUsage(store, name).at(now)
	if AccountUsageStale(usage.HasUpdatedAt, usage.UpdatedAt, now) || usage.UpdatedAt.After(now) {
		return AccountUsage{}
	}
	return usage
}

func pickAutoAccount(cfg *UserConfig, instances []*Instance, now time.Time) (string, string) {
	return pickAutoAccountOn(cfg, instances, now, runtime.GOOS)
}

func pickAutoAccountOn(cfg *UserConfig, instances []*Instance, now time.Time, platform string) (string, string) {
	var blocked map[string]bool
	best, score, note := "", 100.0, "auto: no usage data yet, using inherit"
	for _, name := range ConfiguredAccountNames(cfg) {
		usage := freshAutoUsage(name, now)
		if !usage.FiveHour.Known || !usage.SevenDay.Known {
			continue
		}
		// A usage cache may outlive the account. Check metadata only.
		dir := cfg.GetProfileClaudeConfigDir(name)
		if dir == "" {
			continue
		}
		if platform == "darwin" {
			// Keychain logins may have no credentials file. The two fresh
			// windows above and an existing directory suffice on macOS.
			info, err := os.Stat(dir)
			if err != nil || !info.IsDir() {
				continue
			}
		} else {
			info, err := os.Stat(filepath.Join(dir, credentialsFileName))
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				continue
			}
		}
		if best == "" {
			note = "auto: no available account, using inherit"
		}
		// Do not inspect sessions if the cache cannot supply even one candidate.
		if blocked == nil {
			blocked = blockedAccountDirs(cfg, instances)
		}
		if len(blocked) > 0 && blocked[accountDir(cfg.GetProfileClaudeConfigDir(name))] {
			continue
		}
		h, d := usage.FiveHour.Percent, usage.SevenDay.Percent
		if h < 0 || d < 0 {
			continue
		}
		used := max(h, d)
		if used >= 100 || used > score || (used == score && cfg.profileOrder[name] >= cfg.profileOrder[best]) {
			continue
		}
		best, score, note = name, used, fmt.Sprintf("auto · 5h %.0f%%, 7d %.0f%%", h, d)
	}
	return best, note
}

// Missing usage still allows the ordinary single-login fallback. A known
// block or an exhausted window rules it out even if the other window is absent.
func unavailableAutoLogin(cfg *UserConfig, name string, instances []*Instance, now time.Time) bool {
	if blockedAccountDirs(cfg, instances)[accountDir(cfg.GetProfileClaudeConfigDir(name))] {
		return true
	}
	u := freshAutoUsage(name, now)
	return (u.FiveHour.Known && u.FiveHour.Percent >= 100) || (u.SevenDay.Known && u.SevenDay.Percent >= 100)
}
