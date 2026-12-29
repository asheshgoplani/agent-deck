package session

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/desknotify"
)

// hintRecordingBackend captures the hints notifyDesktop passes down.
type hintRecordingBackend struct {
	mu    sync.Mutex
	calls int
	hints []desknotify.Hints
}

func (h *hintRecordingBackend) Name() string    { return "hint-recording" }
func (h *hintRecordingBackend) Available() bool { return true }
func (h *hintRecordingBackend) Notify(_ context.Context, _, _ string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	h.hints = append(h.hints, desknotify.Hints{})
	return nil
}

func (h *hintRecordingBackend) NotifyHinted(_ context.Context, _, _ string, hints desknotify.Hints) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	h.hints = append(h.hints, hints)
	return nil
}

// Every option from #3628 must default off so `desktop = true` alone behaves
// exactly as before.
func TestDesktopNotifyOptions_DefaultOff(t *testing.T) {
	writeDesktopNotifyConfig(t, "desktop = true")
	n := GetNotificationsSettings()
	if n.AppName != "" || n.Category != "" || n.Sound != "" || n.SoundWaiting != nil ||
		n.SoundError != nil || len(n.SoundCommand) != 0 || n.SkipAttached || len(n.Command) != 0 {
		t.Errorf("new notification options are not off by default: %+v", n)
	}
	if got := n.SoundFor("waiting"); got != "" {
		t.Errorf("SoundFor(waiting) = %q with no sound configured, want empty", got)
	}
}

func TestDesktopNotifyOptions_SoundPerStatus(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true
sound = "complete"
sound_waiting = "message-new-instant"
sound_error = ""`)
	n := GetNotificationsSettings()
	if got := n.SoundFor("waiting"); got != "message-new-instant" {
		t.Errorf("SoundFor(waiting) = %q, want the sound_waiting override", got)
	}
	if got := n.SoundFor("error"); got != "" {
		t.Errorf("SoundFor(error) = %q, want empty: sound_error = \"\" turns it off", got)
	}
	writeDesktopNotifyConfig(t, `desktop = true
sound = "complete"`)
	if got := GetNotificationsSettings().SoundFor("error"); got != "complete" {
		t.Errorf("SoundFor(error) = %q, want the shared sound when no override is set", got)
	}
}

func TestNotifyDesktop_PassesAppNameCategoryAndSound(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true
app_name = "agent-deck"
category = "im.received"
sound = "complete"`)
	rec := &hintRecordingBackend{}
	d := &TransitionDaemon{deskNotifier: desknotify.NewWithBackends(rec)}
	d.notifyDesktop("default", &Instance{ID: "a", Title: "flow"}, string(StatusWaiting))
	d.waitDesktopNotifications()

	want := desknotify.Hints{AppName: "agent-deck", Category: "im.received", Sound: "complete"}
	if rec.calls != 1 || rec.hints[0] != want {
		t.Errorf("calls=%d hints=%+v, want 1 call with %+v", rec.calls, rec.hints, want)
	}
}

// With a player configured the sound is played by it, and the notifier gets
// no sound hint, so the operator never hears it twice.
func TestNotifyDesktop_SoundCommandPlaysInsteadOfHint(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true
sound = "/tmp/done.oga"
sound_command = ["pw-play"]`)
	rec := &hintRecordingBackend{}
	var mu sync.Mutex
	var played [][]string
	d := &TransitionDaemon{
		deskNotifier: desknotify.NewWithBackends(rec),
		deskPlaySound: func(argv []string, sound string) error {
			mu.Lock()
			defer mu.Unlock()
			played = append(played, append(append([]string{}, argv...), sound))
			return nil
		},
	}
	d.notifyDesktop("default", &Instance{ID: "a", Title: "flow"}, string(StatusWaiting))
	d.waitDesktopNotifications()

	if len(played) != 1 || len(played[0]) != 2 || played[0][0] != "pw-play" || played[0][1] != "/tmp/done.oga" {
		t.Errorf("player calls = %q, want one [pw-play /tmp/done.oga]", played)
	}
	if rec.calls != 1 || rec.hints[0].Sound != "" {
		t.Errorf("notifier hints = %+v, want no sound hint while a player is configured", rec.hints)
	}
}

func TestNotifyDesktop_SkipAttachedSuppressesWatchedSession(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true
skip_attached = true
command = ["/bin/true"]`)
	rec := &hintRecordingBackend{}
	hookRuns := 0
	d := &TransitionDaemon{
		deskNotifier:       desknotify.NewWithBackends(rec),
		deskClientAttached: func(*Instance) (bool, error) { return true, nil },
		deskRunCommand: func([]string, []byte) (desknotify.CommandResult, error) {
			hookRuns++
			return desknotify.CommandResult{}, nil
		},
	}
	d.notifyDesktop("default", &Instance{ID: "a", Title: "flow"}, string(StatusWaiting))
	d.waitDesktopNotifications()
	if rec.calls != 0 || hookRuns != 0 {
		t.Errorf("banner=%d hook=%d for an attached session with skip_attached, want 0/0", rec.calls, hookRuns)
	}
}

// skip_attached off (the default) must never even query tmux.
func TestNotifyDesktop_SkipAttachedOffDoesNotQuery(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true`)
	rec := &hintRecordingBackend{}
	queried := false
	d := &TransitionDaemon{
		deskNotifier:       desknotify.NewWithBackends(rec),
		deskClientAttached: func(*Instance) (bool, error) { queried = true; return true, nil },
	}
	d.notifyDesktop("default", &Instance{ID: "a", Title: "flow"}, string(StatusWaiting))
	d.waitDesktopNotifications()
	if queried || rec.calls != 1 {
		t.Errorf("queried=%v calls=%d, want no tmux query and one alert", queried, rec.calls)
	}
}

// When tmux cannot answer, alert anyway: a missed alert is the failure this
// feature exists to remove.
func TestNotifyDesktop_SkipAttachedFailsOpen(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true
skip_attached = true`)
	rec := &hintRecordingBackend{}
	d := &TransitionDaemon{
		deskNotifier:       desknotify.NewWithBackends(rec),
		deskClientAttached: func(*Instance) (bool, error) { return false, errors.New("no server") },
	}
	d.notifyDesktop("default", &Instance{ID: "a", Title: "flow"}, string(StatusWaiting))
	d.waitDesktopNotifications()
	if rec.calls != 1 {
		t.Errorf("calls=%d, want the alert when the attached query fails", rec.calls)
	}
}

func TestNotifyDesktop_SkipAttachedAlertsDetachedSession(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true
skip_attached = true`)
	rec := &hintRecordingBackend{}
	d := &TransitionDaemon{
		deskNotifier:       desknotify.NewWithBackends(rec),
		deskClientAttached: func(*Instance) (bool, error) { return false, nil },
	}
	d.notifyDesktop("default", &Instance{ID: "a", Title: "flow"}, string(StatusWaiting))
	d.waitDesktopNotifications()
	if rec.calls != 1 {
		t.Errorf("calls=%d, want an alert for a detached session", rec.calls)
	}
}

func TestNotifyDesktop_CommandHookGetsJSON(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true
command = ["/opt/hooks/alert", "--fixed"]`)
	var gotArgv []string
	var gotPayload []byte
	d := &TransitionDaemon{
		deskNotifier: desknotify.NewWithBackends(&hintRecordingBackend{}),
		deskRunCommand: func(argv []string, payload []byte) (desknotify.CommandResult, error) {
			gotArgv, gotPayload = argv, payload
			return desknotify.CommandResult{}, nil
		},
	}
	d.notifyDesktopTransition("work", &Instance{
		ID: "abc", Title: "flow", ParentSessionID: "parent1", Tool: "shell",
	}, string(StatusRunning), string(StatusWaiting))
	d.waitDesktopNotifications()

	if len(gotArgv) != 2 || gotArgv[0] != "/opt/hooks/alert" || gotArgv[1] != "--fixed" {
		t.Fatalf("hook argv = %q, want exactly the configured argv", gotArgv)
	}
	var ev map[string]any
	if err := json.Unmarshal(gotPayload, &ev); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	for k, want := range map[string]string{
		"id": "abc", "title": "flow", "profile": "work", "from": "running",
		"to": "waiting", "parent_session_id": "parent1", "tool": "shell",
	} {
		if ev[k] != want {
			t.Errorf("payload[%q] = %v, want %q", k, ev[k], want)
		}
	}
}

func TestNotifyDesktop_NoCommandHookByDefault(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true`)
	ran := false
	d := &TransitionDaemon{
		deskNotifier: desknotify.NewWithBackends(&hintRecordingBackend{}),
		deskRunCommand: func([]string, []byte) (desknotify.CommandResult, error) {
			ran = true
			return desknotify.CommandResult{}, nil
		},
	}
	d.notifyDesktop("default", &Instance{ID: "a", Title: "flow"}, string(StatusWaiting))
	d.waitDesktopNotifications()
	if ran {
		t.Error("command hook ran with no command configured")
	}
}

// The hook is part of the desktop alert: it stays silent while desktop is off.
func TestNotifyDesktop_CommandHookNeedsDesktop(t *testing.T) {
	writeDesktopNotifyConfig(t, `command = ["/opt/hooks/alert"]`)
	ran := false
	d := &TransitionDaemon{
		deskNotifier: desknotify.NewWithBackends(&hintRecordingBackend{}),
		deskRunCommand: func([]string, []byte) (desknotify.CommandResult, error) {
			ran = true
			return desknotify.CommandResult{}, nil
		},
	}
	d.notifyDesktop("default", &Instance{ID: "a", Title: "flow"}, string(StatusWaiting))
	d.waitDesktopNotifications()
	if ran {
		t.Error("command hook ran with desktop = false")
	}
}

// `notify-daemon --once` exits right after Flush: Flush must wait for the
// alert goroutines, or the banner, sound and hook are lost with the process.
func TestFlush_WaitsForDesktopAlerts(t *testing.T) {
	writeDesktopNotifyConfig(t, `desktop = true
command = ["/opt/hooks/alert"]`)
	var mu sync.Mutex
	done := false
	d := &TransitionDaemon{
		deskNotifier: desknotify.NewWithBackends(&hintRecordingBackend{}),
		deskRunCommand: func([]string, []byte) (desknotify.CommandResult, error) {
			time.Sleep(300 * time.Millisecond)
			mu.Lock()
			done = true
			mu.Unlock()
			return desknotify.CommandResult{}, nil
		},
	}
	d.notifyDesktop("default", &Instance{ID: "a", Title: "flow"}, string(StatusWaiting))
	d.Flush()
	mu.Lock()
	defer mu.Unlock()
	if !done {
		t.Error("Flush returned before the in-flight command hook finished")
	}
}

func TestNotifyDesktop_ChildBannerAndSkip(t *testing.T) {
	for _, tc := range []struct {
		name, config, parent string
		checkErr             error
		want                 string
		banners              int
	}{
		{"children default", "", "parent", nil, "sound hook ", 1},
		{"children off", "desktop_children = false", "parent", nil, "", 0},
		{"top level", "desktop_children = false", "", nil, "sound hook ", 1},
		{"custom banner", "banner = false", "", nil, "sound hook ", 0},
		{"skip", "skip_command = [\"check\"]", "", nil, "check ", 0},
		{"nonzero", "skip_command = [\"check\"]", "", errors.New("exit status 1"), "check sound hook ", 1},
		{"timeout", "skip_command = [\"check\"]", "", context.DeadlineExceeded, "check sound hook ", 1},
		{"empty program", "skip_command = [\"\"]", "", nil, "sound hook ", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeDesktopNotifyConfig(t, "desktop = true\nsound = \"chime\"\nsound_command = [\"player\"]\ncommand = [\"hook\"]\n"+tc.config)
			rec := &hintRecordingBackend{}
			var calls, payload string
			d := &TransitionDaemon{deskNotifier: desknotify.NewWithBackends(rec),
				deskPlaySound: func([]string, string) error { calls += "sound "; return nil },
				deskRunCommand: func(argv []string, data []byte) (desknotify.CommandResult, error) {
					calls += argv[0] + " "
					if argv[0] == "check" {
						payload = string(data)
						return desknotify.CommandResult{}, tc.checkErr
					}
					if payload != "" && payload != string(data) {
						t.Error("event changed between check and hook")
					}
					return desknotify.CommandResult{}, nil
				}}
			d.notifyDesktop("work", &Instance{ID: "x", ParentSessionID: tc.parent}, "waiting")
			d.waitDesktopNotifications()
			if calls != tc.want || rec.calls != tc.banners {
				t.Errorf("calls %q banners %d, want %q and %d", calls, rec.calls, tc.want, tc.banners)
			}
		})
	}
}
