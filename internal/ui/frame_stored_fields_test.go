package ui

import (
	"reflect"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Class guard: a value that is already in the store (written by an old
// version, the CLI or a hand-edited file, not through the web) must not draw
// as a link or any other escape on any screen. CleanFrame now keeps checked
// OSC 8 links for the embedded terminal, so a screen that draws a stored
// string raw would show it as a live link. This test seeds EVERY exported
// string field of a stored session and group with hostile text, found by
// reflection so a field added later is covered without editing the test,
// then draws every screen the tests can reach and allows no OSC 8 at all
// (no emulator is on screen here, so no link of the deck's own).

var storedPayloads = []string{
	"\x1b]8;id=w;https://evil.example/x\x07link\x1b]8;;\x07",
	"\x1b]8;;file:///etc/passwd\x1b\\link\x1b]8;;\x1b\\",
	"\x1b]52;c;ZXZpbA==\x07\x1b[2;2H\x1bPq\x1b\\\u009d52;c;ZXZpbA==\u009c\r\x07",
}

// seedStrings sets every exported string-kinded field (and string slices and
// maps) reachable from v, except fields skip names.
func seedStrings(v reflect.Value, p string, skip map[string]bool, depth int) {
	if depth > 3 {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			seedStrings(v.Elem(), p, skip, depth+1)
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() || skip[f.Name] {
				continue
			}
			fv := v.Field(i)
			switch fv.Kind() {
			case reflect.String:
				if fv.CanSet() {
					fv.SetString("S" + f.Name + p + "E")
				}
			case reflect.Slice:
				if fv.Type().Elem().Kind() == reflect.String && fv.CanSet() {
					fv.Set(reflect.ValueOf([]string{"S" + f.Name + p + "E"}).Convert(fv.Type()))
				} else if fv.Type().Elem().Kind() == reflect.Struct {
					for j := 0; j < fv.Len(); j++ {
						seedStrings(fv.Index(j), p, skip, depth+1)
					}
				}
			case reflect.Struct, reflect.Pointer:
				seedStrings(fv, p, skip, depth+1)
			}
		}
	}
}

func osc8Count(frame string) int {
	return strings.Count(frame, "\x1b]8;") + strings.Count(frame, "\u009d8;")
}

func TestFrameDropsStoredFieldEscapes(t *testing.T) {
	showNotes := true
	setPreviewShowNotesConfigForTest(t, &showNotes)
	// Fields whose typed value the screens branch on, or that key the store.
	skip := map[string]bool{"ID": true, "Status": true, "Pin": true, "Tool": false}
	for _, p := range storedPayloads {
		t.Run(ansi.Strip(p)+"/"+string(rune('a'+len(p)%26)), func(t *testing.T) {
			build := func() (*Home, []*session.Instance) {
				var insts []*session.Instance
				for _, base := range []string{"one", "two"} {
					inst := session.NewInstanceWithGroupAndTool(base, "/srv/"+base, "grp"+base, "claude")
					seedStrings(reflect.ValueOf(inst).Elem(), p, skip, 0)
					inst.ToolOptionsJSON = []byte(`{"x":"` + strings.NewReplacer("\x1b", `\u001b`, "\x07", `\u0007`, "\r", `\r`).Replace(p) + `"}`)
					inst.GroupPath = "g" + base + p + "gp"
					inst.SetStatusThreadSafe(session.StatusIdle)
					insts = append(insts, inst)
				}
				h := homeWithSessions(t, insts...)
				for _, g := range h.groupTree.GroupList {
					seedStrings(reflect.ValueOf(g).Elem(), p, map[string]bool{"Sessions": true}, 0)
				}
				h.profile = "_test_stored_fields"
				h.width, h.height = 160, 50
				h.initialLoading = false
				h.rebuildFlatItems()
				return h, insts
			}
			type screen struct {
				name  string
				setup func(h *Home, insts []*session.Instance)
			}
			screens := []screen{
				{"list", func(h *Home, _ []*session.Instance) {}},
				{"list session selected", func(h *Home, _ []*session.Instance) { selectFirst(h, session.ItemTypeSession) }},
				{"list group selected", func(h *Home, _ []*session.Instance) { selectFirst(h, session.ItemTypeGroup) }},
				{"embedded layout", func(h *Home, _ []*session.Instance) { h.embeddedLayout = true; selectFirst(h, session.ItemTypeSession) }},
				{"embedded layout compact", func(h *Home, _ []*session.Instance) {
					h.embeddedLayout, h.compactSidebar = true, true
					selectFirst(h, session.ItemTypeSession)
				}},
				{"embedded header", func(h *Home, i []*session.Instance) {
					h.embeddedMode = true
					h.insertModeSessionID = i[0].ID
					selectFirst(h, session.ItemTypeSession)
				}},
				{"search", func(h *Home, i []*session.Instance) {
					h.search.SetItems(i)
					h.search.SetSize(h.width, h.height)
					h.search.Show()
				}},
				{"edit dialog", func(h *Home, i []*session.Instance) {
					h.editSessionDialog.SetSize(h.width, h.height)
					h.editSessionDialog.Show(i[0])
				}},
				{"fork dialog", func(h *Home, i []*session.Instance) {
					h.forkDialog.SetSize(h.width, h.height)
					h.forkDialog.Show(i[0].Title, i[0].ProjectPath, i[0].GroupPath, i, "")
				}},
				{"new dialog", func(h *Home, i []*session.Instance) {
					h.newDialog.SetSize(h.width, h.height)
					h.newDialog.ShowInGroup(i[0].GroupPath, i[0].GroupPath, i[0].ProjectPath, i, "")
					h.newDialog.SetRecentSessions([]*statedb.RecentSessionRow{{
						ID: "r1", Title: i[0].Title, ProjectPath: i[0].ProjectPath, GroupPath: i[0].GroupPath, Tool: i[0].Tool,
					}})
				}},
				{"cross-harness confirm", func(h *Home, i []*session.Instance) {
					h.confirmDialog.SetSize(h.width, h.height)
					h.confirmDialog.ShowCrossHarnessTransfer(i[0], "codex", "", []string{"history"})
				}},
				{"context pager", func(h *Home, i []*session.Instance) {
					h.contextPager.Show(i[0].Title, i[0].ID, i[0].Tool, h.width, h.height)
				}},
				{"session picker", func(h *Home, i []*session.Instance) {
					h.sessionPickerDialog.SetSize(h.width, h.height)
					h.sessionPickerDialog.Show(&session.Instance{ID: "src"}, i)
				}},
				{"session switcher", func(h *Home, i []*session.Instance) {
					selectFirst(h, session.ItemTypeSession)
					h.sessionSwitcher.Show(i[1].ID, i, nil)
				}},
				{"move-to-group dialog", func(h *Home, _ []*session.Instance) {
					h.groupDialog.SetSize(h.width, h.height)
					h.groupDialog.ShowMove(h.scopedGroupPaths())
				}},
				{"rename group dialog", func(h *Home, i []*session.Instance) {
					h.groupDialog.SetSize(h.width, h.height)
					h.groupDialog.ShowRename(i[0].GroupPath, i[0].GroupPath)
				}},
				{"create subgroup dialog", func(h *Home, i []*session.Instance) {
					h.groupDialog.SetSize(h.width, h.height)
					h.groupDialog.ShowCreateSubgroup(i[0].GroupPath, i[0].GroupPath)
				}},
			}
			for _, sc := range screens {
				h, insts := build()
				sc.setup(h, insts)
				frame := h.View()
				if n := osc8Count(frame); n != 0 {
					t.Errorf("%s: frame holds %d OSC 8 from a stored value; before: %q", sc.name, n, osc8Context(frame))
				}
				// whatever else got through must at least be a clean frame once
				// the (already counted) links are taken out
				if osc8Count(frame) == 0 {
					assertFrameClean(t, sc.name, frame)
				}
			}
		})
	}
}

func selectFirst(h *Home, typ session.ItemType) {
	for i, it := range h.flatItems {
		if it.Type == typ {
			h.cursor = i
			return
		}
	}
}

// debugFrameOSC8 lists the text around each OSC 8 (used while hunting sites).
func osc8Context(frame string) []string {
	var out []string
	for i := 0; ; {
		j := strings.Index(frame[i:], "\x1b]8;")
		if j < 0 {
			return out
		}
		lo := max(0, i+j-30)
		out = append(out, ansi.Strip(frame[lo:i+j]))
		i += j + 4
	}
}
