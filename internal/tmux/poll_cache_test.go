package tmux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPollCache_BoundedTTLAndFingerprint(t *testing.T) {
	now := time.Unix(1000, 0)
	prevNow := pollCacheNow
	pollCacheNow = func() time.Time { return now }
	t.Cleanup(func() { pollCacheNow = prevNow })

	c := newPollCache(2*time.Second, 2)
	c.put("a", "fp1", []byte("A1"))
	payload, ok := c.get("a", "fp1")
	if !ok || string(payload) != "A1" {
		t.Fatalf("fresh hit = %q, %v; want A1, true", payload, ok)
	}
	payload[0] = 'X'
	if payload, ok = c.get("a", "fp1"); !ok || string(payload) != "A1" {
		t.Fatalf("mutating a returned payload changed the cache: %q, %v", payload, ok)
	}
	if _, ok := c.get("a", "different-fp"); ok {
		t.Fatal("fingerprint mismatch was served from cache")
	}
	c.put("a", "fp2", []byte("A2"))
	if payload, ok = c.get("a", "fp2"); !ok || string(payload) != "A2" {
		t.Fatalf("new fingerprint = %q, %v; want A2, true", payload, ok)
	}

	now = now.Add(2 * time.Second)
	if _, ok := c.get("a", "fp2"); ok {
		t.Fatal("entry survived past its TTL")
	}

	// Bounded: maxEntries=2, oldest evicted.
	c.put("x", "1", []byte("x"))
	now = now.Add(time.Second)
	c.put("y", "1", []byte("y"))
	now = now.Add(time.Second)
	c.put("z", "1", []byte("z"))
	if _, ok := c.get("x", "1"); ok {
		t.Fatal("oldest entry was not evicted")
	}
	if got := c.len(); got != 2 {
		t.Fatalf("cache size = %d, want 2", got)
	}
	c.invalidate("y")
	if _, ok := c.get("y", "1"); ok {
		t.Fatal("invalidate did not drop the entry")
	}
	c.clear()
	if got := c.len(); got != 0 {
		t.Fatalf("clear left %d entries", got)
	}
}

func writeFakePollTmux(t *testing.T) (logPath, sessionsPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "argv.log")
	sessionsPath = filepath.Join(dir, "sessions")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_TMUX_LOG"
cmd=""
while [ $# -gt 0 ]; do
	case "$1" in
	-L|-S) shift 2 ;;
	-u) shift ;;
	*) cmd="$1"; shift; break ;;
	esac
done
if [ "$cmd" = "list-sessions" ]; then
	cat "$FAKE_TMUX_SESSIONS"
	exit 0
fi
if [ "$cmd" = "list-clients" ]; then
	printf '0|/dev/pts/fallback\n'
	exit 0
fi
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TMUX_LOG", logPath)
	t.Setenv("FAKE_TMUX_SESSIONS", sessionsPath)
	if err := os.WriteFile(sessionsPath, []byte("alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return logPath, sessionsPath
}

func countFakeTmuxCalls(t *testing.T, logPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func TestListSessionNamesOnSocket_CachesAndInvalidatesOnStateChange(t *testing.T) {
	logPath, sessionsPath := writeFakePollTmux(t)
	now := time.Unix(2000, 0)
	prevNow := pollCacheNow
	pollCacheNow = func() time.Time { return now }
	t.Cleanup(func() { pollCacheNow = prevNow })

	socket := fmt.Sprintf("pollcache-listing-%d", os.Getpid())
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	sessionNamesCache.clear()
	t.Cleanup(sessionNamesCache.clear)

	names, err := ListSessionNamesOnSocket(socket)
	if err != nil || len(names) != 1 {
		t.Fatalf("first listing = %v, %v; want alpha", names, err)
	}
	if got := len(countFakeTmuxCalls(t, logPath)); got != 1 {
		t.Fatalf("first listing ran %d tmux commands, want 1", got)
	}

	// Same state: cache hit, no new client.
	names, err = ListSessionNamesOnSocket(socket)
	if err != nil || len(names) != 1 {
		t.Fatalf("cached listing = %v, %v; want alpha", names, err)
	}
	if got := len(countFakeTmuxCalls(t, logPath)); got != 1 {
		t.Fatalf("cached lookup ran %d tmux commands, want 1", got)
	}

	// A new tmux session appears, but the entry is still within its TTL and
	// the process has not observed a state change yet: the bounded cache
	// answers until the state-change invalidation or TTL arrives.
	if err := os.WriteFile(sessionsPath, []byte("alpha\nbeta\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if names, _ = ListSessionNamesOnSocket(socket); len(names) != 1 {
		t.Fatalf("within-TTL listing = %v, want cached alpha", names)
	}

	// Local state change bumps the poll epoch; fingerprint mismatch drops
	// the old entry immediately.
	noteSessionStateChanged(socket)
	names, err = ListSessionNamesOnSocket(socket)
	if err != nil || len(names) != 2 {
		t.Fatalf("listing after state change = %v, %v; want alpha,beta", names, err)
	}
	if got := len(countFakeTmuxCalls(t, logPath)); got != 2 {
		t.Fatalf("after state change ran %d tmux commands, want 2", got)
	}

	// An external change with no local event is picked up when the TTL ends.
	if err := os.WriteFile(sessionsPath, []byte("gamma\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if names, _ = ListSessionNamesOnSocket(socket); len(names) != 2 {
		t.Fatalf("before TTL expiry = %v, want alpha,beta", names)
	}
	now = now.Add(sessionNamesCacheTTL + time.Millisecond)
	names, err = ListSessionNamesOnSocket(socket)
	if err != nil || len(names) != 1 {
		t.Fatalf("listing after TTL = %v, %v; want gamma", names, err)
	}
	if got := len(countFakeTmuxCalls(t, logPath)); got != 3 {
		t.Fatalf("after TTL ran %d tmux commands, want 3", got)
	}
}

func TestListSessionNamesOnSocket_DefaultUsesPublishedSessionCache(t *testing.T) {
	logPath, sessionsPath := writeFakePollTmux(t)
	if err := os.WriteFile(sessionsPath, []byte("sess-from-tmux\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := fmt.Sprintf("pollcache-default-%d", os.Getpid())
	prevSocket := DefaultSocketName()
	SetDefaultSocketName(socket)
	t.Cleanup(func() { SetDefaultSocketName(prevSocket) })
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	sessionNamesCache.clear()
	t.Cleanup(sessionNamesCache.clear)

	sessionCacheMu.Lock()
	prevData, prevTime, prevLists, prevEpoch := sessionCacheData, sessionCacheTime, sessionCacheListsDefault, sessionCacheEpoch
	sessionCacheData = map[string]int64{"sess-published": 1}
	sessionCacheTime = time.Now()
	sessionCacheListsDefault = true
	sessionCacheEpoch = pollStateEpoch.Load()
	sessionCacheMu.Unlock()
	t.Cleanup(func() {
		sessionCacheMu.Lock()
		sessionCacheData, sessionCacheTime, sessionCacheListsDefault, sessionCacheEpoch = prevData, prevTime, prevLists, prevEpoch
		sessionCacheMu.Unlock()
		ResetSocketSessionCacheForTest()
	})

	names, err := ListSessionNamesOnSocket(socket)
	if err != nil || len(names) != 1 {
		t.Fatalf("published listing = %v, %v; want sess-published", names, err)
	}
	if _, ok := names["sess-published"]; !ok {
		t.Fatalf("published listing = %v, missing sess-published", names)
	}
	if got := len(countFakeTmuxCalls(t, logPath)); got != 0 {
		t.Fatalf("fresh published cache started %d tmux commands, want 0", got)
	}

	// A local state change invalidates the published snapshot for listing
	// reads (epoch mismatch), so the new session is visible immediately.
	noteSessionStateChanged(socket)
	names, err = ListSessionNamesOnSocket(socket)
	if err != nil || len(names) != 1 {
		t.Fatalf("listing after state change = %v, %v; want sess-from-tmux", names, err)
	}
	if _, ok := names["sess-from-tmux"]; !ok {
		t.Fatalf("listing after state change = %v, want sess-from-tmux", names)
	}
	if got := len(countFakeTmuxCalls(t, logPath)); got != 1 {
		t.Fatalf("after state change ran %d tmux commands, want 1", got)
	}
}

func TestRefreshStatusBarImmediate_ReusesPollSnapshotClients(t *testing.T) {
	logPath, _ := writeFakePollTmux(t)
	socket := fmt.Sprintf("pollcache-statusbar-%d", os.Getpid())
	prevSocket := DefaultSocketName()
	SetDefaultSocketName(socket)
	t.Cleanup(func() { SetDefaultSocketName(prevSocket) })
	t.Setenv("TMUX_TMPDIR", t.TempDir())

	prevRun := pollSnapshotRun
	prevPM := GetPipeManager()
	SetPipeManager(nil)
	pollSnapshotRun = func(ctx context.Context, socket string, args []string) ([]byte, error) {
		var b strings.Builder
		section := 0
		for i := 0; i < len(args); i++ {
			if args[i] == "display-message" && i+2 < len(args) && args[i+1] == "-p" {
				switch section {
				case 0:
					b.WriteString("agentdeck_a|1700000100|0|@1|main\n")
				case 1:
					b.WriteString("agentdeck_a|1700000100|claude|0|0|0|Claude\n")
				case 2:
					b.WriteString("agentdeck_a|0|/dev/pts/7\n")
					b.WriteString("agentdeck_a|1|/dev/pts/control\n")
				}
				b.WriteString(args[i+2] + "\n")
				section++
			}
		}
		return []byte(b.String()), nil
	}
	forgetPollSnapshot()
	invalidateSessionAndPaneCaches()
	invalidateWindowCache()
	t.Cleanup(func() {
		pollSnapshotRun = prevRun
		SetPipeManager(prevPM)
		forgetPollSnapshot()
		invalidateSessionAndPaneCaches()
		invalidateWindowCache()
	})

	if err := takePollSnapshot(time.Now(), false); err != nil {
		t.Fatalf("takePollSnapshot: %v", err)
	}
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RefreshStatusBarImmediate(); err != nil {
		t.Fatalf("RefreshStatusBarImmediate: %v", err)
	}
	calls := countFakeTmuxCalls(t, logPath)
	if len(calls) != 1 {
		t.Fatalf("status bar refresh ran %d tmux commands, want 1 refresh-client:\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if !strings.Contains(calls[0], "refresh-client") || !strings.Contains(calls[0], "/dev/pts/7") {
		t.Fatalf("status bar refresh command = %q, want refresh-client for /dev/pts/7", calls[0])
	}
	if strings.Contains(calls[0], "/dev/pts/control") {
		t.Fatalf("control-mode client was refreshed: %q", calls[0])
	}
	if strings.Contains(calls[0], "list-clients") {
		t.Fatalf("fresh snapshot did not avoid list-clients: %q", calls[0])
	}
}
