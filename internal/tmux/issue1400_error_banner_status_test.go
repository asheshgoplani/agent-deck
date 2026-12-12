package tmux

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Regression for #1400: a Claude pane showing a tool-rendered auth/connection
// banner redraws its input prompt below the banner, so prompt detection alone
// reported "waiting". GetStatus on a real pane must report "error" for every
// banner shape, keep it across a later poll, and still say "waiting" for the
// same prompt without a banner.
func TestRegression_Issue1400_GetStatusReportsErrorForBannerPane(t *testing.T) {
	skipIfNoTmuxBinary(t)
	cases := []struct {
		name string
		pane string
		want string
	}{
		{"auth_401_banner", "Please run /login · API Error: 401 {\"type\":\"error\"}\n\n❯ \n", "error"},
		{"socket_closed_banner", "API Error (Connection error.) · socket connection closed\n\n❯ \n", "error"},
		{"no_banner_same_prompt", "All done, anything else?\n\n❯ \n", "waiting"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fixture := filepath.Join(dir, "pane.txt")
			if err := os.WriteFile(fixture, []byte(tc.pane), 0o600); err != nil {
				t.Fatal(err)
			}
			s := NewSession("issue1400-banner-"+tc.name, dir)
			if err := s.Start("cat " + fixture + "; exec sleep 300"); err != nil {
				t.Fatalf("start pane: %v", err)
			}
			t.Cleanup(func() { _ = s.Kill() })
			s.mu.Lock()
			s.detectedTool = "claude"
			s.toolDetectedAt = time.Now()
			s.toolDetectExpiry = time.Hour
			s.mu.Unlock()

			deadline := time.Now().Add(5 * time.Second)
			for {
				s.invalidateCache()
				out, _ := s.CapturePane()
				if containsFold(out, "❯") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("fixture never appeared in pane: %q", out)
				}
				time.Sleep(50 * time.Millisecond)
			}
			// Let the pane settle past any startup window.
			time.Sleep(300 * time.Millisecond)

			got, err := s.GetStatus()
			if err != nil {
				t.Fatalf("GetStatus: %v", err)
			}
			if got != tc.want {
				t.Fatalf("GetStatus = %q, want %q for pane %q", got, tc.want, tc.pane)
			}
		})
	}
}
