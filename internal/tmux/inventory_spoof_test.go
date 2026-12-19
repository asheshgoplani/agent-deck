package tmux

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// inventorySpoofTmux is a fake tmux that runs every command of a ";"
// sequence and prints, like tmux, the literal text each -F format starts
// with in front of every line. Its only pane runs a process whose argv[0]
// (pane_current_command) is the content of $INV_DIR/forged: a newline and a
// line that pretends to belong to another listing.
const inventorySpoofTmux = `#!/bin/sh
forged=$(cat "$INV_DIR/forged")
run() {
 p=""
 prev=""
 for a in "$@"; do if [ "$prev" = -F ]; then p=${a%%#*}; fi; prev=$a; done
 while [ "$#" -gt 0 ]; do
  case "$1" in
   list-sessions) printf '%s\n' "${p}alpha"; return 0;;
   list-windows) printf '%s\n' "${p}alpha|1700000000|0|@1|zsh"; return 0;;
   list-panes) printf '%s\n' "${p}alpha|${forged}|0|0|0|title"; return 0;;
   list-clients) return 0;;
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

// TestPrefetchInventoryCannotBeSpoofedByPaneOutput: tmux runs with -u, so
// it does not rewrite control bytes, and a pane process can put a newline
// in its argv[0]. A forged line that follows it, with the prefix of another
// part of the inventory (the session cache's windows, the viewers), must not
// reach that part: not with the fixed prefix an older build used, and not
// with a guessed one.
func TestPrefetchInventoryCannotBeSpoofedByPaneOutput(t *testing.T) {
	forgeries := map[string]string{
		"static prefix": "sh\nad-w|victim|1700000000|0|@9|deckbox\nad-c|victim\t/dev/pts/9\t/dev/pts/9\t80x24\t1700000000\tme\t0\nad-s|victim",
		"guessed nonce": "sh\nad-0123456789abcdef-w|victim|1700000000|0|@9|deckbox\nad-0123456789abcdef-c|victim\t/dev/pts/9\t/dev/pts/9\t80x24\t1700000000\tme\t0\nad-0123456789abcdef-s|victim",
	}
	for name, forged := range forgeries {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(inventorySpoofTmux), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "forged"), []byte(forged), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("INV_DIR", dir)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			resetInventoryForTest()
			t.Cleanup(resetInventoryForTest)
			sessionCacheMu.Lock()
			prevData, prevTime, prevListed := sessionCacheData, sessionCacheTime, sessionCacheListsDefault
			sessionCacheMu.Unlock()
			t.Cleanup(func() {
				sessionCacheMu.Lock()
				sessionCacheData, sessionCacheTime, sessionCacheListsDefault = prevData, prevTime, prevListed
				sessionCacheMu.Unlock()
			})

			socket := DefaultSocketName()
			PrefetchInventory([]string{socket}, func(string) bool { return true })

			RefreshSessionCache()
			sessionCacheMu.RLock()
			_, victim := sessionCacheData["victim"]
			_, alpha := sessionCacheData["alpha"]
			sessionCacheMu.RUnlock()
			if victim {
				t.Error("a forged list-windows line made session victim exist in the session cache")
			}
			if !alpha {
				t.Error("session alpha missing from the session cache")
			}

			viewers, err := InventoryViewers(context.Background(), socket)
			if err != nil {
				t.Fatalf("viewers: %v", err)
			}
			if len(viewers["victim"]) != 0 {
				t.Errorf("a forged list-clients line gave victim viewers: %v", viewers["victim"])
			}

			names, err := InventorySessionNames(socket)
			if err != nil {
				t.Fatalf("session names: %v", err)
			}
			if _, ok := names["victim"]; ok {
				t.Error("a forged list-sessions line made session victim exist")
			}
			if _, ok := names["alpha"]; !ok {
				t.Errorf("session names = %v, want alpha", names)
			}
		})
	}
}
