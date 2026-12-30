package session

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/desknotify"
)

func TestNotifyDesktop_ReadButton(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux banner")
	}
	writeDesktopNotifyConfig(t, "desktop = true\nread_terminal = [\"viewer\", \"-e\"]")
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("RESULT", filepath.Join(bin, "result"))
	for name, script := range map[string]string{
		"notify-send": `for arg in "$@"; do if [ "$arg" = "--action=read=Read" ]; then echo read; exit 0; fi; done`,
		"viewer":      `printf '%s\n' "$@" > "$RESULT"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	d := &TransitionDaemon{deskNotifier: desknotify.New(), readContext: context.Background()}
	d.notifyDesktop("work", &Instance{ID: "abc12345-1700000000", Title: "$(untrusted)"}, "waiting")
	d.waitDesktopNotifications()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(os.Getenv("RESULT"))
		if len(data) > 0 {
			if !strings.HasPrefix(string(data), "-e\n/") || !strings.HasSuffix(string(data), "\n-p\nwork\nsession\ndesktop-read\nabc12345-1700000000\n") || strings.Contains(string(data), "untrusted") {
				t.Fatalf("terminal arguments %q", data)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Read did not open the configured terminal")
}

func TestNotifyDesktop_ReadButtonBannerOff(t *testing.T) {
	writeDesktopNotifyConfig(t, "desktop = true\nbanner = false\nread_terminal = [\"viewer\"]")
	b := &hintRecordingBackend{}
	d := &TransitionDaemon{deskNotifier: desknotify.NewWithBackends(b), readContext: context.Background()}
	d.notifyDesktop("work", &Instance{ID: "abc"}, "waiting")
	d.waitDesktopNotifications()
	if b.calls != 0 {
		t.Fatal("banner disabled but a notification was sent")
	}
}
