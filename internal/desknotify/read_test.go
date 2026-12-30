package desknotify

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNotifyReadFallback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux banner")
	}
	for _, tc := range []struct{ name, exit, backend string }{
		{"unsupported action", "0", "notify-send"},
		{"transport unavailable", "1", "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			t.Setenv("PATH", bin)
			log := filepath.Join(bin, "calls")
			t.Setenv("CALLS", log)
			script := `#!/bin/sh
echo "$1" >> "$CALLS"
case "$1" in --action*) exit 1 ;; esac
exit ` + tc.exit + "\n"
			if err := os.WriteFile(filepath.Join(bin, "notify-send"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			b := &fakeBackend{name: "other", available: true}
			nt := NewWithBackends(notifySendBackend{}, b)
			n := Notification{SessionTitle: "demo", Hints: Hints{Read: &ReadAction{Terminal: []string{"viewer"}, Profile: "work", ID: "abc"}}}
			if got := nt.Notify(n); got != tc.backend {
				t.Errorf("backend %q, want %q", got, tc.backend)
			}
			data, err := os.ReadFile(log)
			if err != nil || strings.TrimSpace(string(data)) != "--action=read=Read\n--" {
				t.Errorf("expected a plain retry after rejected action, got %q (%v)", data, err)
			}
		})
	}
}

func TestNotifyReadHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	t.Setenv("PATH", t.TempDir())
	h := Hints{Read: &ReadAction{Terminal: []string{"viewer"}, Profile: "work", ID: "abc"}}
	if err := (notifySendBackend{}).NotifyHinted(ctx, "title", "body", h); err != context.Canceled {
		t.Fatalf("cancelled banner returned %v", err)
	}
}

// A later backend is possible with NewWithBackends. On Linux the default
// list ends at notify-send because osascript is macOS-only.
func TestNotifyReadDoesNotRepeat(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux banner")
	}
	for _, tc := range []struct{ name, operation string }{
		{"terminal missing after click", "echo read"},
		{"unclicked action expires", "exec /bin/sleep 5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := readWaitTimeout
			readWaitTimeout = 500 * time.Millisecond
			t.Cleanup(func() { readWaitTimeout = old })
			bin := t.TempDir()
			t.Setenv("PATH", bin)
			log := filepath.Join(bin, "calls")
			t.Setenv("CALLS", log)
			script := "#!/bin/sh\necho \"$1\" >> \"$CALLS\"\n" + tc.operation + "\n"
			if err := os.WriteFile(filepath.Join(bin, "notify-send"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			fallback := &fakeBackend{name: "other", available: true}
			nt := NewWithBackends(notifySendBackend{}, fallback)
			n := Notification{SessionTitle: "demo", Hints: Hints{Read: &ReadAction{Terminal: []string{"missing-terminal"}, Profile: "work", ID: "abc"}}}
			reported := false
			n.Hints.Read.TerminalFailed = func() { reported = true }
			if got := nt.Notify(n); got != "notify-send" || fallback.calls != 0 {
				t.Errorf("backend %q, fallback calls %d", got, fallback.calls)
			}
			data, err := os.ReadFile(log)
			if reported != (tc.operation == "echo read") {
				t.Errorf("terminal failure reported = %v", reported)
			}
			if err != nil || string(data) != "--action=read=Read\n" {
				t.Errorf("expected exactly one action banner, got %q (%v)", data, err)
			}
		})
	}
}
