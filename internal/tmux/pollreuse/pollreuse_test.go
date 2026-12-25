package pollreuse_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// fakeListSessionsTmux answers a `list-sessions` client and logs each
// invocation's argv on one line, so a test can count how many probes ran.
const fakeListSessionsTmux = `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_TMUX_LOG"
while [ $# -gt 0 ]; do
	case "$1" in
	-u) shift ;;
	-L|-S) shift 2 ;;
	*) break ;;
	esac
done
if [ "$1" = "list-sessions" ]; then
	printf 'sess-a\nsess-b\n'
fi
exit 0
`

func setupFakeTmux(t *testing.T) (logPath string, count func() int) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "calls")
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(fakeListSessionsTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TMUX_LOG", logPath)
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	return logPath, func() int {
		b, _ := os.ReadFile(logPath)
		return len(strings.Split(strings.TrimSpace(string(b)), "\n"))
	}
}

// TestListSessionNamesOnSocketReused_ReusesWithinMaxAge pins the opt-in reuse
// path: a non-default socket answers from the bounded listing cache on a
// second call inside maxAge instead of forking list-sessions again.
func TestListSessionNamesOnSocketReused_ReusesWithinMaxAge(t *testing.T) {
	_, probes := setupFakeTmux(t)
	prior := tmux.DefaultSocketName()
	tmux.SetDefaultSocketName("default-sock")
	t.Cleanup(func() { tmux.SetDefaultSocketName(prior) })
	tmux.InvalidatePollCaches()
	t.Cleanup(tmux.InvalidatePollCaches)

	socket := "reuse-sock"
	names, err := tmux.ListSessionNamesOnSocketReused(socket, time.Second)
	if err != nil {
		t.Fatalf("first call: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("first call names = %v, want 2", names)
	}
	if got := probes(); got != 1 {
		t.Fatalf("first call started %d probes, want 1", got)
	}

	names2, err := tmux.ListSessionNamesOnSocketReused(socket, time.Second)
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if len(names2) != 2 {
		t.Fatalf("second call names = %v, want 2", names2)
	}
	if got := probes(); got != 1 {
		t.Fatalf("second call within maxAge started %d probes, want 1 (reuse)", got)
	}
}

// TestListSessionNamesOnSocketReused_ShorterMaxAgeBypasses pins that a caller's
// maxAge caps the reuse window: a shorter maxAge than the cache TTL forces a
// fresh probe instead of reusing the entry.
func TestListSessionNamesOnSocketReused_ShorterMaxAgeBypasses(t *testing.T) {
	_, probes := setupFakeTmux(t)
	prior := tmux.DefaultSocketName()
	tmux.SetDefaultSocketName("default-sock")
	t.Cleanup(func() { tmux.SetDefaultSocketName(prior) })
	tmux.InvalidatePollCaches()
	t.Cleanup(tmux.InvalidatePollCaches)

	socket := "cap-sock"
	// Prime the cache with a long maxAge so the entry is stored.
	if _, err := tmux.ListSessionNamesOnSocketReused(socket, time.Second); err != nil {
		t.Fatalf("prime: %v", err)
	}
	if got := probes(); got != 1 {
		t.Fatalf("prime started %d probes, want 1", got)
	}

	// Age the entry past a much shorter maxAge, then ask with that maxAge:
	// the lookup must bypass the entry and probe again.
	time.Sleep(5 * time.Millisecond)
	if _, err := tmux.ListSessionNamesOnSocketReused(socket, time.Millisecond); err != nil {
		t.Fatalf("short maxAge: %v", err)
	}
	if got := probes(); got != 2 {
		t.Fatalf("short maxAge started %d probes, want 2 (bypass)", got)
	}
}

// TestListSessionNamesOnSocketReused_BypassesWhenMaxAgeZero pins the explicit
// bypass: maxAge <= 0 always takes a fresh listing.
func TestListSessionNamesOnSocketReused_BypassesWhenMaxAgeZero(t *testing.T) {
	_, probes := setupFakeTmux(t)
	prior := tmux.DefaultSocketName()
	tmux.SetDefaultSocketName("default-sock")
	t.Cleanup(func() { tmux.SetDefaultSocketName(prior) })
	tmux.InvalidatePollCaches()
	t.Cleanup(tmux.InvalidatePollCaches)

	socket := "bypass-sock"
	for i := 0; i < 2; i++ {
		if _, err := tmux.ListSessionNamesOnSocketReused(socket, 0); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if got := probes(); got != 2 {
		t.Fatalf("maxAge=0 started %d probes, want 2 (no reuse)", got)
	}
}

// TestInvalidatePollCaches_ForcesReprobe pins that an explicit invalidation
// drops the cached listing so the next reused call probes tmux again.
func TestInvalidatePollCaches_ForcesReprobe(t *testing.T) {
	_, probes := setupFakeTmux(t)
	prior := tmux.DefaultSocketName()
	tmux.SetDefaultSocketName("default-sock")
	t.Cleanup(func() { tmux.SetDefaultSocketName(prior) })
	tmux.InvalidatePollCaches()
	t.Cleanup(tmux.InvalidatePollCaches)

	socket := "invalidate-sock"
	if _, err := tmux.ListSessionNamesOnSocketReused(socket, time.Second); err != nil {
		t.Fatalf("prime: %v", err)
	}
	if got := probes(); got != 1 {
		t.Fatalf("prime started %d probes, want 1", got)
	}

	tmux.InvalidatePollCaches()
	if _, err := tmux.ListSessionNamesOnSocketReused(socket, time.Second); err != nil {
		t.Fatalf("after invalidate: %v", err)
	}
	if got := probes(); got != 2 {
		t.Fatalf("after invalidate started %d probes, want 2 (cache dropped)", got)
	}
}

// fakeBatchTmux answers a prefetch inventory and the ordinary list-windows
// warm-up. Prefetched lines carry the part's nonce prefix so
// PrefetchInventory can split them; ordinary lines are the "kept" baseline.
const fakeBatchTmux = `#!/bin/sh
run() {
	p=""
	prev=""
	for a in "$@"; do
		if [ "$prev" = -F ]; then p=${a%%#*}; fi
		prev=$a
	done
	while [ "$#" -gt 0 ]; do
		case "$1" in
		list-windows)
			if [ -n "$p" ]; then
				printf '%s%s\n' "$p" "stale|1700000000|0|@1|zsh"
			else
				printf 'kept|1700000000|0|@1|zsh\n'
			fi
			return 0
			;;
		list-panes|list-clients)
			return 0
			;;
		esac
		shift
	done
	return 0
}
first=1
for a in "$@"; do
	if [ "$first" = 1 ]; then set --; first=0; fi
	if [ "$a" = ";" ]; then
		run "$@" || exit 1
		set --
	else
		set -- "$@" "$a"
	fi
done
run "$@" || exit 1
`

// TestPrefetchedListingAcquiredBeforeStateChangeIsNotPublished pins the
// acquisition epoch on prefetched inventory: a local state change after the
// prefetch must prevent the old names from replacing the published cache.
func TestPrefetchedListingAcquiredBeforeStateChangeIsNotPublished(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(fakeBatchTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX_TMPDIR", t.TempDir())

	const socket = "prefetch-epoch-sock"
	prior := tmux.DefaultSocketName()
	tmux.SetDefaultSocketName(socket)
	t.Cleanup(func() { tmux.SetDefaultSocketName(prior) })
	prevPM := tmux.GetPipeManager()
	tmux.SetPipeManager(nil)
	t.Cleanup(func() { tmux.SetPipeManager(prevPM) })
	tmux.InvalidatePollCaches()
	t.Cleanup(tmux.InvalidatePollCaches)

	// Baseline listing, then a prefetch acquired under the same generation.
	tmux.RefreshSessionCache()
	tmux.PrefetchInventory([]string{socket}, nil)
	// A local start/kill after the prefetch moves the poll generation.
	tmux.InvalidatePollCaches()

	tmux.RefreshSessionCache()

	if !(&tmux.Session{Name: "kept", SocketName: socket}).ExistsCached() {
		t.Fatal("baseline listing was replaced by the stale prefetched listing")
	}
	if (&tmux.Session{Name: "stale", SocketName: socket}).ExistsCached() {
		t.Fatal("prefetched listing from before the state change was published")
	}
}
