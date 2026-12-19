//go:build !windows

package tmux

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Exercise Start with a collision probe that reaches the server, followed
// by a busy socket. Only the argument log is used. No tmux server is run.
func TestIssue3634_CommandNamedSocket(t *testing.T) {
	for _, socket := range []string{"work", "new-session"} {
		t.Run(socket, func(t *testing.T) {
			defer SetDefaultSocketName(DefaultSocketName())
			SetDefaultSocketName(socket)
			t.Setenv("TMUX_TMPDIR", t.TempDir())
			t.Cleanup(invalidateSessionAndPaneCaches)
			log := filepath.Join(t.TempDir(), "launch")
			exe := writeTmuxStub(t, `case "$*" in
 -V) echo 'tmux 3.8a';;
 *list-windows*) echo 'other|1|0|@0|other';;
 *list-sessions*) exit 0;;
 *has-session*) echo "can't find session" >&2; exit 1;;
 *) echo "$@" >> '`+log+`'; echo 'no server running on /tmp/example' >&2; exit 1;;
 esac`)
			setSocketBinariesForTest(t, map[string]string{socket: exe})
			RefreshSessionCache()
			if !serverKnownRunning(socket) {
				t.Fatal("missing listing")
			}
			s := NewSession("work", t.TempDir())
			s.SocketName = socket
			_ = s.Start("")
			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Fields(string(calls))
			if !slices.Equal(args[:min(5, len(args))], []string{"-u", "-L", socket, "-N", "new-session"}) {
				t.Errorf("wrong socket or unguarded spawn: %q", args)
			}
		})
	}
}

func TestIssue3634_PortableRefusalFixtures(t *testing.T) {
	hideKernelSocketTable(t)
	t.Run("held", TestSocketFileHeld)
	t.Run("attach", TestIssue3634_RefusedPTYAttachIsRetryableError)
	t.Run("has-session", TestIssue3634_RefusedHasSessionIsIndeterminate)
	t.Run("listing", TestIssue3634_RefusedListingIsNotNoServerProof)
}

// A second refresh can be the first client to meet a busy server.
// No capture has supplied a PID yet. The listing just reported another session.
func TestIssue3634_ListingThenRefusal(t *testing.T) {
	hideKernelSocketTable(t)
	socket, path := refusingSocketOnly(t)
	defer SetDefaultSocketName(DefaultSocketName())
	SetDefaultSocketName(socket)
	t.Cleanup(invalidateSessionAndPaneCaches)
	log := filepath.Join(t.TempDir(), "calls")
	flag := filepath.Join(t.TempDir(), "listed")
	exe := writeTmuxStub(t, `case "$*" in
 -V) echo 'tmux 3.8a'; exit 0;;
 *list-windows*) if [ ! -e '`+flag+`' ]; then : >'`+flag+`'; echo 'other|1|0|@0|other'; exit 0; fi;;
 esac
 echo "$@" >> '`+log+`'
 echo 'no server running on `+path+`' >&2
 exit 1`)
	setSocketBinariesForTest(t, map[string]string{socket: exe})
	s := NewSession("busy", t.TempDir())
	s.SocketName = socket
	RefreshSessionCache()
	if !serverKnownRunning(socket) {
		t.Fatal("missing listing")
	}
	sessionCacheMu.RLock()
	original := sessionCacheTime
	sessionCacheMu.RUnlock()
	t.Cleanup(forgetPollSnapshot)
	for _, refresh := range []func(){RefreshSessionCache, RefreshSessionAndPaneCaches} {
		refresh()
		sessionCacheMu.RLock()
		unchanged := sessionCacheTime.Equal(original)
		sessionCacheMu.RUnlock()
		if !unchanged || !serverKnownRunning(socket) || socketProvenServerless(socket) {
			t.Error("a refused listing must retain the original evidence and its expiry")
		}
	}
	err := s.Start("")
	calls, _ := os.ReadFile(log)
	if !errors.Is(err, ErrServerRefused) || strings.Contains(string(calls), "new-session") {
		t.Errorf("expected a retry before spawn: err=%v calls=%s", err, calls)
	}
	sessionCacheMu.Lock()
	sessionCacheTime = time.Now().Add(-2 * sessionCacheTTL)
	sessionCacheMu.Unlock()
	if serverKnownRunning(socket) {
		t.Error("expired listing still guards a start")
	}
}
