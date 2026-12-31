package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// offlineRemoteHome is the owner's 30 Nov case: "dev" was last seen at a
// fixed time today, its last poll never reached sshd and its link probe
// fails, and the poll backoff holds it for 40 more seconds.
func offlineRemoteHome(t *testing.T) (*Home, session.RemoteSessionInfo, time.Time) {
	t.Helper()
	h, rs := newStaleRemoteHome(t, false, "timeout", 70*time.Second)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	clock := &fakeRemoteClock{now: now}
	h.remoteNow = clock.Now
	lastSeen := now.Add(-70 * time.Second)
	state := h.remotePolls["dev"]
	state.LastPollError = "timeout"
	state.Unreachable = true
	state.LastOKAt = lastSeen
	h.remotePolls["dev"] = state
	h.remoteFetchedAt["dev"] = lastSeen
	// Probe freshness uses time.Since, independently of the remote display clock.
	h.remoteLatency = map[string]session.RemoteLatency{"dev": {Offline: true, MeasuredAt: time.Now()}}
	h.remotePollBackoffs = map[string]remotePollBackoff{"dev": {strikes: 2, until: now.Add(40 * time.Second)}}
	return h, rs, lastSeen
}

// Rows of an offline host say offline, never "?" / "last known"; the header
// carries one short status instead of the raw poll error.
func TestRemoteOffline_RowsAndHeaderSayOffline(t *testing.T) {
	h, rs, lastSeen := offlineRemoteHome(t)
	row := stripAnsi(remoteRowText(h, rs))
	if !strings.Contains(row, remoteOfflineGlyph) || !strings.Contains(row, "· offline") || strings.Contains(row, "?") || strings.Contains(row, "last known") {
		t.Fatalf("offline row must carry the offline glyph and note:\n%s", row)
	}
	want := "offline since " + lastSeen.Format("15:04")
	header := remoteHeaderText(h)
	if !strings.Contains(header, want) || strings.Contains(header, "unreachable") || strings.Contains(header, "timeout") || strings.Contains(header, "poll ") {
		t.Fatalf("header must say %q only:\n%s", want, header)
	}
	if p := stripAnsi(h.renderRemotePreview(remoteItem(&rs), 80, 20)); !strings.Contains(p, "running (offline)") || strings.Contains(p, "last known") {
		t.Fatalf("preview must match the row:\n%s", p)
	}
	group := session.Item{Type: session.ItemTypeRemoteGroup, RemoteName: "dev", Path: "remotes/dev"}
	if p := stripAnsi(h.renderRemotePreview(group, 100, 30)); !strings.Contains(p, "Offline since "+lastSeen.Format("15:04")) || strings.Contains(p, "Unreachable") {
		t.Fatalf("host preview must say offline:\n%s", p)
	}
	h.embeddedLayout = true
	var b strings.Builder
	h.renderRemoteSessionItemAtWidth(&b, remoteItem(&rs), false, 60)
	if got := stripAnsi(b.String()); !strings.Contains(got, remoteOfflineGlyph) || strings.Contains(got, "?") {
		t.Fatalf("embedded row must carry the offline glyph:\n%s", got)
	}
}

// Enter on an offline host's row answers at once in the footer; no ssh is
// handed the terminal, so its dial error never lands on the screen.
func TestRemoteOffline_AttachAnswersAtOnce(t *testing.T) {
	h, rs, lastSeen := offlineRemoteHome(t)
	want := "dev is offline (last seen " + lastSeen.Format("15:04") + "); retrying in 40s"
	for name, open := range map[string]func() tea.Cmd{
		"enter":  func() tea.Cmd { return h.openRemoteSessionRow("dev", &rs) },
		"attach": func() tea.Cmd { return h.attachRemoteSession("dev", rs.ID) },
	} {
		h.clearError()
		start := time.Now()
		if cmd := open(); cmd != nil {
			t.Fatalf("%s: an offline host must not start an attach, got a command", name)
		}
		if took := time.Since(start); took > 200*time.Millisecond {
			t.Fatalf("%s: answer took %v", name, took)
		}
		if h.err == nil || h.err.Error() != want {
			t.Fatalf("%s: footer = %v, want %q", name, h.err, want)
		}
		if h.isAttaching.Load() {
			t.Fatalf("%s: must not be attaching", name)
		}
	}
}

// With the backoff over, the refusal says "retrying now" and starts a poll.
func TestRemoteOffline_AttachWithoutHoldPollsNow(t *testing.T) {
	h, rs, _ := offlineRemoteHome(t)
	delete(h.remotePollBackoffs, "dev")
	h.remoteFetchedAt["dev"] = time.Time{}
	state := h.remotePolls["dev"]
	state.LastOKAt = time.Time{}
	h.remotePolls["dev"] = state
	cmd := h.openRemoteSessionRow("dev", &rs)
	if cmd == nil {
		t.Fatal("a refused attach with no hold must start a poll")
	}
	if h.err == nil || h.err.Error() != "dev is offline (never reached); retrying now" {
		t.Fatalf("footer = %v", h.err)
	}
	// A snapshot stamp for a host with no rows is not a sighting.
	h.remoteSessions["dev"] = nil
	h.remoteFetchedAt["dev"] = h.remoteClock().Add(-time.Hour)
	if info, _ := h.remoteOffline("dev"); !info.lastSeen.IsZero() {
		t.Fatalf("a host never reached must have no last seen, got %v", info.lastSeen)
	}
	if !h.remotesFetchActive {
		t.Fatal("the poll must be marked in flight")
	}
}

// A host whose link probe failed and answers again is polled now, not after
// the backoff. A probe that keeps answering while the listing keeps failing
// does not drop the backoff again (no poll storm).
func TestRemoteOffline_LinkBackEndsBackoff(t *testing.T) {
	h, _, _ := offlineRemoteHome(t)
	probe := func(offline bool) tea.Cmd {
		_, cmd := h.Update(remoteLatenciesFetchedMsg{latencies: map[string]session.RemoteLatency{"dev": {MS: 30, Offline: offline, MeasuredAt: time.Now()}}})
		return cmd
	}
	if cmd := probe(true); cmd != nil {
		t.Fatal("a probe that still fails must not resume")
	}
	if _, held := h.remotePollBackoffs["dev"]; !held {
		t.Fatal("backoff must hold while the probe fails")
	}
	if cmd := probe(false); cmd == nil {
		t.Fatal("a probe that answers again must poll now")
	}
	if _, held := h.remotePollBackoffs["dev"]; held {
		t.Fatal("backoff must be dropped when the link is back")
	}
	// The listing failed again; the probe keeps answering: hold stays.
	h.remotesFetchActive = false
	h.remotePollBackoffs["dev"] = remotePollBackoff{strikes: 3, until: h.remoteClock().Add(time.Minute)}
	if cmd := probe(false); cmd != nil {
		t.Fatal("a probe that was already up must not drop the backoff again")
	}
	if _, held := h.remotePollBackoffs["dev"]; !held {
		t.Fatal("backoff dropped without a down-to-up transition")
	}
}

// A failed-dial record loaded from an earlier run is not enough: until a
// link probe of this process fails too, the host is not offline (it may be
// back), so attach is not refused.
func TestRemoteOffline_NeedsAFailedProbeOfThisRun(t *testing.T) {
	h, rs, _ := offlineRemoteHome(t)
	h.remoteLatency = nil
	if _, offline := h.remoteOffline("dev"); offline {
		t.Fatal("no probe yet: must not be offline")
	}
	if row := stripAnsi(remoteRowText(h, rs)); strings.Contains(row, remoteOfflineGlyph) {
		t.Fatalf("no probe yet: row must not say offline:\n%s", row)
	}
	h.remoteLatency = map[string]session.RemoteLatency{"dev": {Offline: true, MeasuredAt: time.Now().Add(-5 * time.Minute)}}
	if _, offline := h.remoteOffline("dev"); offline {
		t.Fatal("a stale failed probe must not make the host offline")
	}
}

// Every other way to open a remote row is refused the same way: insert mode
// and creating a session (which attaches) on an offline host.
func TestRemoteOffline_OtherOpenPathsRefuse(t *testing.T) {
	h, _, lastSeen := offlineRemoteHome(t)
	want := "dev is offline (last seen " + lastSeen.Format("15:04") + "); retrying in 40s"
	if cmd := h.createRemoteSessionWithOptions("dev", session.RemoteAddOptions{}); cmd != nil {
		t.Fatal("create on an offline host must not start anything")
	}
	if h.err == nil || h.err.Error() != want {
		t.Fatalf("create: footer = %v", h.err)
	}
	h.clearError()
	if cmd := h.openRemoteShellHere("dev", "s1"); cmd != nil {
		t.Fatal("shell here on an offline host must not start anything")
	}
	if h.err == nil || h.err.Error() != want {
		t.Fatalf("shell here: footer = %v", h.err)
	}
	h.clearError()
	if !h.reportOfflineRemote("dev") || h.err == nil || h.err.Error() != want {
		t.Fatalf("insert mode: footer = %v", h.err)
	}
}

// The link probe does not dial a remote whose own poll already failed to
// dial while Tailscale reports its peer offline; any other remote is dialed.
func TestRemoteOffline_ProbeSkipsTailscaleOfflinePeer(t *testing.T) {
	withTempAgentDeckHome(t, `
[remotes.dev]
host = "me@pakbox"
`)
	bin := t.TempDir()
	marker := filepath.Join(bin, "dialed")
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho x >> "+marker+"\nexit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	h := newTestHomeWithItems(160, 40, nil)
	t.Cleanup(h.cancel)
	h.tailscalePeersFn = func(context.Context) session.TailscalePeers { return session.TailscalePeers{"pakbox": false} }
	h.remotePolls = map[string]session.RemotePollState{"dev": {Host: "me@pakbox", LastPollStatus: "timeout", Unreachable: true}}
	msg, _ := h.measureRemoteLatencies().(remoteLatenciesFetchedMsg)
	if lat := msg.latencies["dev"]; !lat.Offline || lat.MeasuredAt.IsZero() {
		t.Fatalf("an offline peer must read offline: %+v", lat)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("an offline peer of a failing remote must not be dialed")
	}
	// A remote whose polls work is dialed whatever Tailscale says about a
	// peer of the same name.
	h.remotePolls["dev"] = session.RemotePollState{Host: "me@pakbox", LastPollStatus: "ok"}
	h.measureRemoteLatencies()
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("a remote not known to be failing must still be dialed")
	}
}

// A slow host (timeout, link up) and a legacy record without the offline
// flag keep today's markers: only a poll that never reached sshd is offline.
func TestRemoteOffline_OnlyUnreachableHostsAreOffline(t *testing.T) {
	h, _, _ := offlineRemoteHome(t)
	h.remoteLatency["dev"] = session.RemoteLatency{MS: 40, MeasuredAt: time.Now()}
	if _, offline := h.remoteOffline("dev"); offline {
		t.Fatal("a host whose link answers is not offline")
	}
	h2, rs, _ := offlineRemoteHome(t)
	state := h2.remotePolls["dev"]
	state.Unreachable = false
	h2.remotePolls["dev"] = state
	if row := stripAnsi(remoteRowText(h2, rs)); !strings.Contains(row, "last known") {
		t.Fatalf("a timeout that reached the host keeps last known:\n%s", row)
	}
}

func TestFormatRemoteLastSeen(t *testing.T) {
	now := time.Date(2026, 11, 30, 16, 0, 0, 0, time.Local)
	if got := formatRemoteLastSeen(time.Date(2026, 11, 30, 15, 8, 0, 0, time.Local), now); got != "15:08" {
		t.Fatalf("today: %q", got)
	}
	if got := formatRemoteLastSeen(time.Date(2026, 11, 29, 15, 8, 0, 0, time.Local), now); got != "Nov 29 15:08" {
		t.Fatalf("yesterday: %q", got)
	}
	for d, want := range map[time.Duration]string{40 * time.Second: "40s", 500 * time.Millisecond: "1s", 90 * time.Second: "2m"} {
		if got := formatRemoteRetry(d); got != want {
			t.Fatalf("%v: %q want %q", d, got, want)
		}
	}
}

func TestRemoteOfflineMidnight(t *testing.T) {
	start := time.Date(2026, 12, 30, 23, 59, 30, 0, time.Local)
	for _, tc := range []struct {
		elapsed time.Duration
		want    string
	}{
		{0, "23:58"}, {time.Minute, "Dec 30 23:59"}, {100 * time.Second, "00:00"},
	} {
		now := start.Add(tc.elapsed)
		t.Run(now.Format(time.TimeOnly), func(t *testing.T) {
			o := remoteOfflineInfo{lastSeen: now.Add(-70 * time.Second), retryIn: 40 * time.Second}
			if got := o.headerNote(now); got != "offline since "+tc.want {
				t.Error(got)
			}
			if got := o.attachRefusal("dev", now); got != "dev is offline (last seen "+tc.want+"); retrying in 40s" {
				t.Error(got)
			}
		})
	}
}
