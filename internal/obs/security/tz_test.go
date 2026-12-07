package security

import (
	"slices"
	"testing"
	"time"
)

// TestProbesRunInUTC: `last` prints local wall-clock times with no zone. Read
// in the process zone they shift by an hour in a DST fall-back hour, and by
// hours when TZ is a POSIX string Go cannot load (Go falls back to UTC while
// `last` uses the real zone): logins then read as older than the previous
// run and are dropped. Probes run with TZ=UTC whatever the caller's TZ, and
// `last` times are parsed in UTC.
func TestProbesRunInUTC(t *testing.T) {
	t.Setenv("TZ", "EST5EDT,M3.2.0,M11.1.0")
	env := probeEnv()
	if !slices.Contains(env, "TZ=UTC") {
		t.Errorf("probe env %v lacks TZ=UTC", env)
	}
	for _, kv := range env {
		if kv != "TZ=UTC" && len(kv) > 3 && kv[:3] == "TZ=" {
			t.Errorf("probe env passes the caller's %s", kv)
		}
	}
	if got := (Env{}).location(); got != time.UTC {
		t.Errorf("default location = %v, want UTC", got)
	}
}
