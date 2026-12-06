package costs

import (
	"testing"
	"time"
)

func TestSyncSince(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	max := 30 * 24 * time.Hour
	if got := syncSince(time.Time{}, now, max); !got.Equal(now.Add(-max)) {
		t.Errorf("no last sync: %v", got)
	}
	if got := syncSince(now.Add(-30*time.Minute), now, max); !got.Equal(now.Add(-90 * time.Minute)) {
		t.Errorf("recent sync: %v, want an hour before it", got)
	}
	if got := syncSince(now.AddDate(0, 0, -60), now, max); !got.Equal(now.Add(-max)) {
		t.Errorf("old sync: %v, want capped", got)
	}
}
