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

func TestIssue3634_StartStopsOnRecordedRefusal(t *testing.T) {
	t.Run("captured", func(t *testing.T) { checkStartOnRecordedRefusal(t, false) })
	t.Run("missing TMPDIR", func(t *testing.T) { checkStartOnRecordedRefusal(t, true) })
}

func checkStartOnRecordedRefusal(t *testing.T, missingTempDir bool) {
	t.Helper()
	hideKernelSocketTable(t)
	pid := privateTmuxServerPID(t)
	socket, path := refusingSocketOnly(t)
	RecordServerPID(socket, pid)
	t.Cleanup(func() { forgetServerPIDForTest(path) })
	log := filepath.Join(t.TempDir(), "calls")
	exe := writeTmuxStub(t, "if [ \"$1\" = '-V' ]; then echo 'tmux 3.8a'; exit 0; fi\n"+
		"echo \"$@\" >>'"+log+"'\necho 'no server running on "+path+"' >&2\nexit 1")
	setSocketBinariesForTest(t, map[string]string{socket: exe})
	s := NewSession("busy", t.TempDir())
	s.SocketName = socket
	// The socket and project can survive the loss of the probe's TMPDIR.
	if missingTempDir {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "nonexistent"))
	}
	before := s.Name
	err := s.Start("")
	calls, readErr := os.ReadFile(log)
	if readErr != nil || !strings.Contains(string(calls), "has-session") {
		t.Fatalf("no collision check: %q, %v", calls, readErr)
	}
	if !errors.Is(err, ErrServerRefused) || before != s.Name || strings.Contains(string(calls), "new-session") {
		t.Fatalf("refused start must preserve %q and stop before launch: name=%q err=%v calls=%q", before, s.Name, err, calls)
	}
}

func TestIssue3634_DefaultServerListing(t *testing.T) {
	const socket = "default3634"
	defer SetDefaultSocketName(DefaultSocketName())
	SetDefaultSocketName(socket)
	ResetSocketSessionCacheForTest()
	t.Cleanup(invalidateSessionAndPaneCaches)
	setSocketBinariesForTest(t, map[string]string{socket: writeTmuxStub(t, "echo 'work|1|0|@0|work'")})
	RefreshSessionCache()
	if exists, fresh := defaultSocketListingFromCache("work"); !exists || !fresh {
		t.Fatal("default listing missing")
	}
	if !serverKnownRunning(socket) || serverKnownRunning("other3634") {
		t.Error("a fresh positive listing must guard only its own server")
	}
	sessionCacheMu.Lock()
	sessionCacheTime = time.Now().Add(-2 * sessionCacheTTL)
	sessionCacheMu.Unlock()
	if serverKnownRunning(socket) {
		t.Error("expired listing still guarded")
	}
	setSocketBinariesForTest(t, map[string]string{socket: writeTmuxStub(t, "exit 0")})
	RefreshSessionCache()
	if serverKnownRunning(socket) {
		t.Error("empty listing would prevent first server start")
	}

	for _, hasDefault := range []bool{false, true} {
		var sessions map[string]int64
		if hasDefault {
			sessions = map[string]int64{"work": 1}
		}
		mergeAndPublishSocketPaneCaches(map[string]SocketPaneRefreshResult{
			socket:      {Sessions: sessions},
			"other3634": {Sessions: map[string]int64{"other": 1}},
		}, false, false)
		if !serverKnownRunning("other3634") {
			t.Error("other server lost its own positive listing")
		}
		if got := serverKnownRunning(socket); got != hasDefault {
			t.Errorf("merged listing: default guarded=%v want %v", got, hasDefault)
		}
	}
	publishOnlyOtherSocketForTest(t, true)
	if serverKnownRunning(socket) {
		t.Fatal("other socket proved default running")
	}
}

// A restart can immediately follow the last kill. tmux leaves its socket
// file behind, so a guard based on the old listing would reject that start.
func TestIssue3634_RestartAfterLastSessionKilled(t *testing.T) {
	socket, _ := serverlessSocket(t, false)
	defer SetDefaultSocketName(DefaultSocketName())
	SetDefaultSocketName(socket)
	ResetSocketSessionCacheForTest()
	t.Cleanup(ResetSocketSessionCacheForTest)
	t.Cleanup(invalidateSessionAndPaneCaches)
	a, b := NewSession("first", t.TempDir()), NewSession("second", t.TempDir())
	a.SocketName, b.SocketName = socket, socket
	for _, s := range []*Session{a, b} {
		if err := s.Start(""); err != nil {
			t.Fatal(err)
		}
	}
	RefreshSessionCache()
	refreshSocketSessionCache(socket, defaultListSessionsOnSocket)
	if err := a.Kill(); err != nil {
		t.Fatal(err)
	}
	if !serverKnownRunning(socket) {
		t.Fatal("killing one session dropped the guard for the survivor")
	}
	if err := b.KillAndWait(); err != nil {
		t.Fatal(err)
	}
	if serverKnownRunning(socket) {
		t.Error("a killed session still arms the start guard")
	}
	replacement := NewSession("replacement", t.TempDir())
	replacement.SocketName = socket
	if err := replacement.Start(""); err != nil {
		t.Fatalf("restart after last kill: %v", err)
	}
}
