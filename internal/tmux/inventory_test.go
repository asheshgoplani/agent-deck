package tmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

// TestPrefetchInventorySplitsOneClientIntoItsParts checks that each reader
// gets exactly the lines its own command would have printed, once.
func TestPrefetchInventorySplitsOneClientIntoItsParts(t *testing.T) {
	fakeInventoryTmux(t, `printf 'ad-s|alpha\nad-s|beta\nad-c|alpha\t/dev/pts/1\t/dev/pts/1\t80x24\t1700000000\tme\t0\n'`)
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

// TestTakeInventoryDropsOldParts: a part older than the session cache TTL is
// not handed out, so a slow pass lists afresh.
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
