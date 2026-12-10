package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContainsBrailleChar(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{"empty string", "", false},
		{"plain text", "hello world", false},
		{"done marker only", "✳ Working on tests", false},
		{"braille spinner frame", "⠋ Testing something", true},
		{"braille at end", "Testing ⠙", true},
		{"braille in middle", "task ⠹ running", true},
		{"range start U+2800", string(rune(0x2800)), true},
		{"range end U+28FF", string(rune(0x28FF)), true},
		{"just below range U+27FF", string(rune(0x27FF)), false},
		{"just above range U+2900", string(rune(0x2900)), false},
		{"all 10 spinner frames", "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏", true},
		{"unicode non-braille", "✨ Done", false},
		{"mixed braille and done", "⠋ ✳ mixed", true}, // braille takes priority in detection
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := containsBrailleChar(tt.input)
			if got != tt.want {
				t.Errorf("containsBrailleChar(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestContainsDoneMarker(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{"empty string", "", false},
		{"plain text", "hello world", false},
		{"eight-spoked asterisk ✳", "✳ Worked for 54s", true},
		{"heavy asterisk ✻", "✻ Done", true},
		{"heavy teardrop-spoked asterisk ✽", "✽ Complete", true},
		{"six-pointed star ✶", "✶ Finished", true},
		{"four teardrop-spoked asterisk ✢", "✢ Ready", true},
		{"regular asterisk", "* not a marker", false},
		{"braille char only", "⠋ Testing", false},
		{"marker at end", "Done ✳", true},
		{"marker in middle", "task ✳ status", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := containsDoneMarker(tt.input)
			if got != tt.want {
				t.Errorf("containsDoneMarker(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestAnalyzePaneTitle(t *testing.T) {
	tests := []struct {
		name    string
		title   string
		command string
		want    TitleState
	}{
		// Working state: Braille spinner present
		{"braille spinner + claude", "⠂ Testing Papaorch", "claude", TitleStateWorking},
		{"braille spinner + bash", "⠋ Running tools", "bash", TitleStateWorking}, // bash during tool use
		{"braille spinner only", "⠹", "claude", TitleStateWorking},

		// Done state: done marker present (regardless of current command)
		{"done marker + claude", "✳ Worked for 54s", "claude", TitleStateDone},
		{"heavy asterisk + claude", "✻ Ready", "claude", TitleStateDone},
		{"done + node", "✳ Complete", "node", TitleStateDone},
		{"done marker + bash", "✳ Worked for 54s", "bash", TitleStateDone},
		{"done marker + zsh", "✻ Done", "zsh", TitleStateDone},
		{"done marker + fish", "✽ Complete", "fish", TitleStateDone},

		// Unknown state: no recognized pattern
		{"plain title", "my-session", "claude", TitleStateUnknown},
		{"empty title", "", "claude", TitleStateUnknown},
		{"empty both", "", "", TitleStateUnknown},
		{"regular asterisk", "* task", "bash", TitleStateUnknown},
		{"gemini title", "Gemini CLI", "gemini", TitleStateUnknown},

		// Edge cases
		{"braille + done marker", "⠋ ✳ mixed signals", "claude", TitleStateWorking}, // braille wins
		{"done + version string", "✳ claude v2.1.25", "claude", TitleStateDone},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AnalyzePaneTitle(tt.title, tt.command)
			if got != tt.want {
				t.Errorf("AnalyzePaneTitle(%q, %q) = %v, want %v", tt.title, tt.command, got, tt.want)
			}
		})
	}
}

func TestRefreshPaneInfoCache(t *testing.T) {
	skipIfNoTmuxServer(t)

	// Create a test session to ensure there's at least one pane
	sessName := SessionPrefix + "title_detection_test"
	cmd := exec.Command("tmux", "new-session", "-d", "-s", sessName)
	if err := cmd.Run(); err != nil {
		t.Fatalf("Failed to create test session: %v", err)
	}
	defer func() {
		_ = exec.Command("tmux", "kill-session", "-t", sessName).Run()
	}()

	// Refresh the cache
	RefreshPaneInfoCache()

	// Verify cache was populated
	info, ok := GetCachedPaneInfo(sessName)
	if !ok {
		t.Fatal("Expected to find test session in pane cache")
	}

	// The title might be empty or the session name; command should be a shell
	if info.CurrentCommand == "" {
		t.Error("Expected non-empty CurrentCommand for test session")
	}

	// Verify a non-existent session is not in cache
	_, ok = GetCachedPaneInfo("nonexistent_session_xyz")
	if ok {
		t.Error("Expected nonexistent session to not be in cache")
	}
}

func TestRefreshPaneInfoCachePreservesFreshDataOnFailure(t *testing.T) {
	paneCacheMu.Lock()
	previousData := paneCacheData
	previousTime := paneCacheTime
	paneCacheData = map[string]PaneInfo{
		"known-good": {Title: "⠴ Running tool", CurrentCommand: "bash"},
	}
	paneCacheTime = time.Now()
	paneCacheMu.Unlock()

	previousSocket := DefaultSocketName()
	SetDefaultSocketName("missing-pane-cache-refresh")
	t.Cleanup(func() {
		SetDefaultSocketName(previousSocket)
		paneCacheMu.Lock()
		paneCacheData = previousData
		paneCacheTime = previousTime
		paneCacheMu.Unlock()
	})

	RefreshPaneInfoCache()

	info, ok := GetCachedPaneInfo("known-good")
	if !ok || info.Title != "⠴ Running tool" {
		t.Fatalf("refresh failure discarded fresh pane cache: info=%+v, ok=%v", info, ok)
	}
}

func TestGetCachedPaneInfo_StaleCache(t *testing.T) {
	// Set cache data with a time far in the past (stale)
	paneCacheMu.Lock()
	paneCacheData = map[string]PaneInfo{
		"test_session": {Title: "✳ Done", CurrentCommand: "claude"},
	}
	paneCacheTime = time.Now().Add(-10 * time.Second) // 10 seconds ago (stale, threshold is 4s)
	paneCacheMu.Unlock()

	_, ok := GetCachedPaneInfo("test_session")
	if ok {
		t.Error("Expected stale cache to return false")
	}
}

func TestGetCachedWindows(t *testing.T) {
	// Seed window cache
	windowCacheMu.Lock()
	windowCacheData = map[string][]WindowInfo{
		"agentdeck_test_abc12345": {
			{Index: 0, Name: "main", Activity: 100},
			{Index: 1, Name: "tests", Activity: 200},
		},
	}
	windowCacheTime = time.Now()
	windowCacheMu.Unlock()

	// Seed tool cache — window 1 has claude
	windowToolCacheMu.Lock()
	windowToolCacheData = map[string]map[int]string{
		"agentdeck_test_abc12345": {1: "claude"},
	}
	windowToolCacheMu.Unlock()

	// Hit with tool merge
	wins := GetCachedWindows("agentdeck_test_abc12345")
	assert.Len(t, wins, 2)
	assert.Equal(t, "main", wins[0].Name)
	assert.Equal(t, "", wins[0].Tool)
	assert.Equal(t, 1, wins[1].Index)
	assert.Equal(t, "claude", wins[1].Tool)

	// Miss
	wins = GetCachedWindows("nonexistent")
	assert.Nil(t, wins)

	// Expired cache
	windowCacheMu.Lock()
	windowCacheTime = time.Now().Add(-5 * time.Second)
	windowCacheMu.Unlock()
	wins = GetCachedWindows("agentdeck_test_abc12345")
	assert.Nil(t, wins)

	// Cleanup
	windowToolCacheMu.Lock()
	windowToolCacheData = nil
	windowToolCacheMu.Unlock()
}

func TestGetCachedWindows_ReturnsCopy(t *testing.T) {
	windowCacheMu.Lock()
	windowCacheData = map[string][]WindowInfo{
		"sess": {{Index: 0, Name: "orig", Activity: 100}},
	}
	windowCacheTime = time.Now()
	windowCacheMu.Unlock()

	windowToolCacheMu.Lock()
	windowToolCacheData = nil
	windowToolCacheMu.Unlock()

	wins := GetCachedWindows("sess")
	assert.Len(t, wins, 1)

	// Mutate the returned slice
	wins[0].Name = "mutated"

	// Original cache must be unchanged
	windowCacheMu.RLock()
	assert.Equal(t, "orig", windowCacheData["sess"][0].Name)
	windowCacheMu.RUnlock()
}

func TestGetCachedWindows_ToolMergePartial(t *testing.T) {
	windowCacheMu.Lock()
	windowCacheData = map[string][]WindowInfo{
		"s1": {
			{Index: 0, Name: "a"},
			{Index: 1, Name: "b"},
			{Index: 2, Name: "c"},
		},
	}
	windowCacheTime = time.Now()
	windowCacheMu.Unlock()

	// Only window 2 has a tool
	windowToolCacheMu.Lock()
	windowToolCacheData = map[string]map[int]string{
		"s1": {2: "gemini"},
	}
	windowToolCacheMu.Unlock()

	wins := GetCachedWindows("s1")
	assert.Len(t, wins, 3)
	assert.Equal(t, "", wins[0].Tool)
	assert.Equal(t, "", wins[1].Tool)
	assert.Equal(t, "gemini", wins[2].Tool)

	// Cleanup
	windowToolCacheMu.Lock()
	windowToolCacheData = nil
	windowToolCacheMu.Unlock()
}

func TestUpdateWindowToolCache(t *testing.T) {
	// First write
	data1 := map[string]map[int]string{
		"s1": {0: "claude", 1: "gemini"},
	}
	updateWindowToolCache(data1)

	windowToolCacheMu.RLock()
	assert.Equal(t, "claude", windowToolCacheData["s1"][0])
	assert.Equal(t, "gemini", windowToolCacheData["s1"][1])
	windowToolCacheMu.RUnlock()

	// Full replacement — s1 data is gone
	data2 := map[string]map[int]string{
		"s2": {0: "aider"},
	}
	updateWindowToolCache(data2)

	windowToolCacheMu.RLock()
	assert.Nil(t, windowToolCacheData["s1"])
	assert.Equal(t, "aider", windowToolCacheData["s2"][0])
	windowToolCacheMu.RUnlock()

	// Cleanup
	windowToolCacheMu.Lock()
	windowToolCacheData = nil
	windowToolCacheMu.Unlock()
}

func TestParseListPanesWithActivityOutput(t *testing.T) {
	out := strings.Join([]string{
		"sess_a|1700000100|claude|0|0|0|✳ Task | with pipe",
		"sess_a|1700000250|bash|0|1|0|second window",
		"sess_b|1700000050|zsh|1|0|0|dead pane",
		"malformed_line",
	}, "\n")

	sessions, panes, tools := parseListPanesWithActivityOutput(out)

	assert.Equal(t, int64(1700000250), sessions["sess_a"], "session activity should be max across windows")
	assert.Equal(t, int64(1700000050), sessions["sess_b"])
	assert.Equal(t, PaneInfo{Title: "✳ Task | with pipe", CurrentCommand: "claude", Dead: false}, panes["sess_a"])
	assert.Equal(t, PaneInfo{Title: "dead pane", CurrentCommand: "zsh", Dead: true}, panes["sess_b"])
	assert.Equal(t, "claude", tools["sess_a"][0])
}

type fakeControlPipeStdin struct {
	cp *ControlPipe
	fn func(cmd string) commandResponse
}

func (f *fakeControlPipeStdin) Write(p []byte) (int, error) {
	resp := f.fn(strings.TrimSpace(string(p)))
	f.cp.responseCh <- resp
	return len(p), nil
}

func (f *fakeControlPipeStdin) Close() error { return nil }

func newFakeControlPipe(sessionName, socketName string, fn func(cmd string) commandResponse) *ControlPipe {
	cp := &ControlPipe{
		sessionName: sessionName,
		socketName:  socketName,
		responseCh:  make(chan commandResponse, 1),
		alive:       true,
		done:        make(chan struct{}),
	}
	cp.stdin = &fakeControlPipeStdin{cp: cp, fn: fn}
	return cp
}

// TestRefreshSessionAndPaneCaches_FailureInvalidatesAllCaches verifies that a
// failed RefreshSessionAndPaneCaches invalidates session, pane, and window-tool
// caches consistently so the UI never serves stale pane metadata as fresh
// (issue #3419 MAJOR1).
func TestRefreshSessionAndPaneCaches_FailureInvalidatesAllCaches(t *testing.T) {
	oldPM := GetPipeManager()
	SetPipeManager(nil)
	t.Cleanup(func() { SetPipeManager(oldPM) })

	// Point PATH to a fake tmux binary that always fails with a non-empty-server error.
	dir := t.TempDir()
	fakeTmux := "#!/bin/sh\necho 'error connecting to tmux server: transient timeout' >&2\nexit 1\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmux"), []byte(fakeTmux), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	now := time.Now()
	sessionCacheMu.Lock()
	sessionCacheData = map[string]int64{"sess_a": 1700000100}
	sessionCacheTime = now
	sessionCacheMu.Unlock()

	paneCacheMu.Lock()
	paneCacheData = map[string]PaneInfo{"sess_a": {Title: "✳ Stale Title", CurrentCommand: "claude"}}
	paneCacheTime = now
	paneCacheMu.Unlock()

	windowCacheMu.Lock()
	windowCacheData = map[string][]WindowInfo{"sess_a": {{Index: 0, ID: "@0", Name: "main"}}}
	windowCacheTime = now
	windowCacheMu.Unlock()

	updateWindowToolCache(map[string]map[int]string{"sess_a": {0: "claude"}})

	t.Cleanup(func() {
		sessionCacheMu.Lock()
		sessionCacheData = nil
		sessionCacheTime = time.Time{}
		sessionCacheMu.Unlock()
		paneCacheMu.Lock()
		paneCacheData = nil
		paneCacheTime = time.Time{}
		paneCacheMu.Unlock()
		windowCacheMu.Lock()
		windowCacheData = nil
		windowCacheTime = time.Time{}
		windowCacheMu.Unlock()
		updateWindowToolCache(nil)
	})

	RefreshSessionAndPaneCaches()

	sessionCacheMu.RLock()
	sessData := sessionCacheData
	sessTime := sessionCacheTime
	sessionCacheMu.RUnlock()
	assert.Nil(t, sessData, "session cache must be invalidated on failed refresh")
	assert.True(t, sessTime.IsZero(), "session cache timestamp must be cleared on failed refresh")

	_, paneFresh := GetCachedPaneInfo("sess_a")
	assert.False(t, paneFresh, "pane cache must be invalidated on failed refresh so stale metadata is not served as fresh")

	windowToolCacheMu.RLock()
	toolData := windowToolCacheData
	windowToolCacheMu.RUnlock()
	assert.Nil(t, toolData, "window-tool cache must be invalidated on failed refresh")
	wins := GetCachedWindows("sess_a")
	if len(wins) > 0 {
		assert.Empty(t, wins[0].Tool, "stale window tool metadata must not be merged after failed refresh")
	}
}

// TestRefreshAllPaneAndActivityInfo_PartialPipeFailureAndPerSocketMerge verifies
// that a partial multi-socket pipe failure reports a PartialPipeRefreshError,
// preserves still-fresh entries from failed sockets instead of dropping them,
// expires failed sockets consistently across all caches once past
// sessionCacheTTL, and restores them on recovery (issue #3419 MAJOR2).
func TestRefreshAllPaneAndActivityInfo_PartialPipeFailureAndPerSocketMerge(t *testing.T) {
	oldPM := GetPipeManager()
	oldNow := paneRefreshNow
	t.Cleanup(func() {
		paneRefreshNow = oldNow
		SetPipeManager(oldPM)
		invalidateSessionAndPaneCaches()
	})
	invalidateSessionAndPaneCaches()

	simNow := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	paneRefreshNow = func() time.Time { return simNow }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pm := NewPipeManager(ctx, nil)

	sockAOutput := "sess_a|1700000100|claude|0|0|0|✳ Sock A v1\n"
	sockBOutput := "sess_b|1700000200|gemini|0|0|0|✳ Sock B v1\n"
	sockBFail := false

	pipeA := newFakeControlPipe("sess_a", "sock-a", func(string) commandResponse {
		return commandResponse{output: sockAOutput}
	})
	pipeB := newFakeControlPipe("sess_b", "sock-b", func(string) commandResponse {
		if sockBFail {
			return commandResponse{err: errors.New("sock-b pipe timeout")}
		}
		return commandResponse{output: sockBOutput}
	})
	pm.mu.Lock()
	pm.pipes["sess_a"] = pipeA
	pm.pipes["sess_b"] = pipeB
	pm.mu.Unlock()
	SetPipeManager(pm)

	// Tick 0: both sockets succeed -> both sessions present across all caches.
	RefreshSessionAndPaneCaches()

	sessionCacheMu.RLock()
	_, hasA := sessionCacheData["sess_a"]
	_, hasB := sessionCacheData["sess_b"]
	sessionCacheMu.RUnlock()
	require.True(t, hasA, "tick 0: sess_a must be cached")
	require.True(t, hasB, "tick 0: sess_b must be cached")

	// Tick 1 (+1s, within sessionCacheTTL): sock-a updates, sock-b fails transiently.
	simNow = simNow.Add(1 * time.Second)
	sockAOutput = "sess_a|1700000300|claude|0|0|0|✳ Sock A v2\n"
	sockBFail = true

	// 1. Direct PipeManager call must report partial failure with the failed socket.
	sessionsOut, panesOut, _, partialErr := pm.RefreshAllPaneAndActivityInfo()
	require.Error(t, partialErr, "partial pipe failure must report an error instead of returning nil")
	var perr *PartialPipeRefreshError
	require.True(t, errors.As(partialErr, &perr), "expected *PartialPipeRefreshError, got %T", partialErr)
	require.Contains(t, perr.Failed, "sock-b")
	assert.Contains(t, sessionsOut, "sess_a")
	assert.Contains(t, panesOut, "sess_a")

	// 2. RefreshSessionAndPaneCaches must update sock-a while keeping sock-b's still-fresh entries.
	RefreshSessionAndPaneCaches()

	sessionCacheMu.RLock()
	actA, hasA := sessionCacheData["sess_a"]
	actB, hasB := sessionCacheData["sess_b"]
	sessionCacheMu.RUnlock()
	assert.True(t, hasA, "tick 1: sess_a from succeeding socket must be present")
	assert.Equal(t, int64(1700000300), actA, "tick 1: sess_a activity must be updated")
	assert.True(t, hasB, "tick 1: sess_b from transiently failed socket must NOT vanish")
	assert.Equal(t, int64(1700000200), actB, "tick 1: sess_b activity must retain last known value while fresh")

	paneA, okA := GetCachedPaneInfo("sess_a")
	paneB, okB := GetCachedPaneInfo("sess_b")
	assert.True(t, okA)
	assert.Equal(t, "✳ Sock A v2", paneA.Title)
	assert.True(t, okB, "tick 1: sess_b pane info must NOT vanish on partial pipe failure")
	assert.Equal(t, "✳ Sock B v1", paneB.Title)

	windowToolCacheMu.RLock()
	toolA := windowToolCacheData["sess_a"][0]
	toolB := windowToolCacheData["sess_b"][0]
	windowToolCacheMu.RUnlock()
	assert.Equal(t, "claude", toolA)
	assert.Equal(t, "gemini", toolB, "tick 1: sess_b window tool must NOT vanish on partial pipe failure")

	// Tick 2 (+3s from Tick 0, past sessionCacheTTL): sock-b still failing ->
	// sock-b must expire consistently across session, pane, and window-tool caches.
	simNow = simNow.Add(2 * time.Second)
	sockAOutput = "sess_a|1700000400|claude|0|0|0|✳ Sock A v3\n"
	RefreshSessionAndPaneCaches()

	sessionCacheMu.RLock()
	actA, hasA = sessionCacheData["sess_a"]
	_, hasB = sessionCacheData["sess_b"]
	sessionCacheMu.RUnlock()
	assert.True(t, hasA)
	assert.Equal(t, int64(1700000400), actA)
	assert.False(t, hasB, "tick 2: expired failed socket must be evicted from session cache")

	paneA, okA = GetCachedPaneInfo("sess_a")
	_, okB = GetCachedPaneInfo("sess_b")
	assert.True(t, okA)
	assert.Equal(t, "✳ Sock A v3", paneA.Title)
	assert.False(t, okB, "tick 2: expired failed socket must be evicted from pane cache")

	windowToolCacheMu.RLock()
	_, hasToolB := windowToolCacheData["sess_b"]
	windowToolCacheMu.RUnlock()
	assert.False(t, hasToolB, "tick 2: expired failed socket must be evicted from window-tool cache")

	// Tick 3: sock-b recovers -> sess_b reappears fresh across all caches.
	simNow = simNow.Add(1 * time.Second)
	sockBFail = false
	sockBOutput = "sess_b|1700000500|gemini|0|0|0|✳ Sock B v2\n"
	RefreshSessionAndPaneCaches()

	paneB, okB = GetCachedPaneInfo("sess_b")
	assert.True(t, okB, "tick 3: recovered socket must repopulate pane cache")
	assert.Equal(t, "✳ Sock B v2", paneB.Title)
}

// TestRefreshSessionAndPaneCaches_ConcurrentRefreshPublishesNewestMerge covers
// #3419 rework F2: merge and publish must be one critical section. Refresh A
// merges v1; a competing refresh B is started at that instant (via
// socketPaneMergedHook) and fetches v2. If A published outside
// socketPaneCacheMu, B would merge and publish v2 first and A's stale v1 would
// then overwrite it, leaving the published caches behind the per-socket state.
//
// The interleaving is forced, not timed: the hook probes socketPaneCacheMu
// with TryLock from A's goroutine. If the lock is free between A's merge and
// A's publish (the bug), B runs to completion right there, so B always
// publishes v2 before A publishes v1. If A still holds the lock (the fix), B
// starts in a goroutine and can only merge after A has published.
func TestRefreshSessionAndPaneCaches_ConcurrentRefreshPublishesNewestMerge(t *testing.T) {
	oldPM := GetPipeManager()
	oldHook := socketPaneMergedHook
	t.Cleanup(func() {
		socketPaneMergedHook = oldHook
		SetPipeManager(oldPM)
		invalidateSessionAndPaneCaches()
	})
	invalidateSessionAndPaneCaches()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pm := NewPipeManager(ctx, nil)

	var fetches atomic.Int64
	pipe := newFakeControlPipe("sess_a", "sock-a", func(string) commandResponse {
		n := fetches.Add(1)
		return commandResponse{output: fmt.Sprintf("sess_a|%d|claude|0|0|0|title v%d\n", 1700000000+n, n)}
	})
	pm.mu.Lock()
	pm.pipes["sess_a"] = pipe
	pm.mu.Unlock()
	SetPipeManager(pm)

	bDone := make(chan struct{})
	var hookCalls atomic.Int64
	socketPaneMergedHook = func() {
		if hookCalls.Add(1) != 1 {
			return
		}
		if socketPaneCacheMu.TryLock() {
			// A released the lock before publishing: let B overtake it
			// completely, the worst case an unlocked publish allows.
			socketPaneCacheMu.Unlock()
			defer close(bDone)
			RefreshSessionAndPaneCaches()
			return
		}
		// A holds the lock across merge and publish: B blocks on it until
		// A has published, then merges and publishes v2.
		go func() {
			defer close(bDone)
			RefreshSessionAndPaneCaches()
		}()
	}

	RefreshSessionAndPaneCaches()
	select {
	case <-bDone:
	case <-time.After(10 * time.Second):
		t.Fatal("competing refresh did not finish within 10s (deadlock?)")
	}
	require.Equal(t, int64(2), fetches.Load(), "expected exactly two list-panes fetches")

	socketPaneCacheMu.Lock()
	entry := socketPaneCacheData["sock-a"]
	socketPaneCacheMu.Unlock()
	wantActivity := entry.sessions["sess_a"]
	wantTitle := entry.panes["sess_a"].Title
	require.Equal(t, int64(1700000002), wantActivity, "per-socket state should hold the newest (v2) merge")

	sessionCacheMu.RLock()
	gotActivity := sessionCacheData["sess_a"]
	sessionCacheMu.RUnlock()
	paneCacheMu.RLock()
	gotTitle := paneCacheData["sess_a"].Title
	paneCacheMu.RUnlock()

	assert.Equal(t, wantActivity, gotActivity, "published session activity lags the merged per-socket state (stale publish won)")
	assert.Equal(t, wantTitle, gotTitle, "published pane title lags the merged per-socket state (stale publish won)")
}
