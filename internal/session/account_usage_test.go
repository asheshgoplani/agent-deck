package session

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/quota"
)

// newAccountUsageTestHome points quota's cache dir at a per-test XDG root, so
// nothing leaks between tests or onto the developer's machine.
func newAccountUsageTestHome(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
}

func saveClaudeSnapshot(t *testing.T, profile string, snap quota.Snapshot) {
	t.Helper()
	store, err := quota.NewStore(profile)
	if err != nil {
		t.Fatalf("quota.NewStore(%q): %v", profile, err)
	}
	snap.ID = quota.ProviderClaude
	if err := store.Save(snap); err != nil {
		t.Fatalf("store.Save: %v", err)
	}
}

// TestAccountUsageCache_Fresh pins the happy path: a recently-updated
// snapshot with both windows renders Known with both percentages and
// UpdatedAt populated.
func TestAccountUsageCache_Fresh(t *testing.T) {
	newAccountUsageTestHome(t)
	now := time.Now()
	saveClaudeSnapshot(t, "personal", quota.Snapshot{
		Windows: []quota.Window{
			{Kind: quota.WindowFiveHour, Label: "5h", UsedPercentage: 8},
			{Kind: quota.WindowSevenDay, Label: "7d", UsedPercentage: 24},
		},
		UpdatedAt: now.Add(-3 * time.Minute).Unix(),
	})

	cache := NewAccountUsageCache()
	got := cache.Get("personal", now)

	if !got.Known {
		t.Fatalf("Known = false, want true")
	}
	if !got.FiveHour.Known || got.FiveHour.Percent != 8 {
		t.Fatalf("FiveHour = %+v, want Known with Percent 8", got.FiveHour)
	}
	if !got.SevenDay.Known || got.SevenDay.Percent != 24 {
		t.Fatalf("SevenDay = %+v, want Known with Percent 24", got.SevenDay)
	}
	if !got.HasUpdatedAt {
		t.Fatalf("HasUpdatedAt = false, want true")
	}
	if AccountUsageStale(got.HasUpdatedAt, got.UpdatedAt, now) {
		t.Fatalf("a 3-minute-old snapshot must not be stale")
	}
}

// TestAccountUsageCache_Stale pins the 30-minute freshness bound: usage older
// than AccountUsageStaleAfter is still returned (never hidden) but reports
// stale via AccountUsageStale.
func TestAccountUsageCache_Stale(t *testing.T) {
	newAccountUsageTestHome(t)
	now := time.Now()
	saveClaudeSnapshot(t, "personal", quota.Snapshot{
		Windows:   []quota.Window{{Kind: quota.WindowFiveHour, Label: "5h", UsedPercentage: 8}},
		UpdatedAt: now.Add(-2 * time.Hour).Unix(),
	})

	cache := NewAccountUsageCache()
	got := cache.Get("personal", now)

	if !got.Known || !got.FiveHour.Known {
		t.Fatalf("got = %+v, want Known usage with a five-hour window", got)
	}
	if !AccountUsageStale(got.HasUpdatedAt, got.UpdatedAt, now) {
		t.Fatalf("a 2-hour-old snapshot must be stale")
	}
}

// TestAccountUsageCache_Missing pins that a slot with no quota file at all
// (never ingested a statusLine payload) renders Known: false, not an error
// and not a zero percentage.
func TestAccountUsageCache_Missing(t *testing.T) {
	newAccountUsageTestHome(t)
	cache := NewAccountUsageCache()
	got := cache.Get("nobody", time.Now())

	if got.Known {
		t.Fatalf("Known = true for a slot with no quota file, want false")
	}
	if got.Name != "nobody" {
		t.Fatalf("Name = %q, want %q", got.Name, "nobody")
	}
}

// TestAccountUsageCache_Malformed pins that a corrupt cache file degrades to
// unknown rather than a parse error surfacing to the render path.
func TestAccountUsageCache_Malformed(t *testing.T) {
	newAccountUsageTestHome(t)
	store, err := quota.NewStore("personal")
	if err != nil {
		t.Fatalf("quota.NewStore: %v", err)
	}
	if err := os.MkdirAll(store.Dir(), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(store.Dir(), quota.ProviderClaude+".json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write malformed cache file: %v", err)
	}

	cache := NewAccountUsageCache()
	got := cache.Get("personal", time.Now())
	if got.Known {
		t.Fatalf("Known = true for a malformed cache file, want false")
	}
}

// TestAccountUsageCache_MtimeCached pins the hot-path contract: a second Get
// call for the same slot with an unchanged mtime must not re-observe a
// content change made without touching mtime — i.e. it really is cached by
// mtime, not re-read unconditionally.
func TestAccountUsageCache_MtimeCached(t *testing.T) {
	newAccountUsageTestHome(t)
	now := time.Now()
	saveClaudeSnapshot(t, "personal", quota.Snapshot{
		Windows:   []quota.Window{{Kind: quota.WindowFiveHour, Label: "5h", UsedPercentage: 8}},
		UpdatedAt: now.Unix(),
	})

	cache := NewAccountUsageCache()
	first := cache.Get("personal", now)
	if !first.FiveHour.Known || first.FiveHour.Percent != 8 {
		t.Fatalf("first read = %+v, want 8%%", first.FiveHour)
	}

	// Overwrite the file's content but pin its mtime to the original value:
	// a correct mtime cache must keep serving the first read.
	store, _ := quota.NewStore("personal")
	path := filepath.Join(store.Dir(), quota.ProviderClaude+".json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	originalMtime := info.ModTime()
	saveClaudeSnapshot(t, "personal", quota.Snapshot{
		Windows:   []quota.Window{{Kind: quota.WindowFiveHour, Label: "5h", UsedPercentage: 99}},
		UpdatedAt: now.Unix(),
	})
	if err := os.Chtimes(path, originalMtime, originalMtime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	second := cache.Get("personal", now)
	if second.FiveHour.Percent != 8 {
		t.Fatalf("second read = %+v, want cached 8%% (mtime unchanged)", second.FiveHour)
	}

	// Now let the mtime actually advance and confirm the cache picks up the
	// new content.
	newMtime := originalMtime.Add(time.Second)
	if err := os.Chtimes(path, newMtime, newMtime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	third := cache.Get("personal", now)
	if third.FiveHour.Percent != 99 {
		t.Fatalf("third read = %+v, want refreshed 99%% after mtime change", third.FiveHour)
	}
}

// TestCollectAccountUsage_ListsConfiguredSlots pins that CollectAccountUsage
// lists exactly the profiles with a claude config_dir set, sorted by name,
// regardless of whether each one has cached usage yet.
func TestCollectAccountUsage_ListsConfiguredSlots(t *testing.T) {
	newAccountUsageTestHome(t)
	now := time.Now()
	saveClaudeSnapshot(t, "work", quota.Snapshot{
		Windows:   []quota.Window{{Kind: quota.WindowFiveHour, Label: "5h", UsedPercentage: 61}},
		UpdatedAt: now.Add(-time.Minute).Unix(),
	})

	config := &UserConfig{Profiles: map[string]ProfileSettings{
		"personal":  {Claude: ProfileClaudeSettings{ConfigDir: "/tmp/does-not-matter-personal"}},
		"work":      {Claude: ProfileClaudeSettings{ConfigDir: "/tmp/does-not-matter-work"}},
		"no-claude": {}, // no config_dir set: not an account slot
	}}

	got := CollectAccountUsage(config, NewAccountUsageCache(), now)
	if len(got) != 2 {
		t.Fatalf("got %d slots, want 2: %+v", len(got), got)
	}
	if got[0].Name != "personal" || got[1].Name != "work" {
		t.Fatalf("got names %q, %q, want personal, work (sorted)", got[0].Name, got[1].Name)
	}
	if got[0].Known {
		t.Fatalf("personal slot has no cached usage yet, want Known: false")
	}
	if !got[1].Known || !got[1].FiveHour.Known || got[1].FiveHour.Percent != 61 {
		t.Fatalf("work slot = %+v, want Known usage with FiveHour 61%%", got[1])
	}
}

// TestCollectAccountUsage_NoSlots pins that zero configured claude account
// slots yields an empty (not nil-vs-empty-ambiguous) list, which the renderer
// turns into "accounts none".
func TestCollectAccountUsage_NoSlots(t *testing.T) {
	newAccountUsageTestHome(t)
	got := CollectAccountUsage(&UserConfig{}, NewAccountUsageCache(), time.Now())
	if len(got) != 0 {
		t.Fatalf("got %+v, want empty", got)
	}
}

// TestAccountUsageCache_ExpiredWindowDropped pins that a window whose
// provider-reported reset has passed no longer renders: the last statusLine
// value (e.g. 7d 100%) belongs to a window that is over. Expiry is judged at
// read time, so a cached entry for an unchanged file still expires.
func TestAccountUsageCache_ExpiredWindowDropped(t *testing.T) {
	newAccountUsageTestHome(t)
	now := time.Now()
	fiveReset, sevenReset := now.Add(4*time.Hour).Unix(), now.Add(10*time.Minute).Unix()
	saveClaudeSnapshot(t, "personal", quota.Snapshot{
		Windows: []quota.Window{
			{Kind: quota.WindowFiveHour, Label: "5h", UsedPercentage: 30, ResetsAt: &fiveReset},
			{Kind: quota.WindowSevenDay, Label: "7d", UsedPercentage: 100, ResetsAt: &sevenReset},
		},
		UpdatedAt: now.Add(-time.Minute).Unix(),
	})

	cache := NewAccountUsageCache()
	got := cache.Get("personal", now)
	if !got.SevenDay.Known || got.SevenDay.Percent != 100 {
		t.Fatalf("before reset: SevenDay = %+v, want Known 100", got.SevenDay)
	}
	got = cache.Get("personal", now.Add(time.Hour))
	if got.SevenDay.Known {
		t.Fatalf("after reset: SevenDay = %+v, want the expired window dropped", got.SevenDay)
	}
	if !got.Known || !got.FiveHour.Known || got.FiveHour.Percent != 30 {
		t.Fatalf("after reset: got = %+v, want the live five-hour window kept", got)
	}
}

// TestAccountUsageCache_CarriesResetsAt pins that each window keeps the
// provider-reported reset (the web meter shows "resets in"), that a window
// without one stays nil rather than a guessed time, and that a caller
// mutating the returned pointer cannot change what the next Get serves.
func TestAccountUsageCache_CarriesResetsAt(t *testing.T) {
	newAccountUsageTestHome(t)
	now := time.Now()
	fiveReset := now.Add(90 * time.Minute).Unix()
	saveClaudeSnapshot(t, "personal", quota.Snapshot{
		Windows: []quota.Window{
			{Kind: quota.WindowFiveHour, Label: "5h", UsedPercentage: 82, ResetsAt: &fiveReset},
			{Kind: quota.WindowSevenDay, Label: "7d", UsedPercentage: 40},
		},
		UpdatedAt: now.Add(-time.Minute).Unix(),
	})

	cache := NewAccountUsageCache()
	got := cache.Get("personal", now)
	if got.FiveHour.ResetsAt == nil || *got.FiveHour.ResetsAt != fiveReset {
		t.Fatalf("FiveHour.ResetsAt = %v, want %d", got.FiveHour.ResetsAt, fiveReset)
	}
	if got.SevenDay.ResetsAt != nil {
		t.Fatalf("SevenDay.ResetsAt = %d, want nil (provider reported none)", *got.SevenDay.ResetsAt)
	}
	*got.FiveHour.ResetsAt = 1
	again := cache.Get("personal", now)
	if again.FiveHour.ResetsAt == nil || *again.FiveHour.ResetsAt != fiveReset {
		t.Fatalf("second Get FiveHour.ResetsAt = %v, want %d (caller mutation leaked into cache)", again.FiveHour.ResetsAt, fiveReset)
	}
}

// TestUsageLevel_Thresholds pins the meter's bands: below 80 ok, 80 up to
// 95 warn, 95 and above (overage over 100 too) critical.
func TestUsageLevel_Thresholds(t *testing.T) {
	cases := []struct {
		percent float64
		want    string
	}{
		{0, UsageLevelOK},
		{79.9, UsageLevelOK},
		{80, UsageLevelWarn},
		{94.9, UsageLevelWarn},
		{95, UsageLevelCritical},
		{100, UsageLevelCritical},
		{130, UsageLevelCritical},
	}
	for _, c := range cases {
		if got := UsageLevel(c.percent); got != c.want {
			t.Errorf("UsageLevel(%v) = %q, want %q", c.percent, got, c.want)
		}
	}
}

// TestAccountUsageCache_ConcurrentGets: one cache shared by many concurrent
// callers (the web server's polling tabs) returns each slot's own numbers.
// Run with -race to check the lock-free file read.
func TestAccountUsageCache_ConcurrentGets(t *testing.T) {
	newAccountUsageTestHome(t)
	now := time.Now()
	for i, name := range []string{"a", "b", "c"} {
		saveClaudeSnapshot(t, name, quota.Snapshot{
			Windows:   []quota.Window{{Kind: quota.WindowFiveHour, Label: "5h", UsedPercentage: float64(10 * (i + 1))}},
			UpdatedAt: now.Unix(),
		})
	}
	cache := NewAccountUsageCache()
	var wg sync.WaitGroup
	errs := make(chan error, 96)
	for g := 0; g < 32; g++ {
		for i, name := range []string{"a", "b", "c"} {
			wg.Add(1)
			go func(name string, want float64) {
				defer wg.Done()
				got := cache.Get(name, now)
				if !got.FiveHour.Known || got.FiveHour.Percent != want {
					errs <- fmt.Errorf("%s: FiveHour = %+v, want %v", name, got.FiveHour, want)
				}
			}(name, float64(10*(i+1)))
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
