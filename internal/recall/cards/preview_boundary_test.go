package cards

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/recall"
)

// TestSyncPreview_SecretCrossingLimitNeverLeaks: the ingest preview is the
// first prompt clipped to 200 bytes before any scrub, so a secret that
// starts before byte 200 arrives cut short, below the length the scrub
// rules need. No piece of it may leave in an export or land in an import.
func TestSyncPreview_SecretCrossingLimitNeverLeaks(t *testing.T) {
	// prefix is shown as context; value is the secret part that must not leak.
	secrets := map[string]struct{ prefix, value string }{
		"aws40":  {"", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
		"hex64":  {"", strings.Repeat("0123456789abcdef", 4)},
		"sk":     {"sk-", "ant-api03-" + strings.Repeat("Zq9", 12)},
		"named":  {"token=", strings.Repeat("Pw7x", 6)},
		"bearer": {"Bearer ", strings.Repeat("Ab1.", 8)},
	}
	for name, s := range secrets {
		sec, value := s.prefix+s.value, s.value
		for _, lead := range []int{150, 170, 185, 195, 199} {
			prompt := strings.Repeat("a ", lead/2) + strings.Repeat("b", lead%2) + " " + sec + " and some trailing words"
			stored := recall.ClipBytes(prompt, PreviewChars) // what ingest stores today
			got := syncPreview(stored)
			if len(got) > PreviewChars {
				t.Errorf("%s/%d: preview is %d bytes", name, lead, len(got))
			}
			for k := 6; k <= len(value); k++ {
				for off := 0; off+k <= len(value); off++ {
					if frag := value[off : off+k]; strings.Contains(got, frag) {
						t.Fatalf("%s/%d: preview carries a %d-byte piece %q of the secret:\n%q", name, lead, k, frag, got)
					}
				}
			}
		}
	}
}

// TestSyncPreview_ShortTextUnchanged: a preview under the limit keeps its
// last word; only a run cut at the limit is dropped.
func TestSyncPreview_ShortTextUnchanged(t *testing.T) {
	for _, in := range []string{"fix the flaky test in internal/auth", "deploy v1.2.3 to staging", ""} {
		if got := syncPreview(in); got != in {
			t.Errorf("syncPreview(%q) = %q", in, got)
		}
	}
	long := strings.Repeat("word ", 39) + "tail" // 199 bytes, then clipped text
	if got := syncPreview(long + "more words beyond"); strings.HasSuffix(got, "tail") || !strings.HasPrefix(got, strings.Repeat("word ", 39)) {
		t.Errorf("clipped preview should drop the run at the limit and keep the rest: %q", got)
	}
}
