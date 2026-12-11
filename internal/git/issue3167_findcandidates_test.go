package git

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	ignore "github.com/sabhiram/go-gitignore"
)

// Regression for #3167: session creation walked the whole checkout whenever
// .worktreeinclude existed (82s on a checkout with millions of ignored
// entries). findCandidates must walk only the static roots of the patterns it
// is given. The matcher below is deliberately wider than the patterns (it
// would accept ".claude" at any depth), so any directory outside the pattern
// roots that gets walked shows up as an extra candidate.
func TestRegression_Issue3167_FindCandidatesWalksOnlyPatternRoots(t *testing.T) {
	repo := t.TempDir()
	for _, p := range []string{
		"pkg/.claude/rules/personal/a.md",
		"other/.claude/rules/personal/b.md",
		"deep/er/.claude/c.md",
	} {
		full := filepath.Join(repo, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wide := ignore.CompileIgnoreLines(".claude")

	tests := []struct {
		name     string
		patterns []string
		want     []string
	}{
		{"single narrow root", []string{"/pkg/.claude/"}, []string{"pkg/.claude"}},
		{"two disjoint roots", []string{"/pkg/.claude/", "/deep/er/.claude/"}, []string{"deep/er/.claude", "pkg/.claude"}},
		{"nested root does not widen", []string{"/pkg/.claude/", "/pkg/.claude/rules/"}, []string{"pkg/.claude"}},
		{"glob in first segment forces a full walk", []string{"*/.claude/"}, []string{"deep/er/.claude", "other/.claude", "pkg/.claude"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := findCandidates(repo, tc.patterns, wide)
			if err != nil {
				t.Fatal(err)
			}
			sort.Strings(got)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("findCandidates(%v) = %v, want %v", tc.patterns, got, tc.want)
			}
		})
	}
}
