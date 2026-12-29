package session

import (
	"fmt"
	"path/filepath"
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

func autoWindow(w quota.Window, now time.Time) (float64, string) {
	if w.Kind == "" {
		return 0, "?"
	}
	if w.Expired(now) {
		return 0, "0%"
	}
	return w.UsedPercentage, fmt.Sprintf("%.0f%%", w.UsedPercentage)
}

func pickAutoAccount(cfg *UserConfig, instances []*Instance, now time.Time) (string, string) {
	var blocked map[string]bool
	best, score, note := "", 100.0, "auto: no usage data yet, using inherit"
	for _, name := range ConfiguredAccountNames(cfg) {
		store, err := quota.NewStore(name)
		if err != nil {
			continue
		}
		entry := loadAccountUsage(store, name)
		if !entry.usage.FiveHour.Known && !entry.usage.SevenDay.Known {
			continue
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
		h, hs := autoWindow(entry.fiveHour, now)
		d, ds := autoWindow(entry.sevenDay, now)
		used := max(h, d)
		if used >= 100 || used > score || (used == score && cfg.profileOrder[name] >= cfg.profileOrder[best]) {
			continue
		}
		best, score, note = name, used, fmt.Sprintf("auto · 5h %s, 7d %s", hs, ds)
	}
	return best, note
}
