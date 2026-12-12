package ui

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Regression for #1397: in headless (`web --no-tui`) mode the Home's in-memory
// registry is empty, so every WebMutator mutation must hydrate from storage
// first. The original tests only covered delete and create-group; this runs the
// whole class of mutators against a pre-existing session and group, and checks
// both that the call succeeds and that pre-existing rows survive in storage.
func TestRegression_Issue1397_HeadlessEveryMutatorHydrates(t *testing.T) {
	const sid1, sid2 = "issue1397-all-001", "issue1397-all-002"
	cases := []struct {
		name string
		op   func(m *WebMutator) error
	}{
		{"archive", func(m *WebMutator) error { return m.ArchiveSession(sid1) }},
		{"update_title", func(m *WebMutator) error {
			_, _, err := m.UpdateSession(sid1, map[string]string{session.FieldTitle: "renamed-1397"})
			return err
		}},
		{"move_to_group", func(m *WebMutator) error {
			_, _, err := m.MoveSessionToGroup(sid1, "existing-grp")
			return err
		}},
		{"rename_group", func(m *WebMutator) error {
			_, err := m.RenameGroup("existing-grp", "renamed-grp")
			return err
		}},
		{"delete_group", func(m *WebMutator) error { return m.DeleteGroup("existing-grp") }},
		{"create_subgroup", func(m *WebMutator) error {
			_, err := m.CreateGroup("child", "existing-grp")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, storage := newHeadlessHomeForTest(t, "_test_1397_all_"+tc.name)
			s1 := seedSession(t, storage, nil, sid1, "one")
			all := []*session.Instance{s1, seedSession(t, storage, []*session.Instance{s1}, sid2, "two")}
			tree := session.NewGroupTree(all)
			tree.CreateGroup("existing-grp")
			if err := storage.SaveWithGroups(all, tree); err != nil {
				t.Fatalf("seed groups: %v", err)
			}
			if len(h.instanceByID) != 0 {
				t.Fatalf("precondition: headless Home must start empty")
			}

			if err := tc.op(NewWebMutator(h)); err != nil {
				t.Fatalf("%s on pre-existing data must succeed in headless mode, got: %v", tc.name, err)
			}
			got, _, err := storage.LoadWithGroups()
			if err != nil {
				t.Fatalf("reload: %v", err)
			}
			if len(got) != 2 {
				t.Fatalf("%s lost sessions: want 2 rows, got %d", tc.name, len(got))
			}
		})
	}
}
