package session

import (
	"log/slog"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil/logassert"
)

// TestGetQuietRecheckInterval_Bounds pins the resolved [web].quiet_recheck_s
// interval: <= 0 means "use the default" (0), values in range convert to
// seconds, and anything above 24 h is clamped to 24 h. Without the clamp a
// value past ~9.2e9 s overflows time.Duration (#3421 review N1).
func TestGetQuietRecheckInterval_Bounds(t *testing.T) {
	cases := []struct {
		name    string
		seconds int
		want    time.Duration
	}{
		{"unset", 0, 0},
		{"negative", -5, 0},
		{"one second", 1, time.Second},
		{"in range", 25, 25 * time.Second},
		{"exactly the cap", 86400, 24 * time.Hour},
		{"just over the cap", 86401, 24 * time.Hour},
		{"half max int (overflows time.Duration on 64-bit)", math.MaxInt / 2, 24 * time.Hour},
		{"max int", math.MaxInt, 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (WebSettings{QuietRecheckSeconds: tc.seconds}).GetQuietRecheckInterval()
			if got != tc.want {
				t.Fatalf("GetQuietRecheckInterval(%d) = %v, want %v", tc.seconds, got, tc.want)
			}
		})
	}
}

// TestLoadUserConfig_ClampsHugeQuietRecheck loads a config.toml whose
// quiet_recheck_s is math.MaxInt (which overflows time.Duration on 64-bit;
// written via strconv so the test builds on 32-bit too): the value is clamped
// to 24 h at load and one warning names the key.
func TestLoadUserConfig_ClampsHugeQuietRecheck(t *testing.T) {
	capture := logassert.NewCapture()
	orig := registryLog
	registryLog = slog.New(capture)
	t.Cleanup(func() { registryLog = orig })

	withTempHomeAndConfig(t, "[web]\nquiet_recheck_s = "+strconv.Itoa(math.MaxInt)+"\n")
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig: %v", err)
	}
	if got := cfg.Web.QuietRecheckSeconds; got != maxQuietRecheckSeconds {
		t.Fatalf("QuietRecheckSeconds after load = %d, want %d", got, maxQuietRecheckSeconds)
	}
	if got := cfg.Web.GetQuietRecheckInterval(); got != 24*time.Hour {
		t.Fatalf("GetQuietRecheckInterval after load = %v, want 24h", got)
	}
	rec := capture.MustOne(t, "web_quiet_recheck_s_clamped")
	if got := rec.String("key"); got != "web.quiet_recheck_s" {
		t.Fatalf("warning key = %q, want web.quiet_recheck_s", got)
	}
}

// TestLoadUserConfig_InRangeQuietRecheckNoWarning: an in-range value loads
// unchanged and logs nothing.
func TestLoadUserConfig_InRangeQuietRecheckNoWarning(t *testing.T) {
	capture := logassert.NewCapture()
	orig := registryLog
	registryLog = slog.New(capture)
	t.Cleanup(func() { registryLog = orig })

	withTempHomeAndConfig(t, "[web]\nquiet_recheck_s = 30\n")
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig: %v", err)
	}
	if got := cfg.Web.QuietRecheckSeconds; got != 30 {
		t.Fatalf("QuietRecheckSeconds after load = %d, want 30", got)
	}
	capture.AssertNotContains(t, "web_quiet_recheck_s_clamped")
}
