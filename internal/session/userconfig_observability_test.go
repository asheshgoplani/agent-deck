package session

import (
	"testing"

	"github.com/BurntSushi/toml"
)

// [observability] retention keys: unset means the MASTER-PLAN defaults,
// a positive value is used as is, a negative one turns pruning off (0).
func TestObservabilityRetentionKeys(t *testing.T) {
	var unset ObservabilitySettings
	if got := [5]int{unset.GetStatusHistoryDays(), unset.GetSecurityDays(), unset.GetLinksDays(), unset.GetTraceDays(), unset.GetSecurityAlertHours()}; got != [5]int{30, 90, 90, 30, 24} {
		t.Fatalf("defaults = %v, want [30 90 90 30 24]", got)
	}

	var cfg UserConfig
	if _, err := toml.Decode(`
[observability]
status_history_days = 7
security_days = 10
links_days = -1
trace_days = 3
security_alert_hours = 6
`, &cfg); err != nil {
		t.Fatal(err)
	}
	o := cfg.Observability
	if got := [5]int{o.GetStatusHistoryDays(), o.GetSecurityDays(), o.GetLinksDays(), o.GetTraceDays(), o.GetSecurityAlertHours()}; got != [5]int{7, 10, 0, 3, 6} {
		t.Fatalf("configured = %v, want [7 10 0 3 6]", got)
	}
	neg := ObservabilitySettings{SecurityDays: -5, TraceDays: -1, SecurityAlertHours: -3}
	if neg.GetSecurityDays() != 0 || neg.GetTraceDays() != 0 || neg.GetSecurityAlertHours() != 24 {
		t.Fatalf("negative values: security=%d trace=%d alert=%d, want 0, 0, 24", neg.GetSecurityDays(), neg.GetTraceDays(), neg.GetSecurityAlertHours())
	}
}

// security_alert_hours is capped at 100 years, so a huge value cannot
// overflow the alert window into the default or a negative duration.
func TestSecurityAlertHoursCapped(t *testing.T) {
	for _, v := range []int{876000, 876001, 1 << 40, int(^uint(0) >> 1)} {
		if got := (ObservabilitySettings{SecurityAlertHours: v}).GetSecurityAlertHours(); got != MaxSecurityAlertHours {
			t.Fatalf("GetSecurityAlertHours(%d) = %d, want %d", v, got, MaxSecurityAlertHours)
		}
	}
	if MaxSecurityAlertHours != 36500*24 {
		t.Fatalf("MaxSecurityAlertHours = %d", MaxSecurityAlertHours)
	}
}
