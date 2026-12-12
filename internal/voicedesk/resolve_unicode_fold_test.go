package voicedesk

import "testing"

// TestResolve_DottedCapitalIAmbiguousPreserved guards that unifying
// cmd/agent-deck/switch_match.go with internal/sessionmatch does not alter
// voice-desk resolution for titles containing U+0130 (İ): "istanbul" must
// still treat "İstanbul deploy" and "istanbul notes" as ambiguous rather than
// silently picking one.
func TestResolve_DottedCapitalIAmbiguousPreserved(t *testing.T) {
	all := []Session{
		{ID: "s1", Title: "İstanbul deploy", Group: "türkiye", Status: "running", Profile: "personal"},
		{ID: "s2", Title: "istanbul notes", Group: "türkiye", Status: "running", Profile: "personal"},
	}
	q := newNameQuery("istanbul", nil)
	res := resolve(q, all, Config{OwnerProfiles: []string{"personal"}})
	if res.Kind != resolvedAmbiguous || !res.Sure || len(res.Choices) != 2 {
		t.Fatalf("resolve(istanbul) = kind=%q sure=%v choices=%d session=%q; want ambiguous with 2 sure choices",
			res.Kind, res.Sure, len(res.Choices), res.Session.ID)
	}
}
