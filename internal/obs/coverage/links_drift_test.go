package coverage

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/obs/links"
)

// TestLinksModeMatchesScanner ties the links and errors columns to the
// transcript scanner in internal/obs/links: a row may claim transcript links
// only for a tool the scanner reads, every tool the scanner reads must claim
// them, and such a tool's errors column is transcript: the scanner is where
// its error kinds come from (no hook agent-deck installs carries an error
// kind, and the pane gives an error status only). A hand-written matrix alone cannot catch a row
// that claims a capture agent-deck does not do.
func TestLinksModeMatchesScanner(t *testing.T) {
	for _, r := range Rows() {
		supported := links.Supported(r.Harness)
		if got := r.Links == Transcript; got != supported {
			t.Errorf("%s: links = %q, but links.Supported = %v", r.Harness, r.Links, supported)
		}
		if supported && r.Errors != Transcript {
			t.Errorf("%s: errors = %q, but its error kinds come from the transcript scanner", r.Harness, r.Errors)
		}
	}
}

// TestNoPaneErrors: the errors signal is error kinds and counts. The pane
// gives an error status at most, never a kind or count, so no row may claim
// errors from the pane: a tool whose error kinds no reader records is n/a.
func TestNoPaneErrors(t *testing.T) {
	for _, r := range Rows() {
		if r.Errors == Pane {
			t.Errorf("%s: errors = pane, but the pane gives no error kind or count; use none", r.Harness)
		}
	}
}
