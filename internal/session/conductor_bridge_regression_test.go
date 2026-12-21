package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// bridgeRegressionHarness imports the embedded bridge (toml stubbed, every
// optional platform library absent) in a temp HOME with a temp conductor dir,
// gives each scenario a fake agent-deck CLI (fake_cli) and a fake Slack app
// that records what the bridge posts, then runs the scenario body inside
// async def scenario(). The run prints OK only when every assert held.
const bridgeRegressionHarness = `
import asyncio, inspect, json, os, subprocess, sys, types
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))
sys.path.insert(0, sys.argv[1])
import bridge

CALLS = []
CLI = {"profile": None}

def fake_cli(handler):
    """Replace run_cli; handler(args) returns (rc, stdout, stderr) or None (CLI
    failure). CLI["profile"] holds the profile of the call being handled."""
    def run_cli(*args, profile=None, timeout=120, input_text=None):
        CALLS.append(list(args))
        CLI["profile"] = profile
        r = handler(list(args))
        rc, out, err = r if r is not None else (1, "", "unavailable")
        return subprocess.CompletedProcess(["agent-deck"] + list(args), rc, out, err)
    bridge.run_cli = run_cli

class Stop(BaseException):
    """Ends a bridge loop from its sleep; not an Exception, so loops cannot swallow it."""

def stop_after_sleeps(n):
    """Patch asyncio.sleep: the first n sleeps return at once, the next raises Stop."""
    left = [n]
    async def sleep(_secs, *a, **k):
        if left[0] <= 0:
            raise Stop()
        left[0] -= 1
    bridge.asyncio.sleep = sleep

class SlackClient:
    def __init__(self):
        self.posts = []
    async def chat_postMessage(self, channel=None, text=None, **kw):
        self.posts.append(text)
        return {"ok": True, "ts": "1700000000.%06d" % len(self.posts)}

def slack_app():
    return types.SimpleNamespace(client=SlackClient())

CONFIG = {
    "heartbeat_interval": 15,
    "need_retire_cycles": 3,
    "telegram": {"configured": False, "user_id": None},
}

async def scenario():
%s

asyncio.run(scenario())
print("OK")
`

// runBridgeRegressionScenario runs body (Python, scenario-level indentation
// stripped) against the embedded bridge and fails the test unless it prints
// OK.
func runBridgeRegressionScenario(t *testing.T, body string) {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found; cannot exercise the embedded bridge")
	}
	home := t.TempDir()
	condDir := filepath.Join(home, "conductor")
	if err := os.MkdirAll(condDir, 0o700); err != nil {
		t.Fatal(err)
	}
	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "bridge.py"), []byte(conductorBridgePy), 0o600); err != nil {
		t.Fatalf("write temp bridge.py: %v", err)
	}
	lines := strings.Split(strings.Trim(body, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "    " + l
	}
	script := strings.Replace(bridgeRegressionHarness, "%s", strings.Join(lines, "\n"), 1)
	cmd := exec.Command(py, "-I", "-c", script, modDir)
	cmd.Dir = modDir
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"AGENT_DECK_CONDUCTOR_DIR="+condDir,
	)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "OK") {
		t.Fatalf("bridge scenario failed: %v\n%s", err, out)
	}
}

// Regression for #412: bridge.py crashed at import on macOS's Python 3.9
// because its PEP 604 (X | None) and PEP 585 (list[str]) annotations were
// evaluated at definition time. Every annotation in the module must stay a
// lazy string, so no annotation is ever evaluated on an older interpreter.
func TestRegression_Issue412_BridgeAnnotationsAreNeverEvaluated(t *testing.T) {
	runBridgeRegressionScenario(t, `
evaluated, seen = [], [0]
def check(owner, fn):
    for k, v in getattr(fn, "__annotations__", {}).items():
        seen[0] += 1
        if not isinstance(v, str):
            evaluated.append("%s.%s: %s=%r" % (owner, fn.__name__, k, v))
for name, obj in vars(bridge).items():
    if inspect.isfunction(obj) and obj.__module__ == "bridge":
        check("bridge", obj)
    elif inspect.isclass(obj) and obj.__module__ == "bridge":
        for m in vars(obj).values():
            if inspect.isfunction(m):
                check(obj.__name__, m)
for k, v in getattr(bridge, "__annotations__", {}).items():
    seen[0] += 1
    if not isinstance(v, str):
        evaluated.append("module %s=%r" % (k, v))
assert seen[0] > 50, "too few annotations found: %d" % seen[0]
assert not evaluated, "annotations evaluated at definition time (crash on Python 3.9): %s" % evaluated[:10]
`)
}

// Regression for #971: an unanswered heartbeat NEED: line was forwarded
// verbatim every cycle for 12-21h. The same line must be forwarded on cycles
// 1-2, escalate once as STILL BLOCKED on cycle 3, then retire, while a fresh
// NEED line, or one that went away and came back, still alerts.
func TestRegression_Issue971_RepeatedNeedLinesEscalateThenRetire(t *testing.T) {
	A, B := "NEED: approve the deploy", "NEED: rotate the API key"
	still := "STILL BLOCKED (3 cycles, no reply): " + A
	tests := []struct {
		name string
		// replies[i] holds the NEED lines of scan i's (always new) reply.
		replies [][]string
		// want[i] is the alert text the human gets on scan i ("" = nothing).
		want []string
	}{
		{
			name:    "issue971 same NEED every cycle escalates once then retires",
			replies: [][]string{{A}, {A}, {A}, {A}, {A}},
			want:    []string{A, A, still, "", ""},
		},
		{
			name:    "issue971 a fresh NEED still alerts next to a retired one",
			replies: [][]string{{A}, {A}, {A}, {A, B}},
			want:    []string{A, A, still, B},
		},
		{
			name:    "issue971 a NEED that went away and recurs is counted afresh",
			replies: [][]string{{A}, {A}, {}, {A}, {A}},
			want:    []string{A, A, "", A, A},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var replies, want []string
			for i, r := range tt.replies {
				replies = append(replies, pyQuote("reply "+string(rune('a'+i))+"\n"+strings.Join(r, "\n")))
			}
			for _, w := range tt.want {
				want = append(want, pyQuote(w))
			}
			runBridgeRegressionScenario(t, `
fake_cli(lambda args: None)  # tier-filter CLI unavailable: the bridge's own filter runs
bridge.discover_conductors = lambda: [{"name": "demo", "profile": "default"}]
replies = [`+strings.Join(replies, ", ")+`]
want = [`+strings.Join(want, ", ")+`]
cur = {}
bridge.get_session_output = lambda session, profile=None: cur["reply"]
app = slack_app()
state = {}
for i, reply in enumerate(replies):
    cur["reply"] = reply
    before = len(app.client.posts)
    await bridge.need_scan_cycle(CONFIG, state, lambda: None, None, app, "C1")
    got = app.client.posts[before:]
    if want[i]:
        assert got == ["Conductor alert:\n" + want[i]], "scan %d: got %r, want %r" % (i + 1, got, want[i])
    else:
        assert got == [], "scan %d: got %r, want nothing" % (i + 1, got)
`)
		})
	}
}

// Regression for #1351 and #1608: restarting the bridge registered a
// duplicate conductor session (#1351: whenever the first start failed; #1608:
// whenever title-sync had renamed the session away from conductor-<name>).
// ensure_conductor_running must reuse any session at the conductor's dir,
// restoring a drifted title, refuse to guess when it cannot tell, and create
// (title-locked) only when the profile truly has no such session.
func TestRegression_Issue1351_Issue1608_EnsureConductorRunningNeverDuplicates(t *testing.T) {
	tests := []struct {
		name string
		// sessions is the Python literal list --json returns; "None" makes list fail.
		sessions string
		// startable lists the refs `session start` accepts; the first start of
		// conductor-demo always fails, as when the bridge found it stopped.
		startable string
		wantOK    bool
		// wantCalls must each appear in the CLI calls, wantNoCalls must not.
		wantCalls   []string
		wantNoCalls []string
	}{
		{
			name:        "issue1351 exact title present after a failed start is reused",
			sessions:    `[{"id": "s1", "title": "conductor-demo", "path": str(CDIR / "demo"), "profile": "default"}]`,
			startable:   `{"conductor-demo"}`,
			wantOK:      true,
			wantCalls:   []string{"session start conductor-demo"},
			wantNoCalls: []string{"add"},
		},
		{
			name:        "issue1608 title drifted by title-sync is found by path and renamed back",
			sessions:    `[{"id": "s1", "title": "Fix the flaky test", "path": str(CDIR / "demo"), "profile": "default"}]`,
			startable:   `{"s1"}`,
			wantOK:      true,
			wantCalls:   []string{"session set s1 title conductor-demo", "session start s1"},
			wantNoCalls: []string{"add"},
		},
		{
			name:        "issue1608 archived session at the conductor dir is still reused",
			sessions:    `[{"id": "s1", "title": "Old name", "path": str(CDIR / "demo"), "archived": True}]`,
			startable:   `{"s1"}`,
			wantOK:      true,
			wantCalls:   []string{"session set s1 title conductor-demo", "session start s1"},
			wantNoCalls: []string{"add"},
		},
		{
			name:        "issue1608 list failure refuses to create a possible duplicate",
			sessions:    `None`,
			startable:   `{"conductor-demo"}`,
			wantOK:      false,
			wantNoCalls: []string{"add"},
		},
		{
			name: "issue1608 two sessions at the conductor dir refuse to pick or create",
			sessions: `[{"id": "s1", "title": "a", "path": str(CDIR / "demo")},
            {"id": "s2", "title": "b", "path": str(CDIR / "demo")}]`,
			startable:   `{"s1", "s2"}`,
			wantOK:      false,
			wantNoCalls: []string{"add", "session set"},
		},
		{
			name:        "issue1608 absent conductor is created title-locked",
			sessions:    `[{"id": "x", "title": "unrelated", "path": "/elsewhere"}]`,
			startable:   `{"conductor-demo"}`,
			wantOK:      true,
			wantCalls:   []string{"add " + "%CDIR%/demo -t conductor-demo -c claude -g conductor --title-lock", "session start conductor-demo"},
			wantNoCalls: []string{"session set"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var want, wantNot []string
			for _, c := range tt.wantCalls {
				want = append(want, pyQuote(c))
			}
			for _, c := range tt.wantNoCalls {
				wantNot = append(wantNot, pyQuote(c))
			}
			wantOK := "False"
			if tt.wantOK {
				wantOK = "True"
			}
			runBridgeRegressionScenario(t, `
CDIR = bridge.CONDUCTOR_DIR
sessions = `+tt.sessions+`
startable = `+tt.startable+`
st = {"status": "stopped", "first": True}
def handler(args):
    if args[:2] == ["session", "show"]:
        return 0, json.dumps({"status": st["status"]}), ""
    if args[:2] == ["session", "start"]:
        if args[2] == "conductor-demo" and st["first"]:
            st["first"] = False
            return 1, "", "session not running"
        if args[2] in startable:
            st["status"] = "idle"
            return 0, "", ""
        return 1, "", "no such session"
    if args[:2] == ["list", "--json"]:
        return None if sessions is None else (0, json.dumps({"sessions": sessions}), "")
    if args[:2] == ["session", "set"] or args[:1] == ["add"]:
        startable.add(args[2] if args[0] == "session" else "conductor-demo")
        return 0, "", ""
    return None
fake_cli(handler)
bridge._load_conductor_agent = lambda name: "claude"
async def no_sleep(*a, **k):
    pass
bridge.asyncio.sleep = no_sleep
ok = await bridge.ensure_conductor_running("demo", "default")
calls = [" ".join(c).replace(str(CDIR), "%CDIR%") for c in CALLS]
assert ok is `+wantOK+`, "ensure_conductor_running returned %r; calls %r" % (ok, calls)
for w in [`+strings.Join(want, ", ")+`]:
    assert w in calls, "missing call %r in %r" % (w, calls)
for w in [`+strings.Join(wantNot, ", ")+`]:
    assert not any(c == w or c.startswith(w + " ") for c in calls), "unexpected %r call in %r" % (w, calls)
`)
		})
	}
}

// Regression for #1608: one transient platform error (a proxy timeout on
// Telegram's getMe) escaped main()'s gather and killed the bridge, whose
// respawn re-ran conductor setup. A platform task must retry with backoff
// instead of raising, while cancellation still propagates.
func TestRegression_Issue1608_PlatformTaskFailureRetriesInsteadOfCrashing(t *testing.T) {
	runBridgeRegressionScenario(t, `
slept = []
async def rec_sleep(secs, *a, **k):
    slept.append(secs)
bridge.asyncio.sleep = rec_sleep
runs = []
async def flaky():
    runs.append(1)
    if len(runs) < 4:
        raise ConnectionError("proxy timeout on getMe")
await bridge._run_platform_task("Telegram", flaky, max_backoff=12)
assert len(runs) == 4, runs
assert slept == [5, 10, 12], slept

async def cancelled():
    raise asyncio.CancelledError()
try:
    await bridge._run_platform_task("Slack", cancelled)
except asyncio.CancelledError:
    pass
else:
    raise AssertionError("CancelledError was swallowed")
`)
}

// Regression for #1981: a heartbeat send (text + Enter) went out while the
// conductor pane had an AskUserQuestion picker open (selecting its default)
// or held the user's unsent draft (clobbering it). The heartbeat loop must
// skip the cycle for those panes and still send for every other pane,
// including when the pane cannot be read (fail open).
func TestRegression_Issue1981_HeartbeatSkipsOpenPickerAndUnsentDraft(t *testing.T) {
	const (
		rule   = "─────────────────────────────────────────"
		footer = "  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt"
	)
	composer := func(prompt string) string {
		return strings.Join([]string{"  Assistant: finished the last task.", rule, " ❯ " + prompt, rule, footer}, "\n") + "\n"
	}
	tests := []struct {
		name     string
		pane     string // pane capture; "!raise" makes capture_pane raise
		wantSend bool
	}{
		{name: "issue1981 open AskUserQuestion picker", pane: " ☐ Sequencing\n❯ 1. Identity fix first\n  2. One combined build\n" + rule + "\nEnter to select · ↑/↓ to navigate · Esc to cancel\n"},
		{name: "issue1981 unsent user draft in composer", pane: composer("can you also update the readme before we ship")},
		{name: "issue1981 dim ghost suggestion is not a draft", pane: composer("\x1b[2mTry running the test suite next\x1b[22m"), wantSend: true},
		{name: "issue1981 empty composer", pane: composer(""), wantSend: true},
		{name: "issue1981 numbered list in transcript above empty composer", pane: " ☐ Plan\n  1. Fix identity first\n  2. Combine the builds\n  Then press Enter to select.\n" + composer(""), wantSend: true},
		{name: "issue1981 unreadable pane fails open", pane: "!raise", wantSend: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantSend := "False"
			if tt.wantSend {
				wantSend = "True"
			}
			runBridgeRegressionScenario(t, `
fake_cli(lambda args: None)
pane = `+pyQuote(tt.pane)+`
bridge.discover_conductors = lambda: [{"name": "demo", "profile": "default"}]
bridge.get_sessions_list = lambda profile=None, **k: [
    {"title": "worker", "group": "demo", "status": "waiting", "path": "/w"}]
bridge._conductor_inbox_snapshot = lambda sessions, name: (0, "", False)
bridge.invoke_hook = lambda *a, **k: None
async def running(name, profile):
    return True
bridge.ensure_conductor_running = running
bridge.get_session_status = lambda session, profile=None: "waiting"
bridge.hook_driven_interactive = lambda session, profile=None: (False, False)
def capture(session, profile=None):
    if pane == "!raise":
        raise RuntimeError("capture failed")
    return pane
bridge.capture_pane = capture
sent = []
def send(session, message, **kw):
    sent.append(message)
    return True, "all clear", {}
bridge.send_to_conductor = send
assert not bridge._os_heartbeat_daemon_installed()
stop_after_sleeps(1)
try:
    await bridge.heartbeat_loop(CONFIG, slack_app=slack_app(), slack_channel_id="C1")
except Stop:
    pass
assert bool(sent) is `+wantSend+`, "heartbeat sends %r for pane %r" % (sent, pane)
`)
		})
	}
}

// Regression for #2426: with the OS heartbeat timer installed (the default),
// the bridge's heartbeat loop returned at once, so a conductor's NEED: lines
// never reached any chat platform. It must scan replies and forward each
// reply's NEED lines once, without sending heartbeats of its own.
func TestRegression_Issue2426_NeedForwardedInOSHeartbeatMode(t *testing.T) {
	runBridgeRegressionScenario(t, `
fake_cli(lambda args: None)
timers = os.path.join(os.path.expanduser("~"), ".config", "systemd", "user")
os.makedirs(timers)
open(os.path.join(timers, "agent-deck-conductor-heartbeat-demo.timer"), "w").close()
assert bridge._os_heartbeat_daemon_installed()
bridge.discover_conductors = lambda: [{"name": "demo", "profile": "default"}]
bridge.get_session_output = lambda session, profile=None: "Checked 3 workers.\nNEED: approve the deploy of api"
sent = []
bridge.send_to_conductor = lambda *a, **k: sent.append(a) or (True, "", {})
app = slack_app()
stop_after_sleeps(2)  # three scans of the same reply
try:
    await bridge.heartbeat_loop(CONFIG, slack_app=app, slack_channel_id="C1")
except Stop:
    pass
assert app.client.posts == ["Conductor alert:\nNEED: approve the deploy of api"], app.client.posts
assert sent == [], "OS-heartbeat mode must not send bridge heartbeats: %r" % sent
`)
}

// Regression for #2945: the bridge's sessions command (/sessions,
// /ad-sessions, !sessions) listed archived sessions. The shared listing must
// leave them out, across profiles, while get_sessions_list (used by conductor
// dedupe) keeps them.
func TestRegression_Issue2945_SessionsCommandLeavesOutArchived(t *testing.T) {
	runBridgeRegressionScenario(t, `
rows = {
    "default": [{"title": "live-a", "tool": "claude", "status": "idle"},
                {"title": "old-a", "tool": "claude", "status": "stopped", "archived": True}],
    "work": [{"title": "old-w", "tool": "codex", "status": "idle", "archived": True},
             {"title": "live-w", "tool": "codex", "status": "waiting", "archived": False}],
    "gone": [{"title": "old-g", "tool": "claude", "status": "idle", "archived": True}],
}
def handler(args):
    if args[:2] == ["list", "--json"]:
        return 0, json.dumps({"sessions": rows[CLI["profile"]]}), ""
    return None
fake_cli(handler)

titles = [s["title"] for _, s in bridge.get_sessions_list_all(["default", "work", "gone"])]
assert titles == ["live-a", "live-w"], titles
assert [s["title"] for s in bridge.get_sessions_list("default")] == ["live-a", "old-a"], "dedupe must still see archived rows"

bridge.get_unique_profiles = lambda: ["default", "work"]
reply = bridge.mattermost_command_reply("sessions", "")
assert "live-a" in reply and "live-w" in reply, reply
assert "old-" not in reply, reply
bridge.get_unique_profiles = lambda: ["gone"]
assert bridge.mattermost_command_reply("sessions", "") == "No sessions found."
`)
}

// Regression for #2946: under launchd/systemd the bridge's stdout already is
// bridge.log, and the bridge also added a FileHandler for it, so every log
// line was written twice. Each line must land in bridge.log exactly once
// whether or not stdout is the log file.
func TestRegression_Issue2946_BridgeLogLinesWrittenOnce(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found; cannot exercise the embedded bridge")
	}
	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "bridge.py"), []byte(conductorBridgePy), 0o600); err != nil {
		t.Fatalf("write temp bridge.py: %v", err)
	}
	const script = `
import sys, types
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))
sys.path.insert(0, sys.argv[1])
import bridge
bridge.log.info("marker-issue2946")
`
	for _, tc := range []struct {
		name            string
		stdoutIsLog     bool
		wantInLog       int
		wantInOtherFile int
	}{
		{name: "issue2946 stdout is bridge.log (launchd/systemd)", stdoutIsLog: true, wantInLog: 1},
		{name: "issue2946 stdout is elsewhere (foreground run)", stdoutIsLog: false, wantInLog: 1, wantInOtherFile: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			condDir := filepath.Join(home, "conductor")
			if err := os.MkdirAll(condDir, 0o700); err != nil {
				t.Fatal(err)
			}
			logPath := filepath.Join(condDir, "bridge.log")
			outPath := logPath
			if !tc.stdoutIsLog {
				outPath = filepath.Join(home, "stdout.txt")
			}
			out, err := os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			cmd := exec.Command(py, "-I", "-c", script, modDir)
			cmd.Dir = modDir
			cmd.Stdout = out
			cmd.Stderr = out
			cmd.Env = append(os.Environ(),
				"HOME="+home,
				"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
				"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
				"AGENT_DECK_CONDUCTOR_DIR="+condDir,
			)
			if err := cmd.Run(); err != nil {
				data, _ := os.ReadFile(outPath)
				t.Fatalf("bridge import failed: %v\n%s", err, data)
			}
			count := func(p string) int {
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				return strings.Count(string(data), "marker-issue2946")
			}
			if got := count(logPath); got != tc.wantInLog {
				t.Errorf("bridge.log holds the line %d times, want %d", got, tc.wantInLog)
			}
			if !tc.stdoutIsLog {
				if got := count(outPath); got != tc.wantInOtherFile {
					t.Errorf("stdout holds the line %d times, want %d", got, tc.wantInOtherFile)
				}
			}
		})
	}
}

// pyQuote renders s as a Python string literal.
func pyQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == 0x1b:
			b.WriteString(`\x1b`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func TestConductorBridgeAntigravityDiscovery(t *testing.T) {
	runBridgeRegressionScenario(t, `
base = bridge.CONDUCTOR_DIR / "ops"
base.mkdir()
for name in ("antigravity", " AGY "):
    (base / "meta.json").write_text(json.dumps({"name": "ops", "agent": name}))
    assert bridge.discover_conductors() == []
    assert bridge._load_conductor_agent("ops") is None
`)
}
