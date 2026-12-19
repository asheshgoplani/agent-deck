package session

import (
	"testing"
	"time"
)

// A selector may intentionally name an older conversation. A previous run's
// exclusion list must not veto that choice, even across a save and reload.
func TestIssue3631ExplicitLaunch(t *testing.T) {
	for _, prior := range []string{"new", "unbound", "cleared"} {
		t.Run(prior, func(t *testing.T) {
			home, work, data := issue3622Setup(t)
			issue3622StubAgy(t, home, work, data)
			store := issue3622UseStorage(t)
			inst := NewInstanceWithGroupAndTool("explicit-"+prior, work, "default", "antigravity")
			t.Cleanup(func() { _ = inst.Kill() })
			inst.Command = "agy"
			save := func() {
				t.Helper()
				if err := store.SaveWithGroups([]*Instance{inst}, nil); err != nil {
					t.Fatal(err)
				}
			}
			reload := func() *Instance { return issue3622Reload(t, store, inst.ID) }
			save()
			if prior != "new" {
				if err := inst.Start(); err != nil {
					t.Fatal(err)
				}
				if err := inst.Kill(); err != nil {
					t.Fatal(err)
				}
				if prior == "cleared" {
					if _, _, err := SetField(inst, FieldAntigravitySessionID, "", nil); err != nil {
						t.Fatal(err)
					}
				}
				save()
				inst = reload()
				if inst.AntigravitySessionID != "" {
					t.Fatal("expected an unbound previous run")
				}
			}
			if _, _, err := SetField(inst, FieldCommand, "agy --conversation conv-alpha", nil); err != nil {
				t.Fatal(err)
			}
			save()
			inst = reload()
			if err := inst.Start(); err != nil {
				t.Fatal(err)
			}
			save()
			if got := inst.SyncAntigravitySessionID(); got != "conv-alpha" {
				t.Errorf("launch bound %q", got)
			}
			if got := reload().SyncAntigravitySessionID(); got != "conv-alpha" {
				t.Errorf("reload bound %q", got)
			}
			if got := reload().AntigravitySessionID; got != "conv-alpha" {
				t.Errorf("stored binding = %q", got)
			}
			links, err := store.GetDB().ListSessionLinks(inst.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, link := range links {
				if link.Harness == "antigravity" && link.Authoritative && link.NativeID == "conv-alpha" {
					return
				}
			}
			t.Error("missing authoritative link to selected conversation")
		})
	}
}

// Two processes can both pass the ownership scan before either commits.
// Exercise the last step of that interleaving deterministically.
func TestIssue3631CompetingDiscovery(t *testing.T) {
	_, work, _ := issue3622Setup(t)
	store := issue3622UseStorage(t)
	first := NewInstanceWithGroupAndTool("first", work, "default", "antigravity")
	second := NewInstanceWithGroupAndTool("second", work, "default", "antigravity")
	for _, inst := range []*Instance{first, second} {
		inst.Command = "agy"
		inst.captureAntigravitySpawnSnapshot()
	}
	if err := store.SaveWithGroups([]*Instance{first, second}, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.GetDB().WriteAntigravitySessionBinding(first.ID, "conv-live", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := second.bindAntigravityConversation("conv-live"); got != "" {
		t.Errorf("second owner = %q", got)
	}
	if got := issue3622Reload(t, store, second.ID).AntigravitySessionID; got != "" {
		t.Errorf("second row bound %q", got)
	}
}

// A process that read an explicit selector must not revive it when the
// operator changes the command, sets an ID, or clears it before the claim.
func TestIssue3631StaleSelector(t *testing.T) {
	for _, tc := range []struct{ action, want string }{
		{"command", ""}, {"set", "conv-wanted"}, {"clear", ""},
	} {
		t.Run(tc.action, func(t *testing.T) {
			_, work, _ := issue3622Setup(t)
			store := issue3622UseStorage(t)
			inst := NewInstanceWithGroupAndTool("selector", work, "default", "antigravity")
			inst.Command = "agy --conversation=conv-alpha"
			if err := store.SaveWithGroups([]*Instance{inst}, nil); err != nil {
				t.Fatal(err)
			}
			watcher := issue3622Reload(t, store, inst.ID)
			field, value := FieldAntigravitySessionID, tc.want
			if tc.action == "command" {
				field, value = FieldCommand, "agy --conversation conv-other"
			}
			if _, _, err := SetField(inst, field, value, nil); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveWithGroups([]*Instance{inst}, nil); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if got := watcher.SyncAntigravitySessionID(); got != tc.want {
					t.Errorf("watcher bound %q, want %q", got, tc.want)
				}
			}
			if got := issue3622Reload(t, store, inst.ID).AntigravitySessionID; got != tc.want {
				t.Errorf("stored binding = %q, want %q", got, tc.want)
			}
		})
	}
}

// A launch can span another process's edit. Even an explicit selector
// cannot overwrite a set or clear that committed while tmux was starting.
func TestIssue3631SelectionDuringSpawn(t *testing.T) {
	for _, tc := range []struct{ action, want string }{
		{"unchanged", "conv-alpha"}, {"set", "conv-wanted"}, {"clear", ""},
	} {
		t.Run(tc.action, func(t *testing.T) {
			_, work, _ := issue3622Setup(t)
			store := issue3622UseStorage(t)
			inst := NewInstanceWithGroupAndTool("launch", work, "default", "antigravity")
			inst.Command = "agy"
			inst.captureAntigravitySpawnSnapshot()
			inst.Wrapper = "{command} --conversation=conv-alpha"
			if err := store.SaveWithGroups([]*Instance{inst}, nil); err != nil {
				t.Fatal(err)
			}
			selection := inst.captureAntigravitySpawnSnapshot()
			editor := issue3622Reload(t, store, inst.ID)
			if selection == nil || editor.AntigravitySessionID != "" {
				t.Fatal("expected a pending selection until spawn succeeds")
			}
			if tc.action != "unchanged" {
				if _, _, err := SetField(editor, FieldAntigravitySessionID, tc.want, nil); err != nil {
					t.Fatal(err)
				}
				if err := store.SaveWithGroups([]*Instance{editor}, nil); err != nil {
					t.Fatal(err)
				}
			}
			inst.commitAntigravitySelection(selection)
			if got := inst.SyncAntigravitySessionID(); got != tc.want {
				t.Errorf("launcher bound %q, want %q", got, tc.want)
			}
			if got := issue3622Reload(t, store, inst.ID).AntigravitySessionID; got != tc.want {
				t.Errorf("stored binding = %q, want %q", got, tc.want)
			}
		})
	}
}
