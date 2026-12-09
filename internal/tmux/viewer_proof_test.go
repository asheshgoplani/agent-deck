package tmux

import (
	"testing"
	"time"
)

// TestSplitViewerProof: only a listing in which every session says "no
// client" on a tmux that knows session_attached_list proves nobody is
// attached; the window fields reach parseListWindowsOutput unchanged.
func TestSplitViewerProof(t *testing.T) {
	cases := []struct {
		name    string
		output  string
		windows string
		nobody  bool
	}{
		{"empty listing", "", "", true},
		{"nobody", "a|1700000000|0|@1|claude|3.6a|0\nb|1700000001|1|@2|sh|3.1|0\n",
			"a|1700000000|0|@1|claude\nb|1700000001|1|@2|sh\n", true},
		{"one client", "a|1|0|@1|claude|3.6a|0\nb|2|0|@2|sh|3.6a|1\n", "a|1|0|@1|claude\nb|2|0|@2|sh\n", false},
		{"window name with separators", "a|1|0|@1|x|y|z|3.4|0\n", "a|1|0|@1|x|y|z\n", true},
		{"tmux before 3.1", "a|1|0|@1|claude|3.0a|0\n", "a|1|0|@1|claude\n", false},
		{"no version (tmux before 2.4)", "a|1|0|@1|claude||0\n", "a|1|0|@1|claude\n", false},
		{"unparsable version", "a|1|0|@1|claude|next-3.7|0\n", "a|1|0|@1|claude\n", false},
		{"fields missing", "a|1|0|@1|claude\n", "a|1|0|@1|claude\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			windows, nobody := splitViewerProof(tc.output)
			if windows != tc.windows || nobody != tc.nobody {
				t.Errorf("splitViewerProof(%q) = %q, %v; want %q, %v", tc.output, windows, nobody, tc.windows, tc.nobody)
			}
		})
	}
}

// TestNoViewersProven: a proof answers only for its socket and only while
// it is fresh; forgetting it makes every socket unknown again.
func TestNoViewersProven(t *testing.T) {
	t.Cleanup(forgetNoViewersProof)
	proveNoViewers("deck")
	if !NoViewersProven("deck") {
		t.Fatal("fresh proof for deck not honoured")
	}
	if NoViewersProven("") || NoViewersProven("other") {
		t.Fatal("proof of deck answered for another socket")
	}
	viewerProofMu.Lock()
	viewerProofAt = time.Now().Add(-2 * viewerProofMaxAge)
	viewerProofMu.Unlock()
	if NoViewersProven("deck") {
		t.Fatal("stale proof honoured")
	}
	proveNoViewers("deck")
	forgetNoViewersProof()
	if NoViewersProven("deck") {
		t.Fatal("forgotten proof honoured")
	}
}
