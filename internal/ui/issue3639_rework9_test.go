package ui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/menudata"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/sessionref"
)

// Rework 9 of #3639: the final3 reviewers' probes, as regression tests.

// rework9LineageRunner is a remote whose listings hide the archived sources
// of cross-harness switches (fakeSyncRunner holds the visible rows) and
// whose origin lookup (LookupSessions, --include-superseded) sees every row
// it keeps (all).
type rework9LineageRunner struct {
	fakeSyncRunner
	all []session.RemoteSessionInfo
}

func (r rework9LineageRunner) LookupSessions(_ context.Context, ids []string) ([]session.RemoteSessionInfo, error) {
	r.record("lookup:" + strings.Join(ids, ","))
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var out []session.RemoteSessionInfo
	for _, rs := range r.all {
		if want[rs.ID] {
			out = append(out, rs)
		}
	}
	return out, nil
}

// rework9RemoteRow is inst as the remote's `list --json` sends it.
func rework9RemoteRow(inst *session.Instance) session.RemoteSessionInfo {
	return session.RemoteSessionInfo{
		ID: inst.ID, Title: inst.Title, Status: "idle", Archived: inst.IsArchived(),
		ForkedFrom:   session.LenientString(inst.ForkedFrom),
		Supersedes:   session.LenientString(inst.Supersedes),
		SupersededBy: session.LenientString(inst.SupersededBy),
	}
}

// rework9RemoteOriginLine polls a remote that keeps insts (its listings
// show session.VisibleInstances of them) in the archived view, so the
// listing is complete, runs the origin lookups, and returns the preview
// line of the fork forkID.
func rework9RemoteOriginLine(t *testing.T, insts []*session.Instance, forkID string) (string, rework9LineageRunner) {
	t.Helper()
	var visible, all []session.RemoteSessionInfo
	for _, inst := range insts {
		all = append(all, rework9RemoteRow(inst))
	}
	for _, inst := range session.VisibleInstances(insts) {
		visible = append(visible, rework9RemoteRow(inst))
	}
	inner := newFakeSyncRunner(visible, nil, nil)
	lr := rework9LineageRunner{fakeSyncRunner: inner, all: all}
	h := newSyncHome(t, inner)
	t.Cleanup(h.cancel)
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return lr }
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	_, cmd := h.Update(pollDev(h))
	issue3639RunLookups(t, h, cmd)
	for i := range visible {
		if visible[i].ID == forkID {
			return h.remoteForkOriginLine("dev", &visible[i]), lr
		}
	}
	t.Fatalf("fork %s is not a visible row", forkID)
	return "", lr
}

func rework9Archived(id, title, supersededBy, supersedes string) *session.Instance {
	return &session.Instance{ID: id, Title: title, ArchivedAt: time.Now(), SupersededBy: supersededBy, Supersedes: supersedes}
}

// final3 (claude finding 1, fable finding 2): origin A switched harness
// twice on the remote (A -> B -> C). The listings hide A and B; the line
// must name the live replacement C, never "(deleted)".
func TestIssue3639_RemoteOriginTwoHopSwitchNamesReplacement(t *testing.T) {
	a := rework9Archived("origin-a", "base", "origin-b", "")
	b := rework9Archived("origin-b", "base (codex)", "origin-c", "origin-a")
	c := &session.Instance{ID: "origin-c", Title: "base (claude again)", Supersedes: "origin-b"}
	fork := &session.Instance{ID: "fork-r", Title: "remote fork", ForkedFrom: a.ID}
	got, _ := rework9RemoteOriginLine(t, []*session.Instance{a, b, c, fork}, fork.ID)
	if want := forkGlyph + " fork of " + c.Title; got != want {
		t.Fatalf("two-hop switched origin: line %q, want %q", got, want)
	}
}

// Any depth: A -> B -> C -> D, only D listed.
func TestIssue3639_RemoteOriginThreeHopSwitchNamesReplacement(t *testing.T) {
	a := rework9Archived("origin-a", "base", "origin-b", "")
	b := rework9Archived("origin-b", "base 2", "origin-c", "origin-a")
	c := rework9Archived("origin-c", "base 3", "origin-d", "origin-b")
	d := &session.Instance{ID: "origin-d", Title: "base 4", Supersedes: "origin-c"}
	fork := &session.Instance{ID: "fork-r", Title: "remote fork", ForkedFrom: a.ID}
	got, _ := rework9RemoteOriginLine(t, []*session.Instance{a, b, c, d, fork}, fork.ID)
	if want := forkGlyph + " fork of " + d.Title; got != want {
		t.Fatalf("three-hop switched origin: line %q, want %q", got, want)
	}
}

// The origin's own row is gone, but a replacement of it lives on (B, hidden,
// supersedes A; C, listed, supersedes B): never "(deleted)".
func TestIssue3639_RemoteOriginGoneButReplacementLives(t *testing.T) {
	b := rework9Archived("origin-b", "base (codex)", "origin-c", "origin-a")
	c := &session.Instance{ID: "origin-c", Title: "base (claude again)", Supersedes: "origin-b"}
	fork := &session.Instance{ID: "fork-r", Title: "remote fork", ForkedFrom: "origin-a"}
	got, _ := rework9RemoteOriginLine(t, []*session.Instance{b, c, fork}, fork.ID)
	if want := forkGlyph + " fork of " + c.Title; got != want {
		t.Fatalf("origin replaced then removed: line %q, want %q", got, want)
	}
}

// A cycle the remote sends (A -> B -> A, both hidden) ends: bounded
// lookups, and the origin is present, so it keeps its short id.
func TestIssue3639_RemoteOriginSwitchCycleIsBounded(t *testing.T) {
	a := rework9Archived("origin-a", "base", "origin-b", "origin-b")
	b := rework9Archived("origin-b", "base (codex)", "origin-a", "origin-a")
	fork := &session.Instance{ID: "fork-r", Title: "remote fork", ForkedFrom: a.ID}
	got, lr := rework9RemoteOriginLine(t, []*session.Instance{a, b, fork}, fork.ID)
	if got == forkGlyph+" fork of "+forkOriginDeletedLabel {
		t.Fatalf("cyclic switch chain reads (deleted)")
	}
	lookups := 0
	for _, c := range lr.Calls() {
		if strings.HasPrefix(c, "lookup:") {
			lookups++
		}
	}
	if lookups == 0 || lookups > forkOriginHops+1 {
		t.Fatalf("lookups = %d, want 1..%d (calls %v)", lookups, forkOriginHops+1, lr.Calls())
	}
}

// Pin: an origin the remote no longer has, with no replacement, still
// reads "(deleted)" on a complete listing.
func TestIssue3639_RemoteOriginTrulyGoneStillDeleted(t *testing.T) {
	fork := &session.Instance{ID: "fork-r", Title: "remote fork", ForkedFrom: "origin-gone"}
	got, _ := rework9RemoteOriginLine(t, []*session.Instance{fork}, fork.ID)
	if want := forkGlyph + " fork of " + forkOriginDeletedLabel; got != want {
		t.Fatalf("deleted origin: line %q, want %q", got, want)
	}
}

// final3 claude nit / fable finding 3: a lookup that answered "gone" before
// the origin was restored, delivered after a newer listing that missed the
// origin (it changed scope between the listing's two requests), must not be
// recorded.
func TestIssue3639_LookupOlderThanListingIsNotRecorded(t *testing.T) {
	origin := session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Status: "idle", Archived: true}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "fork", Status: "idle", ForkedFrom: "origin-r"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, nil, nil)
	h := newSyncHome(t, runner)
	t.Cleanup(h.cancel)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	_, cmd := h.Update(pollDev(h))
	lookups := rework9CollectLookups(cmd) // answered now: origin absent
	if len(lookups) == 0 {
		t.Fatal("no lookup started")
	}
	*runner.archived = []session.RemoteSessionInfo{origin}
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner {
		return review3639MovingOriginRunner{runner}
	}
	_, _ = h.Update(pollDev(h))
	for _, m := range lookups {
		h.Update(m)
	}
	if got := h.remoteForkOriginLine("dev", &fork); got == forkGlyph+" fork of "+forkOriginDeletedLabel {
		t.Fatalf("restored origin reads (deleted) from a lookup older than the newer listing")
	}
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return runner }
	_, cmd = h.Update(pollDev(h))
	for _, m := range rework9CollectLookups(cmd) {
		h.Update(m)
	}
	if got, want := h.remoteForkOriginLine("dev", &fork), forkGlyph+" fork of remote base"; got != want {
		t.Fatalf("after the next poll: %q, want %q", got, want)
	}
}

// rework9CollectLookups runs cmd and returns the origin lookup answers
// without applying them.
func rework9CollectLookups(cmd tea.Cmd) []remoteOriginLookupMsg {
	var got []remoteOriginLookupMsg
	var run func(tea.Cmd)
	run = func(c tea.Cmd) {
		if c == nil {
			return
		}
		out := make(chan tea.Msg, 1)
		go func() { out <- c() }()
		var msg tea.Msg
		select {
		case msg = <-out:
		case <-time.After(2 * time.Second):
			return
		}
		switch m := msg.(type) {
		case tea.BatchMsg:
			for _, c := range m {
				run(c)
			}
		case remoteOriginLookupMsg:
			got = append(got, m)
		}
	}
	run(cmd)
	return got
}

// final3 fable finding 1 (new in this PR): the y toggle's options
// read-modify-write against the render snapshot's copy. Run with -race.
func TestIssue3639_YoloToggleVsSnapshotCopy(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	for _, tool := range []string{"codex", "hermes", "kimi", "gemini"} {
		t.Run(tool, func(t *testing.T) {
			h, _, fork, _ := issue3639Home(t)
			t.Cleanup(h.cancel)
			fork.SetToolThreadSafe(tool)
			h.refreshSessionRenderSnapshot(nil)
			issue3639Select(t, h, fork.ID)
			stopc, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				for {
					select {
					case <-stopc:
						return
					default:
					}
					// What refreshSessionRenderSnapshot does per session.
					_ = fork.DisplayFieldsThreadSafe()
				}
			}()
			for deadline := time.Now().Add(400 * time.Millisecond); time.Now().Before(deadline); {
				h.Update(issue3639Key('y'))
			}
			close(stopc)
			<-done
		})
	}
}

// The toggle still flips the stored option.
func TestIssue3639_YoloToggleFlipsStoredOption(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, _, fork, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	fork.SetToolThreadSafe("codex")
	h.refreshSessionRenderSnapshot(nil)
	issue3639Select(t, h, fork.ID)
	h.Update(issue3639Key('y'))
	opts := fork.DisplayFieldsThreadSafe().CodexOptions()
	if opts == nil || opts.YoloMode == nil || !*opts.YoloMode {
		t.Fatalf("after y: codex options %+v, want yolo on", opts)
	}
	h.Update(issue3639Key('y'))
	if opts = fork.DisplayFieldsThreadSafe().CodexOptions(); opts == nil || opts.YoloMode == nil || *opts.YoloMode {
		t.Fatalf("after y twice: codex options %+v, want yolo off", opts)
	}
}

// final3 fable (on main too): the row's YOLO badge read ToolOptionsJSON from
// the live Instance while a web skip_permissions edit rewrites it. -race.
func TestIssue3639_RowYoloBadgeVsWebOptionEdit(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, _, fork, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	fork.SetToolThreadSafe("codex")
	h.refreshSessionRenderSnapshot(nil) // the row's tool is now "codex"
	m := NewWebMutator(h)
	if _, _, err := m.UpdateSession(fork.ID, map[string]string{session.FieldTool: "claude"}); err != nil {
		t.Fatalf("web tool switch: %v", err)
	}
	stop := issue3639WebEditLoop(t, m, []string{fork.ID}, func(i int) map[string]string {
		return map[string]string{session.FieldSkipPermissions: []string{"true", "false"}[i%2]}
	})
	for deadline := time.Now().Add(1500 * time.Millisecond); time.Now().Before(deadline); {
		_ = issue3639Rows(h)
	}
	stop()
}

// The badge still shows for a codex session with yolo on.
func TestIssue3639_RowYoloBadgeShows(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, _, fork, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	fork.SetToolThreadSafe("codex")
	on := true
	if err := fork.SetCodexOptions(&session.CodexOptions{YoloMode: &on}); err != nil {
		t.Fatal(err)
	}
	h.refreshSessionRenderSnapshot(nil)
	if rows := issue3639Rows(h); !strings.Contains(rows, "[YOLO]") {
		t.Fatalf("codex yolo row has no [YOLO] badge:\n%s", rows)
	}
}

// final3 fable (on main too): the help bar's fork hint resolved the Claude
// config dir from the live title and path while the web renames. -race.
func TestIssue3639_ForkHintVsWebRename(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, _, fork, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	fork.ClaudeSessionID = "11111111-2222-4333-8444-555555555555"
	fork.ClaudeDetectedAt = time.Now().Add(-time.Hour)
	h.refreshSessionRenderSnapshot(nil)
	issue3639Select(t, h, fork.ID)
	m := NewWebMutator(h)
	stop := issue3639WebEditLoop(t, m, []string{fork.ID}, func(int) map[string]string { return nil })
	for deadline := time.Now().Add(1500 * time.Millisecond); time.Now().Before(deadline); {
		_ = h.sessionCanFork(fork)
		_ = h.renderHelpBarMinimal()
	}
	stop()
}

// final3 fable / r9 codex (on main too): the session-ref pick and drop read
// the source's title and path live while the web renames it. -race.
func TestIssue3639_SessionRefUsesLockedValues(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	f := newRefFixture(t)
	t.Cleanup(f.h.cancel)
	f.h.groupTree = session.NewGroupTree(f.h.instances)
	f.h.sessionRef.hand = func(src, dst sessionref.Endpoint, opts sessionref.Options) (*sessionref.Result, error) {
		opts.Transcript = func(*session.Instance) string { return "" }
		return sessionref.Hand(src, dst, opts)
	}
	m := NewWebMutator(f.h)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, _, err := m.UpdateSession(f.a.ID, map[string]string{session.FieldTitle: fmt.Sprintf("alpha %d", i)}); err != nil {
				t.Errorf("rename: %v", err)
				return
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for deadline := time.Now().Add(1500 * time.Millisecond); time.Now().Before(deadline); {
		f.h.cursor = refRowA
		f.h.startSessionRefPick()
		_ = f.h.sessionRefHintText()
		f.h.cursor = refRowB
		cmd := f.h.dropSessionRef()
		if cmd == nil {
			t.Fatal("the fixture should accept its reference target")
		}
		res, ok := cmd().(sessionRefResultMsg)
		if !ok || res.err != nil || res.res == nil || !res.res.Inserted {
			t.Fatalf("reference did not reach the fake insert: %+v", res)
		}
		if !strings.HasPrefix(res.res.Source.Title, "alpha") {
			t.Fatalf("source title %q is not a stored title", res.res.Source.Title)
		}
		f.inserts = f.inserts[:0]
	}
}

// final3 fable / r9 codex (on main too): group quick-create read the
// sessions' paths unlocked (DefaultPathForGroup). -race.
func TestIssue3639_GroupQuickCreateReadsPathUnderLock(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, origin, _, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	paths := []string{t.TempDir(), t.TempDir()}
	origin.SetProjectPathThreadSafe(paths[0])
	for i, item := range h.flatItems {
		if item.Type == session.ItemTypeGroup && item.Path == origin.GroupPath {
			h.cursor = i
			break
		}
	}
	if h.flatItems[h.cursor].Type != session.ItemTypeGroup {
		t.Fatal("expected to select a group before preparing quick-create")
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, _, err := session.SetField(origin, session.FieldPath, paths[i%2], nil); err != nil {
				t.Errorf("change source path: %v", err)
				return
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline); {
		if cmd := h.quickCreateSession(); cmd == nil {
			t.Fatal("quick-create did not prepare a command")
		}
	}
}

// final3 claude / fable (on main too): the web menu snapshot read ExtraArgs
// and Channels unlocked while a web PATCH writes them. -race.
func TestIssue3639_WebMenuSnapshotVsWebExtraArgs(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, origin, fork, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.SetWebMenuData(menudata.NewMemoryMenuData(nil))
	m := NewWebMutator(h)
	stop := issue3639WebEditLoop(t, m, []string{origin.ID, fork.ID, other.ID}, func(i int) map[string]string {
		return map[string]string{session.FieldExtraArgs: fmt.Sprintf("--verbose --x%d", i)}
	})
	for deadline := time.Now().Add(1500 * time.Millisecond); time.Now().Before(deadline); {
		h.rebuildFlatItems()
	}
	stop()
}
