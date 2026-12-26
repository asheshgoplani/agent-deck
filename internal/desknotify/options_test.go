package desknotify

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hintedBackend records the hints a HintedBackend receives.
type hintedBackend struct {
	fakeBackend
	hinted   int
	gotHints Hints
}

func (h *hintedBackend) NotifyHinted(ctx context.Context, title, body string, hints Hints) error {
	h.hinted++
	h.gotHints = hints
	return h.fakeBackend.Notify(ctx, title, body)
}

// Zero hints must reproduce today's notify-send argv exactly: every new option
// defaults off.
func TestNotifySendArgs_ZeroHintsUnchanged(t *testing.T) {
	got := notifySendArgs("flow", "needs input", Hints{})
	want := []string{"--", "flow", "needs input"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("args = %q, want %q", got, want)
	}
}

func TestNotifySendArgs_AppNameAndCategory(t *testing.T) {
	got := notifySendArgs("flow", "needs input", Hints{AppName: "agent-deck", Category: "im.received"})
	want := []string{"--app-name=agent-deck", "--category=im.received", "--", "flow", "needs input"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("args = %q, want %q", got, want)
	}
}

func TestNotifySendArgs_SoundNameHint(t *testing.T) {
	got := notifySendArgs("flow", "b", Hints{Sound: "complete"})
	want := []string{"--hint=string:sound-name:complete", "--", "flow", "b"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("args = %q, want %q", got, want)
	}
}

func TestNotifySendArgs_SoundFileHint(t *testing.T) {
	got := notifySendArgs("flow", "b", Hints{Sound: "/usr/share/sounds/done.oga"})
	want := []string{"--hint=string:sound-file:/usr/share/sounds/done.oga", "--", "flow", "b"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("args = %q, want %q", got, want)
	}
}

// A hint value is user config, but it must still never be able to end option
// parsing early or smuggle a second argument: everything stays in one argv
// element, before "--".
func TestNotifySendArgs_HintValuesStayInOneArgument(t *testing.T) {
	got := notifySendArgs("t", "b", Hints{AppName: "x --urgency=critical", Sound: "a b"})
	if len(got) != 5 || got[2] != "--" {
		t.Fatalf("args = %q, want 2 options then -- title body", got)
	}
}

func TestOsascriptScript_SoundNameOnly(t *testing.T) {
	if s := osascriptScript("t", "b", Hints{}); strings.Contains(s, "sound name") {
		t.Errorf("zero hints added a sound: %s", s)
	}
	s := osascriptScript("t", "b", Hints{Sound: `Gl"ass`, AppName: "agent-deck", Category: "c"})
	if !strings.HasSuffix(s, ` sound name "Gl\"ass"`) {
		t.Errorf("script = %s, want an escaped sound name clause", s)
	}
	// A file path has no Notification Center equivalent: ignored, not passed.
	if s := osascriptScript("t", "b", Hints{Sound: "/tmp/x.oga"}); strings.Contains(s, "sound name") {
		t.Errorf("file path sound reached osascript: %s", s)
	}
}

func TestNotify_PassesHintsToHintedBackend(t *testing.T) {
	b := &hintedBackend{fakeBackend: fakeBackend{name: "hinted", available: true}}
	h := Hints{AppName: "agent-deck", Category: "im.received", Sound: "complete"}
	NewWithBackends(b).Notify(Notification{SessionTitle: "flow", ToStatus: "waiting", Hints: h})
	if b.hinted != 1 || b.gotHints != h {
		t.Errorf("hinted calls=%d hints=%+v, want 1 call with %+v", b.hinted, b.gotHints, h)
	}
}

// Zero hints keep using the plain Notify path, so existing backends behave
// exactly as before.
func TestNotify_ZeroHintsUsesPlainNotify(t *testing.T) {
	b := &hintedBackend{fakeBackend: fakeBackend{name: "hinted", available: true}}
	NewWithBackends(b).Notify(Notification{SessionTitle: "flow", ToStatus: "waiting"})
	if b.hinted != 0 || b.calls != 1 {
		t.Errorf("hinted=%d plain=%d, want plain Notify only", b.hinted, b.calls-b.hinted)
	}
}

const hookHelperEnv = "AGENT_DECK_HOOK_HELPER"

// runHookHelper is the fake user command. It records argv and stdin, or
// sleeps, depending on the mode, so no shell or real hook is needed.
func runHookHelper() {
	out := os.Getenv("HOOK_OUT_DIR")
	switch os.Getenv(hookHelperEnv) {
	case "record":
		data, _ := readAllStdin()
		_ = os.WriteFile(filepath.Join(out, "stdin"), data, 0o600)
		_ = os.WriteFile(filepath.Join(out, "args"), []byte(strings.Join(os.Args[1:], "\n")), 0o600)
		os.Stdout.WriteString("hook stdout")
		os.Stderr.WriteString("hook stderr")
		os.Exit(0)
	case "sleep":
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "grandchild":
		// A wrapper that starts a long-lived child sharing its stdout, records
		// the child's pid, then hangs: the timeout must kill both.
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), hookHelperEnv+"=sleep")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
		_ = os.WriteFile(filepath.Join(out, "child.pid"), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		if os.Getenv("HOOK_PARENT_EXITS") == "1" {
			os.Exit(0)
		}
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "fail":
		os.Stderr.WriteString("boom")
		os.Exit(3)
	}
}

func readAllStdin() ([]byte, error) {
	var buf []byte
	tmp := make([]byte, 4096)
	for {
		n, err := os.Stdin.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			return buf, nil
		}
	}
}

func testExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("locate test executable: %v", err)
	}
	return exe
}

func TestRunCommand_SendsJSONOnStdinAndKeepsArgvFixed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(hookHelperEnv, "record")
	t.Setenv("HOOK_OUT_DIR", dir)

	ev := Event{ID: "abc", Title: `evil"; rm -rf /`, Profile: "work", From: "running", To: "waiting",
		ParentSessionID: "p1", TmuxSession: "agentdeck_flow", Message: "-h --help"}
	payload, err := ev.JSON()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	res, err := RunCommand([]string{testExe(t), "fixed-arg"}, payload)
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if res.Stdout != "hook stdout" || res.Stderr != "hook stderr" {
		t.Errorf("captured stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if string(args) != "fixed-arg" {
		t.Errorf("hook argv = %q, want only the configured argv (no session text)", args)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "stdin"))
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("stdin is not JSON: %v (%q)", err, raw)
	}
	for k, want := range map[string]string{
		"event": "attention", "id": "abc", "title": `evil"; rm -rf /`, "profile": "work",
		"from": "running", "to": "waiting", "parent_session_id": "p1",
		"tmux_session": "agentdeck_flow", "message": "-h --help",
	} {
		if got[k] != want {
			t.Errorf("json[%q] = %v, want %q", k, got[k], want)
		}
	}
	if got["version"] != float64(1) {
		t.Errorf("json version = %v, want 1", got["version"])
	}
}

func TestRunCommand_TimesOut(t *testing.T) {
	t.Setenv(hookHelperEnv, "sleep")
	old := commandTimeout
	commandTimeout = 300 * time.Millisecond
	t.Cleanup(func() { commandTimeout = old })

	start := time.Now()
	_, err := RunCommand([]string{testExe(t)}, []byte("{}"))
	if err == nil {
		t.Fatal("RunCommand returned nil error for a hung hook")
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Errorf("hung hook held RunCommand for %v; must be bounded by the timeout", el)
	}
}

func TestRunCommand_FailureReportsStderr(t *testing.T) {
	t.Setenv(hookHelperEnv, "fail")
	res, err := RunCommand([]string{testExe(t)}, []byte("{}"))
	if err == nil {
		t.Fatal("RunCommand returned nil error for exit 3")
	}
	if res.Stderr != "boom" {
		t.Errorf("stderr = %q, want %q", res.Stderr, "boom")
	}
}

func TestRunCommand_EmptyArgvIsNoop(t *testing.T) {
	if _, err := RunCommand(nil, []byte("{}")); err != nil {
		t.Errorf("empty argv: %v, want nil", err)
	}
}

func TestPlaySound_AppendsSoundAsLastArgv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(hookHelperEnv, "record")
	t.Setenv("HOOK_OUT_DIR", dir)

	if err := PlaySound([]string{testExe(t), "-q"}, "/tmp/done.oga"); err != nil {
		t.Fatalf("PlaySound: %v", err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if string(args) != "-q\n/tmp/done.oga" {
		t.Errorf("player argv = %q, want configured argv plus the sound", args)
	}
}

func TestPlaySound_EmptyIsOff(t *testing.T) {
	if err := PlaySound(nil, "complete"); err != nil {
		t.Errorf("no player: %v", err)
	}
	if err := PlaySound([]string{"/nonexistent/player"}, ""); err != nil {
		t.Errorf("empty sound must not run the player: %v", err)
	}
}

func childPid(t *testing.T, dir string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "child.pid"))
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatalf("parse child pid: %v", err)
	}
	return pid
}

// processGone reports whether pid has exited (or is a reaped/zombie leftover
// of a killed child), polling briefly.
func processGone(pid int) bool {
	for i := 0; i < 50; i++ {
		if err := syscall.Kill(pid, 0); err != nil {
			return true
		}
		if st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
			if f := strings.Fields(string(st)); len(f) > 2 && f[2] == "Z" {
				return true
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// A timed-out hook must not leave its children running: the whole process
// group is killed, not only argv[0].
func TestRunCommand_TimeoutKillsTheWholeProcessGroup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(hookHelperEnv, "grandchild")
	t.Setenv("HOOK_OUT_DIR", dir)
	old := commandTimeout
	commandTimeout = 500 * time.Millisecond
	t.Cleanup(func() { commandTimeout = old })

	if _, err := RunCommand([]string{testExe(t)}, []byte("{}")); err == nil {
		t.Fatal("RunCommand returned nil for a hung hook")
	}
	pid := childPid(t, dir)
	if !processGone(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("hook's child %d still running after the timeout", pid)
	}
}

// A hook that exits 0 after starting a background helper that keeps stdout
// open succeeded: it must not be logged as a failure.
func TestRunCommand_BackgroundChildAfterCleanExitIsSuccess(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(hookHelperEnv, "grandchild")
	t.Setenv("HOOK_PARENT_EXITS", "1")
	t.Setenv("HOOK_OUT_DIR", dir)

	_, err := RunCommand([]string{testExe(t)}, []byte("{}"))
	t.Cleanup(func() { _ = syscall.Kill(childPid(t, dir), syscall.SIGKILL) })
	if err != nil {
		t.Errorf("RunCommand = %v for a hook that exited 0, want nil", err)
	}
}
