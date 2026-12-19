//go:build !windows

package tmux

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A confirmed kill and a successful in-flight listing can concern different names.
func TestIssue3634_SurvivorDuringRefresh(t *testing.T) {
	for _, tc := range []struct {
		name             string
		during, survives bool
	}{
		{"only-session", true, false},
		{"kill-after-refresh", false, true},
		{"kill-during-refresh", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, checkStart := coldRefusal(t)
			socket := s.SocketName
			t.Cleanup(ResetSocketSessionCacheForTest)
			refreshSocketSessionCache(socket, func(string) (map[string]struct{}, error) {
				names := map[string]struct{}{"gone": {}}
				if tc.survives {
					names["other"] = struct{}{}
				}
				if tc.during {
					forgetKilledSession(socket, "gone")
				}
				return names, nil
			})
			if !tc.during {
				forgetKilledSession(socket, "gone")
			}
			if got := serverKnownRunning(socket); got != tc.survives {
				t.Errorf("serverKnownRunning = %v, want %v", got, tc.survives)
			}
			if tc.survives {
				if present, fresh := sessionOnSocketFromCache(socket, "other"); !present || !fresh {
					t.Fatalf("missing survivor in listing: present=%v fresh=%v", present, fresh)
				}
				checkStart()
			}
		})
	}
}

func TestIssue3634_CachedCollisionWithRefusal(t *testing.T) {
	for _, name := range []string{"other-name", "same-name"} {
		t.Run(name, func(t *testing.T) {
			s, _, checkStart := coldRefusal(t)
			listed := "other"
			if name == "same-name" {
				listed = s.TmuxName()
			}
			// Publish a successful list-windows, then restore the refusing client.
			refusing := BinaryFor(s.SocketName)
			exe := writeTmuxStub(t, "echo '"+listed+"|1|0|@0|work'")
			SetSocketBinaries(map[string]string{s.SocketName: exe})
			RefreshSessionCache()
			SetSocketBinaries(map[string]string{s.SocketName: refusing})
			if present, fresh := defaultSocketListingFromCache(listed); !present || !fresh {
				t.Fatal("expected a fresh session listing")
			}
			if _, err := ListSessionNamesOnSocket(s.SocketName); err == nil || !socketRefusedRecently(s.SocketName) {
				t.Fatal("no recorded refusal")
			}
			checkStart()
		})
	}
}

func TestIssue3634_KernelSocketSpacing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux socket table")
	}
	old := procNetUnixPath
	procNetUnixPath = "/proc/net/unix"
	t.Cleanup(func() { procNetUnixPath = old; resetSocketHeldCacheForTest() })
	for _, name := range []string{"one space", "two  spaces", "one\ttab", "trailing  "} {
		path := filepath.Join(t.TempDir(), name)
		refusingSocketFile(t, path)
		raw, err := os.ReadFile(procNetUnixPath)
		if err != nil {
			t.Skipf("socket table unavailable: %v", err)
		}
		if !strings.Contains(string(raw), path+"\n") {
			t.Fatalf("bound path %q absent from table", path)
		}
		held := socketFileHeld(path)
		refused := IsRefusedSocketDiagnostic("no server running on " + path + "\n")
		if !held || !refused {
			t.Errorf("bound socket %q: held=%v retryable=%v", name, held, refused)
		}
	}
}

func TestIssue3634_OverlappingListingsAfterKills(t *testing.T) {
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	const socket = "overlap"
	key := serverPIDKey(SocketPathFor(socket))
	before := time.Now().Add(-time.Second)
	sessions := map[string]struct{}{"gone": {}, "also-gone": {}, "live": {}}
	retireListedSession(socket, "gone")
	retireListedSession(socket, "also-gone")
	// Two old snapshots publish in order. Both must respect both kills.
	recordServerListing(socket, sessions, before, sessionCacheTTL)
	at := before.Add(time.Millisecond)
	recordServerListing(socket, sessions, at, sessionCacheTTL)
	serverListingMu.Lock()
	expires := serverListings[key].expires
	serverListingMu.Unlock()
	if !serverKnownRunning(socket) || !expires.Equal(at.Add(sessionCacheTTL)) {
		t.Errorf("survivor lost or expiry changed: got %v, want %v", expires, at.Add(sessionCacheTTL))
	}
	retireListedSession(socket, "live")
	if serverKnownRunning(socket) {
		t.Error("an older listing restored a killed session")
	}
	recordServerListing(socket, map[string]struct{}{"gone": {}}, time.Now(), sessionCacheTTL)
	recordServerListing(socket, map[string]struct{}{}, before, sessionCacheTTL)
	if !serverKnownRunning(socket) {
		t.Error("a newer listing must be able to reintroduce a name")
	}
}

func TestIssue3634_KillDuringPrefetch(t *testing.T) {
	s, _, _ := coldRefusal(t)
	socket := s.SocketName
	resetInventoryForTest()
	t.Cleanup(resetInventoryForTest)
	exe := writeTmuxStub(t, inventoryShim(
		`list-windows) printf '%s\n' "${p}gone|1" "${p}live|1"; return 0;;`,
	))
	setSocketBinariesForTest(t, map[string]string{socket: exe})
	prefetchInventory(socket, []inventoryPart{inventoryWindows})
	forgetKilledSession(socket, "gone")
	// Model list-windows reading both names before the kill, but the
	// combined inventory command returning only after the kill.
	answered := time.Now()
	inventoryMu.Lock()
	listing, ok := inventory[socket][inventoryWindows]
	if ok {
		listing.at = answered
		inventory[socket][inventoryWindows] = listing
	}
	inventoryMu.Unlock()
	if !ok {
		t.Fatal("missing prefetched window listing")
	}
	RefreshSessionCache()
	if !serverKnownRunning(socket) {
		t.Fatal("prefetch lost the survivor")
	}
	key := serverPIDKey(SocketPathFor(socket))
	serverListingMu.Lock()
	expires := serverListings[key].expires
	serverListingMu.Unlock()
	if !expires.Equal(answered.Add(sessionCacheTTL)) {
		t.Error("prefetch changed the listing deadline")
	}
	forgetKilledSession(socket, "live")
	if serverKnownRunning(socket) {
		t.Error("prefetch resurrected the first killed session")
	}
}
