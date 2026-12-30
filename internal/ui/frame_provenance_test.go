package ui

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Link provenance guard. The frame filter keeps an OSC 8 link only if the
// deck's own pane renderer tagged it (termtext.TagLinks, a per-process
// secret), so NO text from the store, the web, a remote or an agent may draw
// as a link on any screen, whether or not its draw site cleans it. These
// tests seed every string the TUI loads with links (one in the plain form,
// one guessing a tag, one ended by ST) and draw every screen and dialog for
// every tool and status: no OSC 8 at all may reach the frame (no emulator is
// on screen here). They draw from two sources: every string reachable in the
// in-memory session (exported and the listed unexported fields, nil nested
// structs allocated), and a real store round trip (every text column and
// every string inside tool_data overwritten with SQL, then loaded the way
// the TUI loads). A required list makes sure the risky fields really are
// drawn, so a screen that stops drawing them cannot make the test pass.

const provP = "\x1b]8;id=w;https://evil.example/x\x07link\x1b]8;;\x07" +
	"\x1b]8;deckp=AAAAAAAAAAAAAAAAAAAAAAAAAA:id=g;https://evil.example/guess\x07guess\x1b]8;;\x07" +
	"\x1b]8;;file:///etc/passwd\x1b\\st\x1b]8;;\x1b\\"

var provUnexported = map[string]bool{"autoNameDescription": true, "observedTool": true, "hookEvent": true,
	"cachedPrompt": true, "conductorRecoveryWarning": true, "firstMessageWarning": true, "restartReason": true}

// provSeed sets every string / []string / map[string]string reachable, exported
// or (listed) unexported, allocating nil struct pointers on the way.
func provSeed(v reflect.Value, skip map[string]bool, depth int, seeded map[string]bool) {
	if depth > 4 {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			if v.CanSet() && v.Type().Elem().Kind() == reflect.Struct && v.Type().Elem().PkgPath() == "github.com/asheshgoplani/agent-deck/internal/session" {
				v.Set(reflect.New(v.Type().Elem()))
			} else {
				return
			}
		}
		provSeed(v.Elem(), skip, depth+1, seeded)
	case reflect.Struct:
		t := v.Type()
		if t.PkgPath() != "github.com/asheshgoplani/agent-deck/internal/session" {
			return
		}
		for i := 0; i < v.NumField(); i++ {
			f := t.Field(i)
			if skip[f.Name] {
				continue
			}
			fv := v.Field(i)
			if !f.IsExported() {
				if !provUnexported[f.Name] || fv.Kind() != reflect.String {
					continue
				}
				fv = reflect.NewAt(fv.Type(), unsafe.Pointer(fv.UnsafeAddr())).Elem()
			}
			val := "[[" + f.Name + "]]" + provP + "E"
			switch fv.Kind() {
			case reflect.String:
				fv.SetString(val)
				seeded[f.Name] = true
			case reflect.Slice:
				switch fv.Type().Elem().Kind() {
				case reflect.String:
					fv.Set(reflect.ValueOf([]string{val}).Convert(fv.Type()))
					seeded[f.Name] = true
				case reflect.Struct:
					if fv.Len() == 0 && fv.CanSet() {
						fv.Set(reflect.MakeSlice(fv.Type(), 1, 1))
					}
					for j := 0; j < fv.Len(); j++ {
						provSeed(fv.Index(j), skip, depth+1, seeded)
					}
				}
			case reflect.Map:
				if fv.Type().Key().Kind() == reflect.String && fv.Type().Elem().Kind() == reflect.String && fv.CanSet() {
					m := reflect.MakeMap(fv.Type())
					m.SetMapIndex(reflect.ValueOf(val).Convert(fv.Type().Key()), reflect.ValueOf(val).Convert(fv.Type().Elem()))
					fv.Set(m)
					seeded[f.Name] = true
				}
			case reflect.Struct, reflect.Pointer:
				provSeed(fv, skip, depth+1, seeded)
			}
		}
	}
}

type provDeck struct {
	h     *Home
	insts []*session.Instance
}

func provBuild(t *testing.T, tool string, status session.Status, deep bool, seeded map[string]bool) *provDeck {
	skip := map[string]bool{"ID": true, "Status": true, "Pin": true, "Sessions": true}
	if tool != "" {
		skip["Tool"] = true
	}
	var insts []*session.Instance
	for _, base := range []string{"one", "two"} {
		tl := tool
		if tl == "" {
			tl = "claude"
		}
		inst := session.NewInstanceWithGroupAndTool(base, "/srv/"+base, "grp"+base, tl)
		if deep {
			provSeed(reflect.ValueOf(inst), skip, 0, seeded)
		} else {
			seedStrings(reflect.ValueOf(inst).Elem(), provP, skip, 0)
		}
		opts, err := json.Marshal(map[string]string{"x": provP, "model": "[[Model]]" + provP})
		if err != nil {
			t.Fatal(err)
		}
		inst.ToolOptionsJSON = opts
		inst.GroupPath = "g" + base + provP + "gp"
		inst.SetStatusThreadSafe(status)
		insts = append(insts, inst)
	}
	h := homeWithSessions(t, insts...)
	for _, g := range h.groupTree.GroupList {
		g.Name = "[[GName]]" + provP + "E"
		g.DefaultPath = "[[GDefaultPath]]" + provP + "E"
	}
	h.profile = "_test_prov"
	h.width, h.height = 160, 50
	h.initialLoading = false
	h.rebuildFlatItems()
	return &provDeck{h, insts}
}

type provScreen struct {
	name  string
	setup func(d *provDeck)
}

func provScreens() []provScreen {
	sel := func(d *provDeck) { selectFirst(d.h, session.ItemTypeSession) }
	grp := func(d *provDeck) session.Item {
		for _, it := range d.h.flatItems {
			if it.Type == session.ItemTypeGroup {
				return it
			}
		}
		return session.Item{}
	}
	cd := func(f func(d *provDeck, c *ConfirmDialog, i *session.Instance)) func(d *provDeck) {
		return func(d *provDeck) {
			d.h.confirmDialog.SetSize(d.h.width, d.h.height)
			f(d, d.h.confirmDialog, d.insts[0])
		}
	}
	gd := func(f func(d *provDeck, g *GroupDialog, i *session.Instance)) func(d *provDeck) {
		return func(d *provDeck) {
			d.h.groupDialog.SetSize(d.h.width, d.h.height)
			f(d, d.h.groupDialog, d.insts[0])
		}
	}
	rinfo := func(i *session.Instance) session.RemoteSessionInfo {
		var r session.RemoteSessionInfo
		rv := reflect.ValueOf(&r).Elem()
		for k := 0; k < rv.NumField(); k++ {
			if rv.Field(k).Kind() == reflect.String {
				rv.Field(k).SetString("[[R" + rv.Type().Field(k).Name + "]]" + provP + "E")
			}
		}
		return r
	}
	return []provScreen{
		{"list", func(d *provDeck) {}},
		{"list session", sel},
		{"list session 2", func(d *provDeck) {
			n := 0
			for i, it := range d.h.flatItems {
				if it.Type == session.ItemTypeSession {
					n++
					if n == 2 {
						d.h.cursor = i
					}
				}
			}
		}},
		{"list group", func(d *provDeck) { selectFirst(d.h, session.ItemTypeGroup) }},
		{"narrow 80x24", func(d *provDeck) { d.h.width, d.h.height = 80, 24; sel(d) }},
		{"preview output-only", func(d *provDeck) { d.h.previewMode = PreviewModeOutput; sel(d) }},
		{"preview analytics-only", func(d *provDeck) { d.h.previewMode = PreviewModeAnalytics; sel(d) }},
		{"preview with cache", func(d *provDeck) {
			sel(d)
			for _, i := range d.insts {
				d.h.previewCache[i.ID] = "plain pane text\nline two\n"
			}
		}},
		{"embedded layout", func(d *provDeck) { d.h.embeddedLayout = true; sel(d) }},
		{"embedded compact", func(d *provDeck) { d.h.embeddedLayout, d.h.compactSidebar = true, true; sel(d) }},
		{"embedded header", func(d *provDeck) { d.h.embeddedMode = true; d.h.insertModeSessionID = d.insts[0].ID; sel(d) }},
		{"flat sidebar", func(d *provDeck) { d.h.sidebarMode = sidebarFlat; d.h.rebuildFlatItems(); sel(d) }},
		{"error footer", func(d *provDeck) {
			i := d.insts[0]
			d.h.setError(fmt.Errorf("failed %s %s %s %s %s", i.Title, i.ProjectPath, i.GroupPath, i.Notes, i.Tool))
		}},
		{"cost dashboard", func(d *provDeck) { d.h.showCostDashboard = true }},
		{"search", func(d *provDeck) {
			d.h.search.SetItems(d.insts)
			d.h.search.SetSize(d.h.width, d.h.height)
			d.h.search.Show()
		}},
		{"help", func(d *provDeck) { d.h.helpOverlay.SetSize(d.h.width, d.h.height); d.h.helpOverlay.Show() }},
		{"edit", func(d *provDeck) {
			d.h.editSessionDialog.SetSize(d.h.width, d.h.height)
			d.h.editSessionDialog.Show(d.insts[0])
		}},
		{"edit remote", func(d *provDeck) {
			d.h.editSessionDialog.SetSize(d.h.width, d.h.height)
			d.h.editSessionDialog.ShowRemote(rinfo(d.insts[0]), "[[Remote]]"+provP+"E")
		}},
		{"edit paths", func(d *provDeck) {
			d.h.editPathsDialog.SetSize(d.h.width, d.h.height)
			d.h.editPathsDialog.Show(d.insts[0], []string{d.insts[0].ProjectPath})
		}},
		{"fork", func(d *provDeck) {
			i := d.insts
			d.h.forkDialog.SetSize(d.h.width, d.h.height)
			d.h.forkDialog.Show(i[0].Title, i[0].ProjectPath, i[0].GroupPath, i, i[1].ID)
		}},
		{"new", func(d *provDeck) {
			i := d.insts
			d.h.newDialog.SetSize(d.h.width, d.h.height)
			d.h.newDialog.ShowInGroup(i[0].GroupPath, grp(d).Group.Name, i[0].ProjectPath, i, i[1].ID)
			d.h.newDialog.SetRecentSessions([]*statedb.RecentSessionRow{{
				ID: "r1", Title: i[0].Title, ProjectPath: i[0].ProjectPath, GroupPath: i[0].GroupPath, Tool: i[0].Tool,
				Command: i[0].Command, Wrapper: i[0].Wrapper,
			}})
		}},
		{"context pager", func(d *provDeck) {
			i := d.insts[0]
			d.h.contextPager.Show(i.Title, i.ID, i.Tool, d.h.width, d.h.height)
		}},
		{"scrollback pager", func(d *provDeck) {
			d.h.scrollbackPager.Show(d.insts[0].Title, d.insts[0].ID, d.h.width, d.h.height)
		}},
		{"session picker", func(d *provDeck) {
			d.h.sessionPickerDialog.SetSize(d.h.width, d.h.height)
			d.h.sessionPickerDialog.Show(&session.Instance{ID: "src"}, d.insts)
		}},
		{"session picker from hostile", func(d *provDeck) {
			d.h.sessionPickerDialog.SetSize(d.h.width, d.h.height)
			d.h.sessionPickerDialog.Show(d.insts[0], d.insts)
		}},
		{"switcher", func(d *provDeck) {
			sel(d)
			d.h.sessionSwitcher.Show(d.insts[1].ID, d.insts, map[string]string{d.insts[0].ID: d.insts[0].LatestPrompt})
		}},
		{"code block", func(d *provDeck) {
			d.h.codeBlockDialog.SetSize(d.h.width, d.h.height)
			d.h.codeBlockDialog.Show(d.insts[0].Title, []CodeBlock{{Lang: "go", Content: "x := 1"}})
		}},
		{"worktree finish", func(d *provDeck) {
			i := d.insts[0]
			d.h.worktreeFinishDialog.SetSize(d.h.width, d.h.height)
			d.h.worktreeFinishDialog.Show(i.ID, i.Title, i.WorktreeBranch, i.WorktreeRepoRoot, i.WorktreePath, "main")
		}},
		{"gemini model", func(d *provDeck) {
			d.h.geminiModelDialog.SetSize(d.h.width, d.h.height)
			d.h.geminiModelDialog.Show(d.insts[0].ID, d.insts[0].GeminiModel)
		}},
		{"prompt input", func(d *provDeck) {
			d.h.promptInputDialog.SetSize(d.h.width, d.h.height)
			d.h.promptInputDialog.Show(d.insts[0].ID, d.insts[0].Title)
		}},
		{"mcp", func(d *provDeck) {
			d.h.mcpDialog.SetSize(d.h.width, d.h.height)
			_ = d.h.mcpDialog.Show(d.insts[0].ProjectPath, d.insts[0].ID, "claude")
		}},
		{"skill", func(d *provDeck) {
			d.h.skillDialog.SetSize(d.h.width, d.h.height)
			_ = d.h.skillDialog.Show(d.insts[0].ProjectPath, d.insts[0].ID, "claude")
		}},
		{"plugin", func(d *provDeck) {
			d.h.pluginDialog.SetSize(d.h.width, d.h.height)
			_ = d.h.pluginDialog.Show(d.insts[0])
		}},
		{"triggers reverse", func(d *provDeck) {
			d.h.triggersPanel.SetSize(d.h.width, d.h.height)
			d.h.triggersPanel.ShowReverse(d.insts[0].ID, d.insts[0].Title)
		}},
		{"group move", gd(func(d *provDeck, g *GroupDialog, i *session.Instance) { g.ShowMove(d.h.scopedGroupPaths()) })},
		{"group rename", gd(func(d *provDeck, g *GroupDialog, i *session.Instance) {
			it := grp(d)
			g.ShowRename(it.Group.Path, it.Group.Name)
		})},
		{"group subgroup", gd(func(d *provDeck, g *GroupDialog, i *session.Instance) {
			it := grp(d)
			g.ShowCreateSubgroup(it.Group.Path, it.Group.Name)
		})},
		{"group create ctx", gd(func(d *provDeck, g *GroupDialog, i *session.Instance) {
			it := grp(d)
			g.ShowCreateWithContext(it.Group.Path, it.Group.Name)
		})},
		{"group create ctx root", gd(func(d *provDeck, g *GroupDialog, i *session.Instance) {
			it := grp(d)
			g.ShowCreateWithContextDefaultRoot(it.Group.Path, it.Group.Name)
		})},
		{"group create remote", gd(func(d *provDeck, g *GroupDialog, i *session.Instance) {
			it := grp(d)
			g.ShowCreateRemoteWithContext(it.Group.Path, it.Group.Name, "[[Remote]]"+provP+"E")
		})},
		{"group create remote root", gd(func(d *provDeck, g *GroupDialog, i *session.Instance) {
			it := grp(d)
			g.ShowCreateRemoteWithContextDefaultRoot(it.Group.Path, it.Group.Name, "[[Remote]]"+provP+"E")
		})},
		{"rename session", gd(func(d *provDeck, g *GroupDialog, i *session.Instance) { g.ShowRenameSession(i.ID, i.Title) })},
		{"confirm delete session", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowDeleteSession(i.ID, i.Title, true, true)
		})},
		{"confirm kill window", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) { c.ShowKillWindow(i.ID, 1, i.Title, "@1") })},
		{"confirm kill refused", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) { c.ShowKillWindowRefused(i.Title) })},
		{"confirm archive", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) { c.ShowArchiveSession(i.ID, i.Title) })},
		{"confirm unarchive", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) { c.ShowUnarchiveSession(i.ID, i.Title) })},
		{"confirm close", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) { c.ShowCloseSession(i.ID, i.Title, true) })},
		{"confirm remove", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) { c.ShowRemoveSession(i.ID, i.Title) })},
		{"confirm delete group", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			it := grp(d)
			c.ShowDeleteGroup(it.Path, it.Group.Name, d.h.groupTree.DeleteGroupDestinationName(it.Path))
		})},
		{"confirm switch account", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) { c.ShowSwitchAccount(i, i.Tool, i.Account) })},
		{"confirm cross harness", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowCrossHarnessTransfer(i, "codex", i.Account, []string{"history"})
		})},
		{"confirm archive dest", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowArchiveDestinationSwitch(i, "codex", i.Account, "reason")
		})},
		{"confirm notice", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) { c.ShowNotice(i.Title, i.Notes) })},
		{"confirm create dir", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowCreateDirectory(i.ProjectPath, i.Title, i.Command, i.GroupPath, i.ToolOptionsJSON, i.ExtraArgs, i.Account, i.Wrapper, i.ParentSessionID, i.Color, i.Notes)
		})},
		{"confirm create remote dir", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowCreateRemoteDirectory("[[Remote]]"+provP+"E", i.ProjectPath)
		})},
		{"confirm remote remove", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowRemoveRemoteSession("[[Remote]]"+provP+"E", i.ID, i.Title)
		})},
		{"confirm remote delete", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowDeleteRemoteSession("[[Remote]]"+provP+"E", i.ID, i.Title)
		})},
		{"confirm remote delete group", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowDeleteRemoteGroup("[[Remote]]"+provP+"E", i.GroupPath, i.GroupPath)
		})},
		{"confirm destroy sandbox", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowDestroySandbox("[[Remote]]"+provP+"E", "docker", i.SandboxContainer, 2)
		})},
		{"confirm update remote", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowUpdateRemote("[[Remote]]"+provP+"E", "[[From]]"+provP, "[[To]]"+provP)
		})},
		{"confirm remote close", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowCloseRemoteSession("[[Remote]]"+provP+"E", i.ID, i.Title)
		})},
		{"confirm remote archive", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowArchiveRemoteSession("[[Remote]]"+provP+"E", i.ID, i.Title)
		})},
		{"confirm remote unarchive", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowUnarchiveRemoteSession("[[Remote]]"+provP+"E", i.ID, i.Title)
		})},
		{"confirm remote switch", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowRemoteSwitchAccount("[[Remote]]"+provP+"E", rinfo(i), "codex", "[[Acct]]"+provP, []string{"[[Warn]]" + provP})
		})},
		{"confirm remote cross", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowRemoteCrossHarnessTransfer("[[Remote]]"+provP+"E", rinfo(i), "codex", "[[Acct]]"+provP, []string{"[[Loss]]" + provP}, []string{"[[Warn]]" + provP})
		})},
		{"confirm hermes hooks", cd(func(d *provDeck, c *ConfirmDialog, i *session.Instance) {
			c.ShowInstallHermesHooks(i.ProjectPath, []string{i.Title})
		})},
	}
}

var provMarker = regexp.MustCompile(`\[\[[A-Za-z_]+\]\]$`)
var provAnyMarker = regexp.MustCompile(`\[\[([A-Za-z_]+)\]\]`)

// provRunWith draws every screen for every tool and status from decks build
// makes and fails on any OSC 8 in a frame, on a panic, and on a field of
// mustDraw no frame drew.
func provRunWith(t *testing.T, mustDraw []string, build func(tool string, st session.Status, seeded map[string]bool) *provDeck) {
	showNotes := true
	setPreviewShowNotesConfigForTest(t, &showNotes)
	tools := []string{"claude", "gemini", "codex", "opencode", "shell", "pi", "copilot", ""}
	statuses := []session.Status{session.StatusIdle, session.StatusRunning, session.StatusWaiting, session.StatusError, session.StatusStopped}
	allHits := map[string]map[string]int{}
	allDrawn := map[string]bool{}
	allSeeded := map[string]bool{}
	allFrames := 0
	var mu sync.Mutex
	drawTool := func(t *testing.T, tool string) {
		hits, drawn, seeded, frames := map[string]map[string]int{}, map[string]bool{}, map[string]bool{}, 0
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			for name, fields := range hits {
				if allHits[name] == nil {
					allHits[name] = map[string]int{}
				}
				for field, n := range fields {
					allHits[name][field] += n
				}
			}
			maps.Copy(allDrawn, drawn)
			maps.Copy(allSeeded, seeded)
			allFrames += frames
		}()
		for si, st := range statuses {
			for _, sc := range provScreens() {
				if si > 0 && !strings.HasPrefix(sc.name, "list") && !strings.HasPrefix(sc.name, "embedded") && !strings.HasPrefix(sc.name, "preview") && !strings.HasPrefix(sc.name, "narrow") {
					continue
				}
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Errorf("screen %q tool %q status %q panicked: %v", sc.name, tool, st, r)
						}
					}()
					d := build(tool, st, seeded)
					sc.setup(d)
					frame := d.h.View()
					frames++
					for _, m := range provAnyMarker.FindAllStringSubmatch(ansi.Strip(frame), -1) {
						drawn[m[1]] = true
					}
					for i := 0; ; {
						j := strings.Index(frame[i:], "\x1b]8;")
						if k := strings.Index(frame[i:], "\u009d8;"); k >= 0 && (j < 0 || k < j) {
							j = k
						}
						if j < 0 {
							break
						}
						pre := ansi.Strip(frame[max(0, i+j-60) : i+j])
						field := provMarker.FindString(pre)
						if field == "" {
							field = "?" + pre[max(0, len(pre)-25):]
						}
						if hits[sc.name] == nil {
							hits[sc.name] = map[string]int{}
						}
						hits[sc.name][field+" [tool="+tool+"]"]++
						i += j + 4
					}
				}()
			}
		}
	}
	t.Run("tools", func(t *testing.T) {
		for _, tool := range tools {
			t.Run("tool="+tool, func(t *testing.T) {
				t.Parallel()
				drawTool(t, tool)
			})
		}
	})
	hits, drawn, seeded, frames := allHits, allDrawn, allSeeded, allFrames
	var names []string
	for n := range hits {
		names = append(names, n)
	}
	sort.Strings(names)
	t.Logf("frames drawn: %d", frames)
	for _, n := range names {
		var fs []string
		for f, c := range hits[n] {
			fs = append(fs, fmt.Sprintf("%s x%d", f, c))
		}
		sort.Strings(fs)
		t.Errorf("OSC 8 on %q: %s", n, strings.Join(fs, "; "))
	}
	for _, f := range mustDraw {
		if !drawn[f] {
			t.Errorf("field %q was never drawn: the test no longer reaches it", f)
		}
	}
	var nd []string
	for f := range seeded {
		if !drawn[f] {
			nd = append(nd, f)
		}
	}
	sort.Strings(nd)
	t.Logf("seeded %d fields, %d never drawn: %v", len(seeded), len(nd), nd)
}

// TestFrameProvenanceInMemory seeds every string reachable from the loaded
// sessions in memory, as a value set by any path (old store, CLI, hook) is.
func TestFrameProvenanceInMemory(t *testing.T) {
	provRunWith(t, []string{
		"Title", "ProjectPath", "Notes", "Account", "Tool", "ClaudeSessionID", "CodexSessionID",
		"GeminiSessionID", "OpenCodeSessionID", "LoadedMCPNames", "WorktreeBranch", "WorktreePath",
		"AdditionalPaths", "SandboxContainer", "LatestPrompt", "GName", "Remote", "RTitle",
	}, func(tool string, st session.Status, seeded map[string]bool) *provDeck {
		return provBuild(t, tool, st, true, seeded)
	})
}

// ---- true store round trip: hostile rows written with SQL, then loaded ----

func provJSONWalk(v any, key string, seeded map[string]bool) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = provJSONWalk(e, k, seeded)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = provJSONWalk(e, key, seeded)
		}
		return x
	case string:
		if _, err := time.Parse(time.RFC3339Nano, x); err == nil {
			return x
		}
		seeded[key] = true
		return "[[" + key + "]]" + provP + "E"
	}
	return v
}

var (
	provStoreN int
	// provStores holds one hostile store per tool for the running test:
	// it is written once and loaded afresh for every frame.
	provStores   map[string]*session.Storage
	provStoresMu sync.Mutex
)

// provBuildStore loads a deck from the hostile store for tool, writing that
// store on first use.
func provBuildStore(t *testing.T, tool string, status session.Status, seeded map[string]bool) *provDeck {
	storage := func() *session.Storage {
		provStoresMu.Lock()
		defer provStoresMu.Unlock()
		if provStores[tool] == nil {
			provStores[tool] = provWriteStore(t, tool, status, seeded)
		}
		return provStores[tool]
	}()
	return provLoadStore(t, storage, status)
}

// provWriteStore saves a fully seeded pair of sessions, then overwrites
// every text column and every JSON string in the store itself with SQL.
func provWriteStore(t *testing.T, tool string, status session.Status, seeded map[string]bool) *session.Storage {
	provStoreN++
	storage, err := session.NewStorageWithProfile(fmt.Sprintf("_prov_store_%d", provStoreN))
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	// 1. a fully populated pair of sessions, saved the normal way
	mem := provBuild(t, tool, status, true, map[string]bool{})
	for _, i := range mem.insts {
		i.GroupPath = "grp" // one plain group; made hostile below
	}
	tree := session.NewGroupTree(mem.insts)
	if err := storage.SaveWithGroups(mem.insts, tree); err != nil {
		t.Fatalf("save: %v", err)
	}
	// 2. overwrite every text column and every JSON string in the store itself
	db := storage.GetDB().DB()
	hv := func(k string) string { seeded[k] = true; return "[[" + k + "]]" + provP + "E" }
	gp := "g" + provP + "gp"
	// Every text column but the key, the typed ones the screens branch on
	// and the two set below; tool only when the deck has no valid tool.
	cols := provTextColumns(t, db, "instances", map[string]bool{
		"id": true, "status": true, "pin": true, "group_path": true, "tool_data": true, "tool": tool != "",
	})
	for _, c := range cols {
		if _, err := db.Exec("UPDATE instances SET "+c+" = ?", hv(c)); err != nil {
			t.Fatalf("update %s: %v", c, err)
		}
	}
	if _, err := db.Exec("UPDATE instances SET group_path = ?", gp); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM groups"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO groups (path, name, expanded, sort_order, default_path) VALUES (?, ?, 1, 0, ?)", gp, hv("group_name"), hv("group_default_path")); err != nil {
		t.Fatalf("insert group: %v", err)
	}
	rows, err := db.Query("SELECT id, tool_data FROM instances")
	if err != nil {
		t.Fatal(err)
	}
	td := map[string]string{}
	for rows.Next() {
		var id, data string
		_ = rows.Scan(&id, &data)
		td[id] = data
	}
	rows.Close()
	for id, data := range td {
		var v any
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			t.Fatalf("tool_data: %v", err)
		}
		out, _ := json.Marshal(provJSONWalk(v, "tool_data", seeded))
		if _, err := db.Exec("UPDATE instances SET tool_data = ? WHERE id = ?", string(out), id); err != nil {
			t.Fatal(err)
		}
	}
	return storage
}

// provLoadStore loads the sessions and groups as the TUI does.
func provLoadStore(t *testing.T, storage *session.Storage, status session.Status) *provDeck {
	insts, groups, err := storage.LoadWithGroups()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(insts) != 2 {
		t.Fatalf("loaded %d sessions", len(insts))
	}
	for _, i := range insts {
		i.SetStatusThreadSafe(status)
	}
	h := homeWithSessions(t, insts...)
	h.groupTree = session.NewGroupTreeWithGroups(insts, groups)
	h.profile = "_test_prov"
	h.width, h.height = 160, 50
	h.initialLoading = false
	h.rebuildFlatItems()
	return &provDeck{h, insts}
}

// TestFrameProvenanceStoreRoundTrip writes hostile rows into the real store
// with SQL and loads them the way the TUI does.
func TestFrameProvenanceStoreRoundTrip(t *testing.T) {
	provStores = map[string]*session.Storage{}
	t.Cleanup(func() {
		for _, st := range provStores {
			_ = st.Close()
		}
		provStores = nil
	})
	provRunWith(t, []string{
		"title", "project_path", "notes", "account", "claude_session_id", "codex_session_id",
		"gemini_session_id", "opencode_session_id", "loaded_mcp_names", "worktree_branch",
		"worktree_path", "group_name", "additional_paths",
	}, func(tool string, st session.Status, seeded map[string]bool) *provDeck {
		return provBuildStore(t, tool, st, seeded)
	})
}

// provTextColumns lists the TEXT columns of table, except skip.
func provTextColumns(t *testing.T, db *sql.DB, table string, skip map[string]bool) []string {
	t.Helper()
	rows, err := db.Query("SELECT name, type FROM pragma_table_info(?)", table)
	if err != nil {
		t.Fatalf("table info %s: %v", table, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatal(err)
		}
		if strings.EqualFold(typ, "TEXT") && !skip[name] {
			cols = append(cols, name)
		}
	}
	if len(cols) < 10 {
		t.Fatalf("only %d text columns in %s: %v", len(cols), table, cols)
	}
	return cols
}
