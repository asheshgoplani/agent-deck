package security

import (
	"math/rand"
	"sort"
	"testing"
)

// Codex r10 asked whether keyLinesChange, which takes each whole line
// condition (its from=, expiry-time= and principals= tokens together) as an
// independent true/false, can miss a widening when conditions share atoms
// (from=A on one line, from=A plus expiry-time=E on another). This checks
// it against a reference that knows the atoms: for every truth assignment
// of the atoms, sshd uses the first line all of whose atoms hold. Every
// widening the reference finds must be reported by keyLinesChange (it may
// report more: a false high is acceptable, a missed widening is not).
func TestKeyLinesChangeCoversAtomLevelReference(t *testing.T) {
	const (
		fromA = "r:from=aaaaaaaaaaaaaaaa"
		fromB = "r:from=bbbbbbbbbbbbbbbb"
		expE  = "r:expiry-time=cccccccccccccccc"
		expF  = "r:expiry-time=ffffffffffffffff"
		prinP = "r:principals=dddddddddddddddd"
	)
	atoms := []string{fromA, fromB, expE, expF, prinP}
	others := []string{"g:pty", "g:agent-forwarding", "r:command=eeeeeeeeeeeeeeee", "r:restrict"}
	rng := rand.New(rand.NewSource(1))
	randLine := func() []string {
		var l []string
		switch rng.Intn(3) { // at most one from= and one expiry-time= per line
		case 1:
			l = append(l, fromA)
		case 2:
			l = append(l, fromB)
		}
		switch rng.Intn(3) {
		case 1:
			l = append(l, expE)
		case 2:
			l = append(l, expF)
		}
		if rng.Intn(3) == 0 {
			l = append(l, prinP)
		}
		for _, o := range others {
			if rng.Intn(2) == 0 {
				l = append(l, o)
			}
		}
		sort.Strings(l)
		return l
	}
	randLines := func() [][]string {
		n := rng.Intn(4)
		out := make([][]string, 0, n)
		seen := map[string]bool{}
		for i := 0; i < n; i++ {
			l := randLine()
			if !seen[joinLine(l)] { // stored lists keep distinct lines
				seen[joinLine(l)] = true
				out = append(out, l)
			}
		}
		return out
	}
	holds := func(l []string, truth map[string]bool) bool {
		for _, tok := range l {
			for _, a := range atoms {
				if tok == a && !truth[a] {
					return false
				}
			}
		}
		return true
	}
	first := func(lines [][]string, truth map[string]bool) ([]string, bool) {
		for _, l := range lines {
			if holds(l, truth) {
				return l, true
			}
		}
		return nil, false
	}
	refWidened := func(before, after [][]string) bool {
		for mask := 0; mask < 1<<len(atoms); mask++ {
			truth := map[string]bool{}
			for i, a := range atoms {
				truth[a] = mask&(1<<i) != 0
			}
			b, bok := first(before, truth)
			a, aok := first(after, truth)
			if !aok {
				continue
			}
			if !bok || !lineNoWider(a, b) {
				return true
			}
		}
		return false
	}
	var refWide, bothNarrow int
	for iter := 0; iter < 200000; iter++ {
		before, after := randLines(), randLines()
		changed, widened := keyLinesChange(before, after)
		if !refWidened(before, after) {
			if changed && !widened {
				bothNarrow++
			}
			continue
		}
		refWide++
		if !widened {
			t.Fatalf("missed widening:\nbefore %v\nafter  %v", before, after)
		}
	}
	// Not vacuous: the reference finds widenings, and the model still
	// reports narrowings where the reference finds none.
	if refWide < 1000 || bothNarrow < 1000 {
		t.Fatalf("too few cases: %d widenings, %d narrowings", refWide, bothNarrow)
	}
}
