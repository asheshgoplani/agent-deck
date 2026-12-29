//go:build !windows

package tmux

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Simulate a full accept queue and log every client, including any unsafe
// attempts to replace the socket. Start cold, without owner or listing.
func coldRefusal(t *testing.T) (*Session, string, func()) {
	t.Helper()
	hideKernelSocketTable(t)
	socket, path := refusingSocketOnly(t)
	previousDefault := DefaultSocketName()
	SetDefaultSocketName(socket)
	t.Cleanup(func() {
		SetDefaultSocketName(previousDefault)
		invalidateSessionAndPaneCaches()
		forgetNoServerProof(socket)
	})
	log := filepath.Join(t.TempDir(), "clients")
	exe := writeTmuxStub(t, "if [ \"$1\" = '-V' ]; then echo 'tmux 3.8a'; exit 0; fi\n"+
		"echo \"$@\" >>'"+log+"'\necho 'no server running on "+path+"' >&2\nexit 1")
	setSocketBinariesForTest(t, map[string]string{socket: exe})
	s := NewSession("busy", t.TempDir())
	s.SocketName = socket
	return s, path, func() {
		t.Helper()
		before := s.Name
		err := s.Start("")
		calls, readErr := os.ReadFile(log)
		if readErr != nil || !errors.Is(err, ErrServerRefused) || before != s.Name || strings.Contains(string(calls), "new-session") {
			t.Errorf("want retry before rename or spawn, got name=%q err=%v clients=%q readErr=%v", s.Name, err, calls, readErr)
		}
	}
}

func TestIssue3634_OwnerLearnedAfterRefusal(t *testing.T) {
	pid := privateTmuxServerPID(t)
	s, path, checkStart := coldRefusal(t)
	if s.ExistsState() != LivenessAbsent || !socketProvenServerless(s.SocketName) {
		t.Fatal("cold refusal did not prime a negative verdict")
	}
	// Record via an alias while tmux's diagnostic names the real directory.
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(os.Getenv("TMUX_TMPDIR"), link); err != nil {
		t.Fatal(err)
	}
	t.Run("record", func(t *testing.T) {
		t.Setenv("TMUX_TMPDIR", link)
		RecordServerPID(s.SocketName, pid)
	})
	t.Cleanup(func() { forgetServerPIDForTest(path) })
	if socketProvenServerless(s.SocketName) || s.ExistsState() != LivenessIndeterminate {
		t.Error("a short-lived absence proof hid a newer owner")
	}
	time.Sleep(noServerProofTTL + 30*time.Millisecond)
	if !socketFileHeld(path) || !serverKnownRunning(s.SocketName) {
		t.Error("cached negative socket check hid a live owner")
	}
	checkStart()
}

func TestIssue3634_PartialRefreshProtectsOnlyListedServer(t *testing.T) {
	s, path, checkStart := coldRefusal(t)
	socket := s.SocketName
	publish := func(sock string, names ...string) {
		t.Helper()
		sessions := map[string]int64{}
		for _, name := range names {
			sessions[name] = 1
		}
		mergeAndPublishSocketPaneCaches(map[string]SocketPaneRefreshResult{sock: {Sessions: sessions, Panes: map[string]PaneInfo{"other": {}}}}, true, false)
	}
	if s.ExistsState() != LivenessAbsent {
		t.Fatal("expected cold refusal")
	}
	publish(socket, "other", "survivor")
	forgetKilledSession(socket, "other")
	publish("another-socket", "other")
	if _, fresh := defaultSocketListingFromCache("unlisted"); fresh {
		t.Error("another socket proved absence")
	}
	if !serverKnownRunning(socket) || !IsRefusedSocketDiagnostic("no server running on "+path) || socketProvenServerless(socket) {
		t.Error("partial refresh lost the surviving session or reused an old absence proof")
	}
	checkStart()
	forgetKilledSession(socket, "survivor")
	publish("another-socket", "other")
	if serverKnownRunning(socket) {
		t.Error("partial refresh resurrected a confirmed kill")
	}
	publish(socket, "returned")
	publish(socket)
	if serverKnownRunning(socket) {
		t.Error("authoritative empty listing did not retire the guard")
	}
}

func TestIssue3634_ListingHasOwnLifetime(t *testing.T) {
	s, _, _ := coldRefusal(t)
	socket := s.SocketName
	publishListingForTest(t, socket)
	if !serverKnownRunning(socket) {
		t.Fatal("missing initial listing")
	}
	t.Run("same name in another directory", func(t *testing.T) {
		t.Setenv("TMUX_TMPDIR", t.TempDir())
		if serverKnownRunning(socket) {
			t.Error("listing leaked across socket paths")
		}
	})
	time.Sleep(sessionCacheTTL / 2)
	publishOnlyOtherSocketForTest(t, true)
	if !serverKnownRunning(socket) {
		t.Error("unrelated update shortened the original lifetime")
	}
	time.Sleep(sessionCacheTTL/2 + 50*time.Millisecond)
	if serverKnownRunning(socket) || !serverKnownRunning("sock-other") {
		t.Error("each socket must expire from its own last update")
	}
}

func TestIssue3634_ListingThenFailedRefresh(t *testing.T) {
	s, _, checkStart := coldRefusal(t)
	socket := s.SocketName
	refreshSocketSessionCache(socket, func(string) (map[string]struct{}, error) { return map[string]struct{}{"live": {}}, nil })
	refreshSocketSessionCache(socket, defaultListSessionsOnSocket)
	if !serverKnownRunning(socket) {
		t.Error("failed refresh erased the last success")
	}
	checkStart()
}

// A refresh can finish collecting a response before a confirmed kill,
// but publish afterward. The old response must not re-arm the guard.
func TestIssue3634_KillDuringRefresh(t *testing.T) {
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	const socket = "before-kill"
	t.Cleanup(ResetSocketSessionCacheForTest)
	t.Cleanup(invalidateSessionAndPaneCaches)
	t.Run("isolated", func(t *testing.T) {
		refreshSocketSessionCache(socket, func(string) (map[string]struct{}, error) {
			names := map[string]struct{}{"gone": {}}
			forgetKilledSession(socket, "gone")
			return names, nil
		})
		if serverKnownRunning(socket) {
			t.Error("late isolated listing resurrected the last session")
		}
	})
	t.Run("panes", func(t *testing.T) {
		ResetSocketSessionCacheForTest()
		before := socketPaneMergedHook
		t.Cleanup(func() { socketPaneMergedHook = before })
		socketPaneMergedHook = func() { forgetKilledSession(socket, "gone") }
		mergeAndPublishSocketPaneCaches(map[string]SocketPaneRefreshResult{socket: {Sessions: map[string]int64{"gone": time.Now().Unix()}}}, false, false)
		if serverKnownRunning(socket) {
			t.Error("late pane listing resurrected the last session")
		}
	})
}

// Expire only this server. The merged cache has a separate clock.
func expireServerListingForTest(socket string) {
	key := serverPIDKey(SocketPathFor(socket))
	serverListingMu.Lock()
	defer serverListingMu.Unlock()
	listing := serverListings[key]
	listing.expires = time.Time{}
	serverListings[key] = listing
}
