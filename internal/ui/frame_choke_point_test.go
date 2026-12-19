package ui

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// The frame choke point: Home.View passes every frame through
// termtext.CleanFrame, and only then adds the escapes the deck itself needs.
// These tests put hostile text in every field a web client can set (title,
// tool, notes, group path, project path, extra args and channels), the way
// POST /api/sessions, PATCH /api/sessions/{id} and POST .../move store it, then
// draw every screen, overlay, dialog, footer and embedded header they can
// reach through Home.View, and check the final frame for anything but text,
// newlines, tabs and the deck's own escapes.

// framePayloads: OSC 52 clipboard write, OSC 8 links, CSI cursor move, DCS,
// C1 OSC (UTF-8), a bare ESC, BEL, the C1 CSI and CR.
var framePayloads = []string{
	"\x1b]52;c;ZXZpbA==\x07",
	"\x1b]8;;http://evil.example\x1b\\link\x1b]8;;\x1b\\",
	// a link in exactly the form CleanFrame keeps: only the draw-time
	// cleaning of web-set text stops it, so this proves that cleaning
	"\x1b]8;id=w;https://evil.example/x\x07link\x1b]8;;\x07",
	"\x1b[2;2H",
	"\x1bPq#0;2;0;0;0\x1b\\",
	"\u009d52;c;ZXZpbA==\u009c",
	"\x1b",
	"\x07",
	"\u009b2J",
	"\r",
}

// ownFrameEscapes are the escapes the deck adds to a frame after the filter:
// SGR, the scroll-region reset, per-row DECAWM off/on, erase to end of line.
var ownFrameEscapes = regexp.MustCompile(`\x1b\[[0-9;:]*m|\x1b\[r|\x1b\[\?7[lh]|\x1b\[K`)

// assertFrameClean fails when frame holds any control or escape the deck
// does not emit itself.
func assertFrameClean(t *testing.T, what, frame string) {
	t.Helper()
	rest := ownFrameEscapes.ReplaceAllString(frame, "")
	for i := 0; i < len(rest); {
		r, size := utf8.DecodeRuneInString(rest[i:])
		bad := r == utf8.RuneError && size == 1 ||
			r == 0x1b || r == 0x7f || (r < 0x20 && r != '\n' && r != '\t') || (r >= 0x80 && r <= 0x9f)
		if bad {
			lo, hi := max(0, i-40), min(len(rest), i+40)
			t.Fatalf("%s: frame holds %q at byte %d: ...%q...", what, rest[i:i+size], i, rest[lo:hi])
		}
		i += size
	}
}

// frameText is the frame as a reader sees it.
func frameText(frame string) string { return ansi.Strip(frame) }

type hostileDeck struct {
	h                        *Home
	created, patched, moved  *session.Instance
	createdTool, patchedTool string
	createdGroup, movedGroup string
	createdPath              string
	all                      []*session.Instance
}

// newHostileDeck builds a Home holding three sessions whose web-settable
// fields carry p: one shaped by POST create, one edited by PATCH, one moved
// by POST move.
func newHostileDeck(t *testing.T, p string) *hostileDeck {
	t.Helper()
	d := &hostileDeck{}
	d.createdTool = "ctool" + p + "t"
	d.createdGroup = "cgrp" + p + "g"
	d.createdPath = "/srv/cpath" + p + "x"

	// POST /api/sessions: WebMutator.CreateSession builds the instance like
	// this (then starts it, which needs a live tmux and is not done here).
	created := session.NewInstanceWithGroupAndTool("Cre"+p+"ated", d.createdPath, d.createdGroup, d.createdTool)
	created.Command = d.createdTool
	created.Notes = "cnote" + p + "n"
	patched := session.NewInstanceWithGroupAndTool("plain", "/srv/ppath", "pgrp", "claude")
	moved := session.NewInstanceWithGroupAndTool("mover", "/srv/mpath", "mgrp0", "shell")
	for _, inst := range []*session.Instance{created, patched, moved} {
		inst.SetStatusThreadSafe(session.StatusIdle)
	}
	d.created, d.patched, d.moved = created, patched, moved
	d.all = []*session.Instance{created, patched, moved}

	h := homeWithSessions(t, d.all...)
	h.profile = "_test_frame_choke"
	h.width, h.height = 160, 50
	h.initialLoading = false
	d.h = h
	m := NewWebMutator(h)

	// PATCH /api/sessions/{id}: the web handler maps the body to these
	// fields and calls UpdateSession.
	d.patchedTool = "ptool" + p + "t"
	for _, f := range []struct{ field, value string }{
		{session.FieldTitle, "Pat" + p + "ched"},
		{session.FieldNotes, "pnote" + p + "n\nline2"},
		{session.FieldTool, d.patchedTool},
		{session.FieldExtraArgs, "--pa" + p + "x"},
		{session.FieldChannels, "plugin:pch" + p + "c"},
	} {
		_, _, err := m.UpdateSession(patched.ID, map[string]string{f.field: f.value})
		if err != nil && (f.field == session.FieldTool || f.field == session.FieldNotes) {
			t.Fatalf("PATCH %s: %v", f.field, err)
		}
	}
	if !strings.Contains(patched.Tool, p) {
		t.Fatalf("PATCH did not store the tool raw: %q", patched.Tool)
	}

	// POST /api/sessions/{id}/move.
	d.movedGroup = "mgrp" + p + "m"
	if _, _, err := m.MoveSessionToGroup(moved.ID, d.movedGroup); err != nil {
		t.Fatalf("move: %v", err)
	}
	h.rebuildFlatItems()
	return d
}

// selectItem puts the cursor on the first flat item match accepts.
func (d *hostileDeck) selectItem(t *testing.T, match func(session.Item) bool) {
	t.Helper()
	for i, it := range d.h.flatItems {
		if match(it) {
			d.h.cursor = i
			return
		}
	}
	t.Fatalf("item not in flatItems (%d items)", len(d.h.flatItems))
}

func (d *hostileDeck) selectSession(t *testing.T, inst *session.Instance) {
	d.selectItem(t, func(it session.Item) bool { return it.Type == session.ItemTypeSession && it.Session == inst })
}

func TestFrameChokePointDropsWebSetEscapes(t *testing.T) {
	showNotes := true
	setPreviewShowNotesConfigForTest(t, &showNotes)
	for _, p := range framePayloads {
		t.Run(fmt.Sprintf("%q", p), func(t *testing.T) {
			// Markers prove a screen drew the hostile field; a path payload
			// with "/" (OSC 8) changes the base name, so markers are checked
			// for the payloads without one.
			markers := !strings.Contains(p, "/")

			type screen struct {
				name  string
				setup func(d *hostileDeck)
				want  func(d *hostileDeck) []string
			}
			screens := []screen{
				{"list+preview created", func(d *hostileDeck) { d.selectSession(t, d.created) },
					func(*hostileDeck) []string { return []string{"Cre", "cnote", "ctool"} }},
				{"list+preview patched", func(d *hostileDeck) { d.selectSession(t, d.patched) },
					func(*hostileDeck) []string { return []string{"Pat", "pnote", "ptool"} }},
				{"list+preview moved", func(d *hostileDeck) { d.selectSession(t, d.moved) },
					func(*hostileDeck) []string { return []string{"mover", "mgrp"} }},
				{"group preview", func(d *hostileDeck) {
					d.selectItem(t, func(it session.Item) bool {
						return it.Type == session.ItemTypeGroup && it.Group != nil && it.Group.Path == d.created.GroupPath
					})
				}, func(*hostileDeck) []string { return []string{"cgrp", "ctool"} }},
				{"embedded header", func(d *hostileDeck) {
					d.selectSession(t, d.patched)
					d.h.embeddedMode = true
					d.h.insertModeSessionID = d.patched.ID
				}, func(*hostileDeck) []string { return []string{"ptool", "Ctrl+Q detach"} }},
				{"error footer", func(d *hostileDeck) {
					d.h.err = fmt.Errorf("session cannot be forked for tool %s", d.patchedTool)
					d.h.errTime = time.Now()
				}, func(*hostileDeck) []string { return []string{"cannot be forked", "ptool"} }},
				{"search", func(d *hostileDeck) {
					d.h.search.SetItems(d.all)
					d.h.search.SetSize(d.h.width, d.h.height)
					d.h.search.Show()
				}, func(*hostileDeck) []string { return []string{"ctool", "cgrp", "cpath", "mgrp"} }},
				{"edit dialog created", func(d *hostileDeck) {
					d.h.editSessionDialog.SetSize(d.h.width, d.h.height)
					d.h.editSessionDialog.Show(d.created)
				}, func(*hostileDeck) []string { return []string{"in group: cgrp"} }},
				{"edit dialog patched", func(d *hostileDeck) {
					d.h.editSessionDialog.SetSize(d.h.width, d.h.height)
					d.h.editSessionDialog.Show(d.patched)
				}, nil},
				{"fork dialog", func(d *hostileDeck) {
					d.h.forkDialog.SetSize(d.h.width, d.h.height)
					d.h.forkDialog.Show(d.created.Title, d.created.ProjectPath, d.created.GroupPath, d.all, "")
				}, func(*hostileDeck) []string { return []string{"cpath"} }},
				{"new dialog", func(d *hostileDeck) {
					d.h.newDialog.SetSize(d.h.width, d.h.height)
					d.h.newDialog.ShowInGroup(d.created.GroupPath, d.created.GroupPath, d.created.ProjectPath, d.all, "")
					d.h.newDialog.SetRecentSessions([]*statedb.RecentSessionRow{{
						ID: "r1", Title: "recent", ProjectPath: d.createdPath, GroupPath: d.createdGroup, Tool: d.createdTool,
					}})
				}, func(*hostileDeck) []string { return []string{"in group: cgrp"} }},
				{"cross-harness confirm", func(d *hostileDeck) {
					d.h.confirmDialog.SetSize(d.h.width, d.h.height)
					d.h.confirmDialog.ShowCrossHarnessTransfer(d.patched, "codex", "", []string{"history"})
				}, func(*hostileDeck) []string { return []string{"ptool"} }},
				{"context pager", func(d *hostileDeck) {
					d.h.contextPager.Show(d.patched.Title, d.patched.ID, d.patchedTool, d.h.width, d.h.height)
				}, func(*hostileDeck) []string { return []string{"ptool"} }},
				{"session picker", func(d *hostileDeck) {
					d.h.sessionPickerDialog.SetSize(d.h.width, d.h.height)
					d.h.sessionPickerDialog.Show(&session.Instance{ID: "src"}, d.all)
				}, func(*hostileDeck) []string { return []string{"ctool"} }},
				{"session switcher", func(d *hostileDeck) {
					d.selectSession(t, d.moved)
					if !d.h.sessionSwitcher.Show(d.moved.ID, d.all, nil) {
						t.Fatal("switcher not shown")
					}
				}, func(*hostileDeck) []string { return []string{"ptool"} }},
			}
			for _, sc := range screens {
				d := newHostileDeck(t, p)
				sc.setup(d)
				frame := d.h.View()
				assertFrameClean(t, sc.name, frame)
				if markers && sc.want != nil {
					text := frameText(frame)
					for _, w := range sc.want(d) {
						if !strings.Contains(text, w) {
							t.Errorf("%s: %q not drawn (vacuous screen)", sc.name, w)
							_ = text
						}
					}
				}
			}
		})
	}
}

// The escapes the deck needs beyond SGR are added after the filter, so data
// cannot add one: a tool name made of exactly those escapes leaves one DECAWM
// pair per row and one scroll-region reset, as a clean frame has.
func TestFrameOwnEscapesComeOnlyFromRenderer(t *testing.T) {
	own := "\x1b[?7l\x1b[?7h\x1b[K\x1b[r"
	d := newHostileDeck(t, own)
	d.selectSession(t, d.patched)
	frame := d.h.View()
	if got := strings.Count(frame, "\x1b[?7l"); got != d.h.height {
		t.Fatalf("DECAWM off %d times, want one per row (%d)", got, d.h.height)
	}
	if got := strings.Count(frame, "\x1b[?7h"); got != d.h.height {
		t.Fatalf("DECAWM on %d times, want one per row (%d)", got, d.h.height)
	}
	if got := strings.Count(frame, "\x1b[r"); got != 1 || !strings.HasPrefix(frame, "\x1b[r") {
		t.Fatalf("scroll-region reset %d times (want 1, at the start)", got)
	}
	if !strings.Contains(frameText(frame), "ptool") {
		t.Fatalf("tool not drawn: %s", frameText(frame))
	}
}

// BenchmarkHomeViewFrame measures one full main-screen frame (list, preview,
// footer) of a deck with 40 sessions, for allocs/frame.
func BenchmarkHomeViewFrame(b *testing.B) {
	instances := make([]*session.Instance, 0, 40)
	for i := 0; i < 40; i++ {
		inst := session.NewInstanceWithGroupAndTool(fmt.Sprintf("session %02d", i), fmt.Sprintf("/srv/p%02d", i), fmt.Sprintf("g%d", i%5), "claude")
		inst.Notes = "some notes\nsecond line"
		instances = append(instances, inst)
	}
	h := NewHome()
	h.width, h.height = 160, 50
	h.initialLoading = false
	h.storage = nil
	h.instancesMu.Lock()
	h.instances = instances
	for _, inst := range instances {
		h.instanceByID[inst.ID] = inst
	}
	h.instancesMu.Unlock()
	h.groupTree = session.NewGroupTree(instances)
	h.rebuildFlatItems()
	h.cursor = 3
	_ = h.View()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = h.View()
	}
}
