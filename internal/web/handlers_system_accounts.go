package web

import (
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// accountUsageLoader returns this host's Claude account slots and each one's
// cached quota usage, or nil when the user config cannot be loaded (the
// "accounts" key is then left out of /api/system/stats). It reads only the
// local quota cache that `agent-deck usage ingest claude` writes: no network,
// no SSH, no credential store.
type accountUsageLoader func(now time.Time) []session.AccountUsage

// defaultAccountUsageLoader backs the web footer's usage meter with the same
// slots and cache the TUI "accounts" header field uses. The cache re-parses a
// slot's file only when its mtime changes, so the 5 s stats poll stays cheap.
//
// The result is memoised for systemStatsMaxAge, like the other stats fields,
// so many polling tabs cost one collection per window rather than one each
// (a slot without data also stats its Claude settings.json for the reason).
func defaultAccountUsageLoader() accountUsageLoader {
	cache := session.NewAccountUsageCache()
	return memoAccountUsage(systemStatsMaxAge, func(now time.Time) []session.AccountUsage {
		config, err := session.LoadUserConfig()
		if err != nil || config == nil {
			return nil
		}
		return session.CollectAccountUsage(config, cache, now)
	})
}

// memoAccountUsage serves load's last result while it is younger than maxAge
// (judged on the caller's now), and calls load at most once at a time.
func memoAccountUsage(maxAge time.Duration, load accountUsageLoader) accountUsageLoader {
	var (
		mu     sync.Mutex
		last   []session.AccountUsage
		loaded time.Time
	)
	return func(now time.Time) []session.AccountUsage {
		mu.Lock()
		defer mu.Unlock()
		if !loaded.IsZero() && now.Sub(loaded) >= 0 && now.Sub(loaded) < maxAge {
			return last
		}
		last, loaded = load(now), now
		return last
	}
}

// accountUsageWindowJSON is one quota window in the "accounts" block.
type accountUsageWindowJSON struct {
	Percent float64 `json:"percent"`
	// ResetsAt is the provider's own reset, epoch seconds; omitted when it
	// reported none.
	ResetsAt *int64 `json:"resets_at,omitempty"`
	// Level is session.UsageLevel(Percent): ok, warn or critical.
	Level string `json:"level"`
}

// accountUsageJSON is one account slot in the "accounts" block of
// /api/system/stats. A window the provider never reported, or whose reset
// has passed, is omitted rather than sent as a zero or a stale value.
type accountUsageJSON struct {
	Name          string                  `json:"name"`
	Known         bool                    `json:"known"`
	UnknownReason string                  `json:"unknown_reason,omitempty"`
	UpdatedAt     int64                   `json:"updated_at,omitempty"`
	Stale         bool                    `json:"stale"`
	FiveHour      *accountUsageWindowJSON `json:"five_hour,omitempty"`
	SevenDay      *accountUsageWindowJSON `json:"seven_day,omitempty"`
}

func accountUsageWindow(w session.AccountUsageWindow) *accountUsageWindowJSON {
	if !w.Known {
		return nil
	}
	return &accountUsageWindowJSON{Percent: w.Percent, ResetsAt: w.ResetsAt, Level: session.UsageLevel(w.Percent)}
}

// accountsJSON shapes the loader's result for the stats response. A non-nil
// empty loader result is sent as []; session.CollectAccountUsage returns nil
// for a config with no slots, so in practice the key is then left out.
func accountsJSON(usage []session.AccountUsage, now time.Time) []accountUsageJSON {
	out := make([]accountUsageJSON, 0, len(usage))
	for _, u := range usage {
		entry := accountUsageJSON{
			Name:          u.Name,
			Known:         u.Known,
			UnknownReason: u.UnknownReason,
			Stale:         u.Known && session.AccountUsageStale(u.HasUpdatedAt, u.UpdatedAt, now),
		}
		if u.HasUpdatedAt {
			entry.UpdatedAt = u.UpdatedAt.Unix()
		}
		if u.Known {
			entry.FiveHour = accountUsageWindow(u.FiveHour)
			entry.SevenDay = accountUsageWindow(u.SevenDay)
		}
		out = append(out, entry)
	}
	return out
}
