package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3639: a fleet (remote) fork gets the same ⑂ row cue as a local
// fork, and its preview names the origin, looked up among the same remote's
// sessions.

func issue3639RemoteHome(t *testing.T, rows []session.RemoteSessionInfo) *Home {
	t.Helper()
	setIsolatedAgentDeckDir(t)
	h := NewHome()
	h.width, h.height = 120, 40
	h.remoteSessions = map[string][]session.RemoteSessionInfo{"lab": rows}
	h.remoteFetchedAt = map[string]time.Time{"lab": time.Now()}
	return h
}

func issue3639RemoteRow(h *Home, rs session.RemoteSessionInfo, selected bool) string {
	rs.RemoteName = "lab"
	item := session.Item{Type: session.ItemTypeRemoteSession, RemoteName: "lab", RemoteSession: &rs, Level: 2, Path: "remotes/lab/work", IsLastInGroup: true}
	var b strings.Builder
	h.renderRemoteSessionItemAtWidth(&b, item, selected, 80)
	return ansi.Strip(b.String())
}

var (
	issue3639RemoteOrigin = session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Tool: "claude", Status: "idle"}
	issue3639RemoteFork   = session.RemoteSessionInfo{ID: "fork-r", Title: "remote base (fork)", Tool: "claude", Status: "idle", ForkedFrom: "origin-r"}
)

func TestIssue3639_RemoteForkRowShowsCue(t *testing.T) {
	for _, embedded := range []bool{false, true} {
		for _, selected := range []bool{false, true} {
			h := issue3639RemoteHome(t, []session.RemoteSessionInfo{issue3639RemoteOrigin, issue3639RemoteFork})
			h.embeddedLayout = embedded
			if embedded {
				h.sidebarDensity = session.SidebarDensityFull
			}
			if row := issue3639RemoteRow(h, issue3639RemoteFork, selected); !strings.Contains(row, forkGlyph) {
				t.Errorf("embedded=%t selected=%t: remote fork row has no %s cue:\n%s", embedded, selected, forkGlyph, row)
			}
			if row := issue3639RemoteRow(h, issue3639RemoteOrigin, selected); strings.Contains(row, forkGlyph) {
				t.Errorf("embedded=%t selected=%t: non-fork remote row shows %s:\n%s", embedded, selected, forkGlyph, row)
			}
		}
	}
}

func issue3639RemotePreview(h *Home, rs session.RemoteSessionInfo) string {
	rs.RemoteName = "lab"
	item := session.Item{Type: session.ItemTypeRemoteSession, RemoteName: "lab", RemoteSession: &rs}
	return ansi.Strip(h.renderRemotePreview(item, 100, 30))
}

func TestIssue3639_RemoteForkPreviewNamesOrigin(t *testing.T) {
	h := issue3639RemoteHome(t, []session.RemoteSessionInfo{issue3639RemoteOrigin, issue3639RemoteFork})
	if got := issue3639RemotePreview(h, issue3639RemoteFork); !strings.Contains(got, forkGlyph+" fork of remote base") {
		t.Fatalf("remote fork preview does not name its origin:\n%s", got)
	}
	if got := issue3639RemotePreview(h, issue3639RemoteOrigin); strings.Contains(got, "fork of") {
		t.Fatalf("non-fork remote preview shows a fork line:\n%s", got)
	}
}

func TestIssue3639_RemoteForkPreviewDeletedOrigin(t *testing.T) {
	h := issue3639RemoteHome(t, []session.RemoteSessionInfo{issue3639RemoteFork})
	// Rows that may not be every row (the default active-only poll): the
	// origin is not loaded, not deleted (fourth rework).
	if got := issue3639RemotePreview(h, issue3639RemoteFork); !strings.Contains(got, forkGlyph+" fork of origin-r") || strings.Contains(got, "(deleted)") {
		t.Fatalf("remote fork with an unlisted origin must name its short id:\n%s", got)
	}
	// A complete listing without it is not enough (fifth rework)...
	h.remoteListComplete = map[string]bool{"lab": true}
	if got := issue3639RemotePreview(h, issue3639RemoteFork); strings.Contains(got, "(deleted)") {
		t.Fatalf("a listing alone must not call the origin deleted:\n%s", got)
	}
	// ...an exact lookup that found it gone is.
	h.remoteOriginGone = map[string]map[string]bool{"lab": {"origin-r": true}}
	if got := issue3639RemotePreview(h, issue3639RemoteFork); !strings.Contains(got, forkGlyph+" fork of (deleted)") {
		t.Fatalf("remote fork with a missing origin does not read (deleted):\n%s", got)
	}
}

// The origin title comes from the remote: it is cleaned before render even
// if a row reached the list without passing the sanitizer.
func TestIssue3639_RemoteForkPreviewCleansOriginTitle(t *testing.T) {
	origin := issue3639RemoteOrigin
	origin.Title = "evil\x1b]52;c;aGk=\x07 base"
	h := issue3639RemoteHome(t, []session.RemoteSessionInfo{origin, issue3639RemoteFork})
	rs := issue3639RemoteFork
	rs.RemoteName = "lab"
	item := session.Item{Type: session.ItemTypeRemoteSession, RemoteName: "lab", RemoteSession: &rs}
	raw := h.renderRemotePreview(item, 100, 30)
	if strings.Contains(raw, "\x1b]52") || strings.Contains(raw, "\x07") {
		t.Fatalf("remote origin title reached the preview with control sequences: %q", raw)
	}
	if !strings.Contains(ansi.Strip(raw), forkGlyph+" fork of evil") {
		t.Fatalf("remote fork preview lost the cleaned origin title:\n%s", ansi.Strip(raw))
	}
}

// A one-line embedded rail drops the metadata line; the remote fork keeps
// its ⑂ on the identity line, as a local fork does.
func TestIssue3639_RemoteOneLineCardKeepsForkCue(t *testing.T) {
	h := issue3639RemoteHome(t, []session.RemoteSessionInfo{issue3639RemoteOrigin, issue3639RemoteFork})
	h.embeddedLayout = true
	h.sidebarDensity = session.SidebarDensityMinimal
	if row := issue3639RemoteRow(h, issue3639RemoteFork, false); !strings.Contains(row, forkGlyph) {
		t.Fatalf("one-line remote fork card has no %s cue:\n%s", forkGlyph, row)
	}
	if row := issue3639RemoteRow(h, issue3639RemoteOrigin, false); strings.Contains(row, forkGlyph) {
		t.Fatalf("one-line non-fork remote card shows %s:\n%s", forkGlyph, row)
	}
}

// The attached embedded terminal of a remote fork names its origin.
func TestIssue3639_RemoteEmbeddedTerminalNamesOrigin(t *testing.T) {
	h := issue3639RemoteHome(t, []session.RemoteSessionInfo{issue3639RemoteOrigin, issue3639RemoteFork})
	h.embeddedLayout = true
	fork := issue3639RemoteFork
	fork.RemoteName = "lab"
	h.flatItems = []session.Item{{Type: session.ItemTypeRemoteSession, RemoteName: "lab", RemoteSession: &fork}}
	h.cursor = 0
	h.embeddedMode = true
	h.insertModeRemoteName, h.insertModeRemoteID = "lab", fork.ID
	if p := ansi.Strip(h.renderPreviewPane(100, 30)); !strings.Contains(p, "fork of remote base") {
		t.Fatalf("attached remote embedded terminal does not name the origin:\n%s", p)
	}
}
