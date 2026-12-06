package coverage

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/obs/links"
)

// TestLinksModeMatchesScanner ties the links and errors columns to the
// transcript scanner in internal/obs/links: a row may claim transcript links
// only for a tool the scanner reads, every tool the scanner reads must claim
// them, and such a tool never reports its errors as pane-only (the scanner
// records their error kinds). A hand-written matrix alone cannot catch a row
// that claims a capture agent-deck does not do.
func TestLinksModeMatchesScanner(t *testing.T) {
	for _, r := range Rows() {
		supported := links.Supported(r.Harness)
		if got := r.Links == Transcript; got != supported {
			t.Errorf("%s: links = %q, but links.Supported = %v", r.Harness, r.Links, supported)
		}
		if supported && r.Errors == Pane {
			t.Errorf("%s: errors = pane, but the transcript scanner records its error kinds", r.Harness)
		}
	}
}
