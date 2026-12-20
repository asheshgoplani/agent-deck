package tmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeInventoryTmux puts a fake tmux running script first on PATH and drops
// any parked inventory before and after the test.
func fakeInventoryTmux(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	resetInventoryForTest()
	t.Cleanup(resetInventoryForTest)
}

// inventoryShim is a fake tmux body that, like tmux, runs every command of a
// ";" sequence and leaves in $p the literal text the command's -F format
// starts with (its line prefix). cases are case arms for the commands.
func inventoryShim(cases ...string) string {
	return `run() {
 p=""
 prev=""
 for a in "$@"; do if [ "$prev" = -F ]; then p=${a%%#*}; fi; prev=$a; done
 while [ "$#" -gt 0 ]; do
  case "$1" in
` + strings.Join(cases, "\n") + `
  esac
  shift
 done
 return 0
}
first=1
for a in "$@"; do
 if [ "$first" = 1 ]; then set --; first=0; fi
 if [ "$a" = ";" ]; then run "$@" || exit 1; set --; else set -- "$@" "$a"; fi
done
run "$@" || exit 1
`
}

// TestPrefetchInventorySplitsOneClientIntoItsParts checks that each reader
// gets exactly the lines its own command would have printed, once.
func TestPrefetchInventorySplitsOneClientIntoItsParts(t *testing.T) {
	fakeInventoryTmux(t, inventoryShim(
		`list-sessions) printf '%s\n' "${p}alpha" "${p}beta"; return 0;;`,
		`list-clients) printf '%s\n' "${p}alpha	/dev/pts/1	/dev/pts/1	80x24	1700000000	me	0"; return 0;;`,
	))
	const socket = "inventory-split"
	PrefetchInventory([]string{socket}, func(string) bool { return true })

	names, err := InventorySessionNames(socket)
	if err != nil || len(names) != 2 {
		t.Fatalf("session names = %v, %v; want alpha and beta", names, err)
	}
	if _, ok := names["alpha"]; !ok {
		t.Fatalf("session names = %v, want alpha", names)
	}
	viewers, err := InventoryViewers(context.Background(), socket)
	if err != nil || len(viewers["alpha"]) != 1 || viewers["alpha"][0].Width != 80 {
		t.Fatalf("viewers = %v, %v; want one 80x24 viewer of alpha", viewers, err)
	}
	if _, ok := takeInventory(socket, inventorySessions); ok {
		t.Fatal("a prefetched part was handed out twice")
	}
}

// TestPrefetchInventoryFailures pins the error semantics: a client that never
// reached a server hands every part the error its own client would have got
// ("no server running" stays an authoritative empty answer); a sequence that
// stopped at a failing command parks nothing, so every reader asks tmux on
// its own; a timed-out client is unknown for every part.
func TestPrefetchInventoryFailures(t *testing.T) {
	t.Run("no server", func(t *testing.T) {
		fakeInventoryTmux(t, "echo 'no server running on /tmp/nowhere/x' >&2\nexit 1\n")
		const socket = "inventory-noserver"
		PrefetchInventory([]string{socket}, func(string) bool { return true })
		if _, ok := takeInventory(socket, inventoryViewers); !ok {
			t.Fatal("no viewer part parked for a socket without a server")
		}
		names, err := InventorySessionNames(socket)
		if err != nil || len(names) != 0 {
			t.Fatalf("session names = %v, %v; want an authoritative empty set", names, err)
		}
	})
	t.Run("failed command", func(t *testing.T) {
		fakeInventoryTmux(t, "echo 'ad-s|alpha'\necho 'unknown command: list-clients' >&2\nexit 1\n")
		const socket = "inventory-midchain"
		PrefetchInventory([]string{socket}, func(string) bool { return true })
		for _, part := range []inventoryPart{inventorySessions, inventoryViewers} {
			if l, ok := takeInventory(socket, part); ok {
				t.Fatalf("part %d parked after a failed sequence: %+v", part, l)
			}
		}
	})
	t.Run("timeout", func(t *testing.T) {
		fakeInventoryTmux(t, "exec sleep 5\n")
		prev := tmuxPollTimeout
		tmuxPollTimeout = 100 * time.Millisecond
		t.Cleanup(func() { tmuxPollTimeout = prev })
		const socket = "inventory-timeout"
		PrefetchInventory([]string{socket}, func(string) bool { return true })
		l, ok := takeInventory(socket, inventorySessions)
		if !ok || !l.expired {
			t.Fatalf("session part after a timeout = %+v, %v; want an expired listing", l, ok)
		}
		if names, err := sessionNamesFromListing(socket, l); !errors.Is(err, context.DeadlineExceeded) || names != nil {
			t.Fatalf("session names after a timeout = %v, %v; want unknown", names, err)
		}
		if v, err := InventoryViewers(context.Background(), socket); err == nil {
			t.Fatalf("viewers after a timeout = %v, want unknown", v)
		}
	})
}

// TestTakeInventoryDropsOldParts: a part older than inventoryMaxAge is not
// handed out, so a slow pass lists afresh.
func TestTakeInventoryDropsOldParts(t *testing.T) {
	resetInventoryForTest()
	t.Cleanup(resetInventoryForTest)
	inventoryMu.Lock()
	inventory["old"] = map[inventoryPart]tmuxListing{inventoryPanes: {at: time.Now().Add(-inventoryMaxAge - time.Second)}}
	inventoryMu.Unlock()
	if _, ok := takeInventory("old", inventoryPanes); ok {
		t.Fatal("an expired part was handed out")
	}
}

// TestTakeInventoryKeepsPublishedCachesFresh: a part may wait at most
// inventoryMaxAge, well inside the session cache TTL, so a cache published
// from it is not close to expiry; a part that waited 1s (the slow-prime
// rewarm bound) or more is not used.
func TestTakeInventoryKeepsPublishedCachesFresh(t *testing.T) {
	if inventoryMaxAge > sessionCacheTTL/2 {
		t.Fatalf("inventoryMaxAge = %s: a published cache could keep under half of the %s TTL", inventoryMaxAge, sessionCacheTTL)
	}
	resetInventoryForTest()
	t.Cleanup(resetInventoryForTest)
	inventoryMu.Lock()
	inventory["aged"] = map[inventoryPart]tmuxListing{
		inventoryWindows: {at: time.Now().Add(-time.Second)},
		inventoryPanes:   {at: time.Now().Add(-inventoryMaxAge / 2)},
	}
	inventoryMu.Unlock()
	if _, ok := takeInventory("aged", inventoryWindows); ok {
		t.Error("a part that waited 1s was handed out")
	}
	if _, ok := takeInventory("aged", inventoryPanes); !ok {
		t.Error("a part younger than inventoryMaxAge was not handed out")
	}
}

// TestPrefetchedListingAcquiredBeforeStateChangeIsNotPublished: a prefetched
// listing is valid only under the poll generation it was acquired in. A local
// start/kill between the prefetch and RefreshSessionCache must not let the old
// names be stamped with the new generation.
func TestPrefetchedListingAcquiredBeforeStateChangeIsNotPublished(t *testing.T) {
	resetInventoryForTest()
	t.Cleanup(resetInventoryForTest)
	prevPM := GetPipeManager()
	SetPipeManager(nil)
	t.Cleanup(func() { SetPipeManager(prevPM) })

	sessionCacheMu.Lock()
	prevData, prevTime, prevLists, prevEpoch := sessionCacheData, sessionCacheTime, sessionCacheListsDefault, sessionCacheEpoch
	sessionCacheMu.Unlock()
	windowCacheMu.Lock()
	prevWindows, prevWindowTime := windowCacheData, windowCacheTime
	windowCacheMu.Unlock()
	t.Cleanup(func() {
		sessionCacheMu.Lock()
		sessionCacheData, sessionCacheTime, sessionCacheListsDefault, sessionCacheEpoch = prevData, prevTime, prevLists, prevEpoch
		sessionCacheMu.Unlock()
		windowCacheMu.Lock()
		windowCacheData, windowCacheTime = prevWindows, prevWindowTime
		windowCacheMu.Unlock()
	})

	prevGen := pollStateEpoch.Load()
	t.Cleanup(func() { pollStateEpoch.Store(prevGen) })
	stamp := time.Now()
	sessionCacheMu.Lock()
	sessionCacheData = map[string]int64{"kept": 1}
	sessionCacheTime = stamp
	sessionCacheListsDefault = true
	sessionCacheEpoch = prevGen
	sessionCacheMu.Unlock()

	inventoryMu.Lock()
	inventory[strings.TrimSpace(DefaultSocketName())] = map[inventoryPart]tmuxListing{
		inventoryWindows: {out: []byte("stale|1700000000|0|@1|zsh\n"), at: time.Now(), epoch: prevGen, epochSet: true},
	}
	inventoryMu.Unlock()

	// Local state change after the prefetch acquired the listing.
	pollStateEpoch.Add(1)

	RefreshSessionCache()

	sessionCacheMu.RLock()
	_, kept := sessionCacheData["kept"]
	_, stale := sessionCacheData["stale"]
	gotStamp := sessionCacheTime
	sessionCacheMu.RUnlock()
	if !kept || stale || !gotStamp.Equal(stamp) {
		t.Fatalf("session cache = %v at %s, want the pre-change listing kept", sessionCacheData, gotStamp)
	}
}

// TestPrefetchedListingNeverReplacesNewerCache: a refresh that runs between
// the prefetch and its reader publishes a newer listing; the older part must
// not overwrite it.
func TestPrefetchedListingNeverReplacesNewerCache(t *testing.T) {
	fakeInventoryTmux(t, "echo 'unexpected tmux call' >&2\nexit 1\n")
	sessionCacheMu.Lock()
	prevS, prevST, prevL := sessionCacheData, sessionCacheTime, sessionCacheListsDefault
	sessionCacheMu.Unlock()
	paneCacheMu.Lock()
	prevP, prevPT := paneCacheData, paneCacheTime
	paneCacheMu.Unlock()
	t.Cleanup(func() {
		sessionCacheMu.Lock()
		sessionCacheData, sessionCacheTime, sessionCacheListsDefault = prevS, prevST, prevL
		sessionCacheMu.Unlock()
		paneCacheMu.Lock()
		paneCacheData, paneCacheTime = prevP, prevPT
		paneCacheMu.Unlock()
	})

	now := time.Now()
	older := now.Add(-100 * time.Millisecond)
	sessionCacheMu.Lock()
	sessionCacheData, sessionCacheTime, sessionCacheListsDefault = map[string]int64{"newer": 1}, now, true
	sessionCacheMu.Unlock()
	paneCacheMu.Lock()
	paneCacheData, paneCacheTime = map[string]PaneInfo{"newer": {}}, now
	paneCacheMu.Unlock()
	inventoryMu.Lock()
	inventory[strings.TrimSpace(DefaultSocketName())] = map[inventoryPart]tmuxListing{
		inventoryWindows: {out: []byte("older|1700000000|0|@1|zsh\n"), at: older},
		inventoryPanes:   {out: []byte("older|zsh|0|0|0|title\n"), at: older},
	}
	inventoryMu.Unlock()

	RefreshSessionCache()
	RefreshPaneInfoCache()

	sessionCacheMu.RLock()
	_, kept := sessionCacheData["newer"]
	_, replaced := sessionCacheData["older"]
	stamp := sessionCacheTime
	sessionCacheMu.RUnlock()
	if !kept || replaced || !stamp.Equal(now) {
		t.Errorf("session cache = %v at %s; want the newer listing kept", sessionCacheData, stamp)
	}
	paneCacheMu.RLock()
	_, kept = paneCacheData["newer"]
	_, replaced = paneCacheData["older"]
	pstamp := paneCacheTime
	paneCacheMu.RUnlock()
	if !kept || replaced || !pstamp.Equal(now) {
		t.Errorf("pane cache = %v at %s; want the newer listing kept", paneCacheData, pstamp)
	}
}

// TestSplitInventoryOutputRejectsStrayLines: any line that is not a whole
// line of a requested part rejects the whole inventory.
func TestSplitInventoryOutputRejectsStrayLines(t *testing.T) {
	const nonce = "00112233445566778899aabb"
	parts := []inventoryPart{inventorySessions, inventoryWindows}
	s := inventoryPrefix(nonce, inventorySessions)
	w := inventoryPrefix(nonce, inventoryWindows)
	good := s + "alpha\n" + w + "alpha|1|0|@1|zsh\n"
	if l, ok := splitInventoryOutput([]byte(good), nonce, parts, time.Now()); !ok ||
		string(l[inventorySessions].out) != "alpha\n" || string(l[inventoryWindows].out) != "alpha|1|0|@1|zsh\n" {
		t.Fatalf("clean output: %v, %v", l, ok)
	}
	if l, ok := splitInventoryOutput(nil, nonce, parts, time.Now()); !ok || len(l[inventorySessions].out) != 0 {
		t.Fatalf("empty output: %v, %v; want empty parts", l, ok)
	}
	for name, out := range map[string]string{
		"unprefixed line":    good + "victim|1|0|@9|x\n",
		"empty line":         s + "alpha\n\n" + w + "alpha|1|0|@1|zsh\n",
		"other nonce":        good + inventoryPrefix("ffeeddccbbaa998877665544", inventoryWindows) + "victim|1|0|@9|x\n",
		"static prefix":      good + "ad-w|victim|1|0|@9|x\n",
		"part not requested": good + inventoryPrefix(nonce, inventoryViewers) + "victim\ta\tb\t80x24\t1\tme\t0\n",
		"too few fields":     good + w + "victim\n",
		"newline in a field": s + "alpha\n" + w + "alpha|1|0|@1|z\nsh\n",
	} {
		if l, ok := splitInventoryOutput([]byte(out), nonce, parts, time.Now()); ok {
			t.Errorf("%s: accepted as %v", name, l)
		}
	}
}
