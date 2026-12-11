package main

import (
	"math"
	"reflect"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/sessionmatch"
)

// TestSwitchAndSessionMatch_Parity pins today's behaviour across both the
// switch CLI matcher and internal/sessionmatch so unifying onto a single
// implementation preserves every result.
func TestSwitchAndSessionMatch_Parity(t *testing.T) {
	targets := switchFixture()
	cases := []struct {
		name      string
		query     string
		targetIdx int
		wantKind  string
		wantID    string
	}{
		{"exact id", "c0ffee00-1700000003", 2, switchMatchOne, "c0ffee00-1700000003"},
		{"unique id prefix", "d00d", 3, switchMatchOne, "d00d0000-1700000004"},
		{"exact title case fold", "API-SERVER", 0, switchMatchOne, "a1b2c3d4-1700000001"},
		{"fuzzy typo", "api servr", 0, switchMatchOne, "a1b2c3d4-1700000001"},
		{"reordered words", "agent deck conductor", 3, switchMatchOne, "d00d0000-1700000004"},
		{"group words", "backend api", 0, switchMatchOne, "a1b2c3d4-1700000001"},
		{"exact digit word", "voice 0956", 2, switchMatchOne, "c0ffee00-1700000003"},
		{"wrong digit word", "voice 0957", 2, switchMatchNone, ""},
		{"ambiguous live first", "voice test", 2, switchMatchAmbiguous, ""},
		{"no match", "kubernetes", 0, switchMatchNone, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := matchSwitchTarget(tc.query, targets)
			if got.Kind != tc.wantKind {
				t.Fatalf("matchSwitchTarget(%q).Kind = %q, want %q (%+v)", tc.query, got.Kind, tc.wantKind, got)
			}
			if tc.wantID != "" && got.Target.ID != tc.wantID {
				t.Fatalf("matchSwitchTarget(%q).Target.ID = %q, want %q", tc.query, got.Target.ID, tc.wantID)
			}
			// Pin sessionmatch.TargetScore parity on the same target fields.
			st := targets[tc.targetIdx]
			smTarget := sessionmatch.Target{ID: st.ID, Title: st.Title, Group: st.Group, Path: st.Path, Status: st.Status}
			score := sessionmatch.TargetScore(tc.query, smTarget)
			if tc.name == "wrong digit word" && score != 0 {
				t.Fatalf("sessionmatch.TargetScore(%q) = %v, want 0", tc.query, score)
			}
			if tc.name == "fuzzy typo" && math.Abs(score-0.85) > 1e-9 {
				t.Fatalf("sessionmatch.TargetScore(%q) = %v, want 0.85", tc.query, score)
			}
		})
	}

	// Pin that Unicode EqualFold scoring agrees between matchSwitchTarget and
	// sessionmatch.EqualFoldMatcher (e.g. "sync" vs "ſync" and "i" vs "İ").
	foldTargets := []switchTarget{
		{ID: "f1111111-1700000001", Title: "ſync worker", Group: "ops", Status: "running"},
	}
	if got := matchSwitchTarget("sync", foldTargets); got.Kind != switchMatchOne || got.Target.ID != "f1111111-1700000001" {
		t.Fatalf("matchSwitchTarget(sync) = %+v, want f1111111-1700000001", got)
	}
	if got := sessionmatch.EqualFoldMatcher.TitleScore("sync", "ſync"); math.Abs(got-1) > 1e-9 {
		t.Fatalf("sessionmatch.EqualFoldMatcher.TitleScore(sync, ſync) = %v, want 1", got)
	}
	if got := sessionmatch.Tokens("please open the API-Server session"); !reflect.DeepEqual(got, []string{"open", "api", "server"}) {
		t.Fatalf("sessionmatch.Tokens = %#v, want [open api server]", got)
	}
}
