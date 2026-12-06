package voicedesk

import "testing"

// Every agent-deck process pays for this package's init, which folds
// thousands of grammar words. fold and phoneticKey used to build their
// strings.Replacer tables on every call (~25 ms and ~12 MB per process
// start); the tables are now built once. A per-call rebuild costs well over
// a hundred allocations, so these bounds catch it coming back.
func TestFoldReusesReplacerTables(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func()
		max  float64
	}{
		{"fold", func() { _ = fold("dhoondho") }, 12},
		{"phoneticKey", func() { _ = phoneticKey("station kitchen") }, 16},
	} {
		if got := testing.AllocsPerRun(200, tc.fn); got > tc.max {
			t.Errorf("%s: %.0f allocs per call, want <= %.0f (replacer table rebuilt per call?)", tc.name, got, tc.max)
		}
	}
}

func BenchmarkFold(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = fold("dhoondho")
	}
}

func BenchmarkPhoneticKey(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = phoneticKey("station kitchen")
	}
}

// BenchmarkGrammarBuild is the bulk of this package's init: building the
// parse tables every agent-deck process starts with.
func BenchmarkGrammarBuild(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = append(append(grammarEarly(), grammarPhase1()...), grammarLate()...)
	}
}
