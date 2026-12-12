package session

import (
	"sort"
	"testing"
)

// Regression for #1357: `add -g work/bar` created the correct nested group
// work/bar AND a phantom flat top-level group work-bar, because the group was
// created through CreateGroup, whose sanitizer rewrites "/" to "-". The
// session-creation entry point (EnsureGroupForNewSession, used by add, launch
// and fork) must create every level of a nested path and nothing else.
func TestRegression_Issue1357_EnsureGroupForNewSessionNeverFlattensNestedPath(t *testing.T) {
	cases := []struct {
		path string
		want []string
	}{
		{"work/bar", []string{"work", "work/bar"}},
		{"a/b/c", []string{"a", "a/b", "a/b/c"}},
		{"team/sub-group", []string{"team", "team/sub-group"}},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			// A tree that does not yet contain the group, as when the
			// creation path resolves the group before the session lands.
			tree := NewGroupTreeWithGroups(nil, nil)
			inst := NewInstanceWithGroupAndTool("s", t.TempDir(), tc.path, "claude")

			leaf := tree.EnsureGroupForNewSession(inst, tc.path)
			if leaf == nil || leaf.Path != tc.path {
				t.Fatalf("leaf = %+v, want path %q", leaf, tc.path)
			}

			var got []string
			for p := range tree.Groups {
				if p == DefaultGroupPath {
					continue
				}
				got = append(got, p)
			}
			sort.Strings(got)
			want := append([]string(nil), tc.want...)
			sort.Strings(want)
			if len(got) != len(want) {
				t.Fatalf("groups = %v, want exactly %v (phantom flat group?)", got, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("groups = %v, want exactly %v (phantom flat group?)", got, want)
				}
			}
		})
	}
}
