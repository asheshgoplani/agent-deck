package costs

import (
	"reflect"
	"testing"
)

func TestAccountForConfigDirInPrefersSlotName(t *testing.T) {
	slots := map[string]string{"/h/teamdir": "team", "/h/.claude-work": "w2"}
	cases := map[string]string{
		"/h/teamdir":       "team",
		"/h/teamdir/":      "team",
		"/h/.claude-work":  "w2",
		"/h/.claude-other": "other",
		"/h/.claude":       "default",
		"/h/plain":         "plain",
	}
	for dir, want := range cases {
		if got := AccountForConfigDirIn(dir, slots); got != want {
			t.Errorf("AccountForConfigDirIn(%q) = %q, want %q", dir, got, want)
		}
	}
	if got := AccountForTranscriptIn("/h/teamdir/projects/-p/x/subagents/a.jsonl", slots); got != "team" {
		t.Errorf("AccountForTranscriptIn = %q, want team", got)
	}
	if got := AccountForTranscript("/h/teamdir/projects/-p/x.jsonl"); got != "teamdir" {
		t.Errorf("AccountForTranscript without slots = %q, want teamdir", got)
	}
}

func TestLegacyAccountAliases(t *testing.T) {
	got := LegacyAccountAliases(map[string]string{
		"/h/teamdir":      "team",  // legacy teamdir -> team
		"/h/.claude-work": "work",  // same name: no alias
		"/h/.claude-ops":  "infra", // legacy ops -> infra
		"/h/a/shared":     "s1",    // legacy shared is ambiguous
		"/h/b/shared":     "s2",
		"/h/.claude-s1":   "x", // legacy s1 is a slot name: kept
	})
	want := map[string]string{"teamdir": "team", "ops": "infra"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LegacyAccountAliases = %v, want %v", got, want)
	}
}

func TestMergeAccountAliases(t *testing.T) {
	rows := []UsageTotal{
		{Key: "default", InputTokens: 50, Sessions: 3},
		{Key: "teamdir", InputTokens: 10, OutputTokens: 1, Messages: 1, CostMicrodollars: 5, UnpricedTokens: 2, Sessions: 1},
		{Key: "team", InputTokens: 30, OutputTokens: 3, Messages: 2, CostMicrodollars: 7, Sessions: 1},
	}
	got := MergeAccountAliases(rows, map[string]string{"teamdir": "team"})
	want := []UsageTotal{
		{Key: "default", InputTokens: 50, Sessions: 3},
		{Key: "team", InputTokens: 40, OutputTokens: 4, Messages: 3, CostMicrodollars: 12, UnpricedTokens: 2, Sessions: 2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MergeAccountAliases = %+v, want %+v", got, want)
	}
}
