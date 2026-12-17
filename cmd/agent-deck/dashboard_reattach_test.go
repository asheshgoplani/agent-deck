package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3253: after a dropped ssh connection the old dashboard keeps
// running on a dead terminal, and typing agent-deck again only said
// "already running". These tests pin the two ways back in: the takeover
// prompt (everyone) and the opt-in tmux-hosted dashboard (real reattach).

type fakeTakeover struct {
	isDeck bool
	// reusedAfter flips identity to false after this many isOwner calls
	// (0 = never): the old dashboard exited and its pid was reused.
	reusedAfter int
	ownerCalls  int
	alive       map[int]bool
	signals     []syscall.Signal
	dieOn       syscall.Signal // the signal that makes the pid exit
}

func (f *fakeTakeover) ops() takeoverOps {
	return takeoverOps{
		isOwner: func(statedb.PrimaryInfo) bool {
			f.ownerCalls++
			if f.reusedAfter > 0 && f.ownerCalls > f.reusedAfter {
				return false
			}
			return f.isDeck
		},
		alive: func(pid int) bool { return f.alive[pid] },
		signal: func(pid int, sig syscall.Signal) error {
			f.signals = append(f.signals, sig)
			if sig == f.dieOn {
				f.alive[pid] = false
			}
			return nil
		},
		sleep:    func(time.Duration) {},
		waitFor:  time.Second,
		waitStep: 100 * time.Millisecond,
	}
}

var testOwner = statedb.PrimaryInfo{PID: 4242, Started: time.Date(2026, 11, 29, 5, 10, 0, 0, time.Local)}

func TestOfferTakeover_YesStopsOldDashboardWithSIGTERM(t *testing.T) {
	f := &fakeTakeover{isDeck: true, alive: map[int]bool{4242: true}, dieOn: syscall.SIGTERM}
	var out bytes.Buffer
	ok := offerTakeover(strings.NewReader("y\n"), &out, testOwner, f.ops())
	if !ok {
		t.Fatalf("offerTakeover = false, want true; output:\n%s", out.String())
	}
	if len(f.signals) != 1 || f.signals[0] != syscall.SIGTERM {
		t.Fatalf("signals = %v, want exactly [SIGTERM]", f.signals)
	}
	s := out.String()
	for _, want := range []string{"4242", "[y/N]", "Sessions keep running"} {
		if !strings.Contains(s, want) {
			t.Errorf("prompt missing %q:\n%s", want, s)
		}
	}
}

func TestOfferTakeover_NoOrEmptyLeavesItRunning(t *testing.T) {
	for _, answer := range []string{"n\n", "\n", ""} {
		f := &fakeTakeover{isDeck: true, alive: map[int]bool{4242: true}, dieOn: syscall.SIGTERM}
		var out bytes.Buffer
		if offerTakeover(strings.NewReader(answer), &out, testOwner, f.ops()) {
			t.Errorf("answer %q: offerTakeover = true, want false", answer)
		}
		if len(f.signals) != 0 {
			t.Errorf("answer %q: sent %v, want no signal", answer, f.signals)
		}
		if !strings.Contains(out.String(), "kill 4242") {
			t.Errorf("answer %q: no manual hint:\n%s", answer, out.String())
		}
	}
}

// A pid that is not provably an agent-deck process (pid reuse) is never
// signalled and never offered.
func TestOfferTakeover_UnverifiedPidIsNotOffered(t *testing.T) {
	f := &fakeTakeover{isDeck: false, alive: map[int]bool{4242: true}, dieOn: syscall.SIGTERM}
	var out bytes.Buffer
	if offerTakeover(strings.NewReader("y\n"), &out, testOwner, f.ops()) {
		t.Fatal("offerTakeover = true for an unverified pid")
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled an unverified pid: %v", f.signals)
	}
	if strings.Contains(out.String(), "[y/N]") {
		t.Errorf("offered takeover of an unverified pid:\n%s", out.String())
	}
}

// The user takes a while to answer; meanwhile the old dashboard exits and
// its pid is reused by another process. Nothing may be signalled.
func TestOfferTakeover_PidReusedBeforeAnswerIsNotSignalled(t *testing.T) {
	f := &fakeTakeover{isDeck: true, reusedAfter: 1, alive: map[int]bool{4242: true}, dieOn: syscall.SIGTERM}
	var out bytes.Buffer
	if offerTakeover(strings.NewReader("y\n"), &out, testOwner, f.ops()) {
		t.Fatal("offerTakeover = true although the pid is no longer the dashboard")
	}
	if len(f.signals) != 0 {
		t.Fatalf("signalled a reused pid: %v", f.signals)
	}
	if !strings.Contains(out.String(), "no longer that dashboard") {
		t.Errorf("no explanation:\n%s", out.String())
	}

	// Same before the force stop.
	f = &fakeTakeover{isDeck: true, reusedAfter: 2, alive: map[int]bool{4242: true}, dieOn: syscall.SIGKILL}
	out.Reset()
	if offerTakeover(strings.NewReader("y\ny\n"), &out, testOwner, f.ops()) {
		t.Fatal("offerTakeover = true although the pid was reused before SIGKILL")
	}
	if len(f.signals) != 1 || f.signals[0] != syscall.SIGTERM {
		t.Fatalf("signals = %v, want only the first SIGTERM", f.signals)
	}
}

// An old dashboard wedged on its dead terminal ignores SIGTERM; the user
// is asked before it is force-stopped.
func TestOfferTakeover_WedgedOldDashboardAsksBeforeSIGKILL(t *testing.T) {
	f := &fakeTakeover{isDeck: true, alive: map[int]bool{4242: true}, dieOn: syscall.SIGKILL}
	var out bytes.Buffer
	if !offerTakeover(strings.NewReader("y\ny\n"), &out, testOwner, f.ops()) {
		t.Fatalf("offerTakeover = false, want true:\n%s", out.String())
	}
	if len(f.signals) != 2 || f.signals[0] != syscall.SIGTERM || f.signals[1] != syscall.SIGKILL {
		t.Fatalf("signals = %v, want [SIGTERM SIGKILL]", f.signals)
	}

	f = &fakeTakeover{isDeck: true, alive: map[int]bool{4242: true}, dieOn: syscall.SIGKILL}
	out.Reset()
	if offerTakeover(strings.NewReader("y\nn\n"), &out, testOwner, f.ops()) {
		t.Fatal("offerTakeover = true after declining the force stop")
	}
	if len(f.signals) != 1 {
		t.Fatalf("signals = %v, want only SIGTERM", f.signals)
	}
}

func TestAlreadyRunningText_NamesPidAndWayBack(t *testing.T) {
	s := alreadyRunningText(testOwner, false, false)
	for _, want := range []string{"already running for this profile", "4242", "kill 4242", "dashboard_in_tmux"} {
		if !strings.Contains(s, want) {
			t.Errorf("message missing %q:\n%s", want, s)
		}
	}
	if s2 := alreadyRunningText(statedb.PrimaryInfo{}, false, false); !strings.Contains(s2, "already running") {
		t.Errorf("unknown-owner message lost the headline:\n%s", s2)
	}
	// Opt-in on and this launch would host: the running one is a plain
	// dashboard that cannot be reattached.
	if s3 := alreadyRunningText(testOwner, true, true); !strings.Contains(s3, "started outside tmux") {
		t.Errorf("hosting launch does not explain the plain dashboard:\n%s", s3)
	}
	// Opt-in on but not applicable here (inside the user's own tmux): no
	// claim about how the running one was started, no tip to set it again.
	s4 := alreadyRunningText(testOwner, true, false)
	if strings.Contains(s4, "started outside tmux") || strings.Contains(s4, "dashboard_in_tmux = true") {
		t.Errorf("non-hosting launch with the opt-in on says too much:\n%s", s4)
	}
}

func TestDashboardHostSessionName(t *testing.T) {
	cases := map[string]string{
		"":        "deck-default",
		"default": "deck-default",
		"work":    "deck-work",
	}
	for in, want := range cases {
		if got := dashboardHostSessionName(in); got != want {
			t.Errorf("dashboardHostSessionName(%q) = %q, want %q", in, got, want)
		}
		if strings.HasPrefix(dashboardHostSessionName(in), "agentdeck_") {
			t.Errorf("host name %q uses the managed-session prefix", dashboardHostSessionName(in))
		}
	}
	// Free-form profile names must never share one host session.
	seen := map[string]string{}
	for _, p := range []string{"my.team", "my:team", "my_team", "my team", "my/team"} {
		n := dashboardHostSessionName(p)
		if other, dup := seen[n]; dup {
			t.Errorf("profiles %q and %q share host session %q", other, p, n)
		}
		seen[n] = p
		for _, bad := range []string{".", ":", " ", "/"} {
			if strings.Contains(n, bad) {
				t.Errorf("host session %q (profile %q) contains %q", n, p, bad)
			}
		}
	}
}

func TestShouldHostDashboard(t *testing.T) {
	on, off := true, false
	base := hostConditions{enabled: &on, tmuxEnv: "", webHeadless: false, allowMultiple: false}
	if !shouldHostDashboard(base) {
		t.Fatal("opt-in from a plain shell must host")
	}
	for name, c := range map[string]hostConditions{
		"default off":       {enabled: nil},
		"explicit off":      {enabled: &off},
		"inside tmux":       {enabled: &on, tmuxEnv: "/tmp/tmux-1/default,1,0"},
		"headless web":      {enabled: &on, webHeadless: true},
		"allow multiple":    {enabled: &on, allowMultiple: true},
		"already the child": {enabled: &on, hostChild: true},
	} {
		if shouldHostDashboard(c) {
			t.Errorf("%s: shouldHostDashboard = true", name)
		}
	}
}

// The host server must not steal the user's tmux keys (prefix off, no
// status line, no user tmux.conf) and the newest terminal takes the
// dashboard so two terminals never fight over it.
func TestDashboardHostCommands(t *testing.T) {
	create := dashboardHostCreateArgs("deck-work", "/usr/bin/env", "/usr/local/bin/agent-deck", []string{"-p", "work"}, nil, 120, 40)
	joined := strings.Join(create, " ")
	for _, want := range []string{
		"-L " + dashboardHostSocket, "-f /dev/null",
		"set-option -g prefix None", "set-option -g prefix2 None", "set-option -g status off",
		"new-session -d -s deck-work -x 120 -y 40",
		"/usr/local/bin/agent-deck -p work",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("create args missing %q:\n%s", want, joined)
		}
	}
	// The attach carries tmux's -N on 3.2+ (#3634): it must never start a
	// server of its own, which on a refused connect means unlinking the host
	// server's socket. An older tmux keeps the plain attach.
	for version, want := range map[string]string{
		"3.6a": "-L " + dashboardHostSocket + " -N attach-session -d -t =deck-work",
		"3.1c": "-L " + dashboardHostSocket + " attach-session -d -t =deck-work",
	} {
		fakeTmuxVersionForSocket(t, dashboardHostSocket, version)
		if attach := strings.Join(dashboardHostAttachArgs("deck-work"), " "); attach != want {
			t.Errorf("tmux %s: attach args = %q, want %q", version, attach, want)
		}
	}
}

// fakeTmuxVersionForSocket points socket's [tmux.binaries] entry at a stub
// whose `-V` prints "tmux <version>", so the -N gate sees that tmux.
func fakeTmuxVersionForSocket(t *testing.T, socket, version string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'tmux "+version+"'\n"), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	tmux.SetSocketBinaries(map[string]string{socket: bin})
	t.Cleanup(func() { tmux.SetSocketBinaries(nil) })
}

func TestIsDashboardHostChild(t *testing.T) {
	env := map[string]string{"TMUX": "/tmp/tmux-1000/" + dashboardHostSocket + ",123,0"}
	get := func(k string) string { return env[k] }
	parentTmux := true
	parent := func() bool { return parentTmux }
	if !isDashboardHostChild(get, parent) {
		t.Fatal("child inside the host server not recognised")
	}
	env["TMUX"] = "/tmp/tmux-1000/default,123,0"
	if isDashboardHostChild(get, parent) {
		t.Fatal("the user's own tmux must not count as the host")
	}
	env["TMUX"] = ""
	if isDashboardHostChild(get, parent) {
		t.Fatal("no TMUX and no marker: not a host child")
	}
	// Self-restart of the hosted dashboard: $TMUX was dropped at startup,
	// the marker survives the re-exec and the parent is still the host
	// server. It must stay "hosted", or it would attach the host to itself.
	env[dashboardHostedEnv] = "1"
	if !isDashboardHostChild(get, parent) {
		t.Fatal("restarted hosted dashboard not recognised")
	}
	// The same marker leaked into an ordinary shell's environment.
	parentTmux = false
	if isDashboardHostChild(get, parent) {
		t.Fatal("a leaked marker without a tmux parent must not count")
	}
	// Inside the user's own tmux the marker never counts.
	parentTmux = true
	env["TMUX"] = "/tmp/tmux-1000/default,123,0"
	if isDashboardHostChild(get, parent) {
		t.Fatal("marker inside the user's own tmux must not count")
	}
}

// A running host server gives new sessions the environment of the launch
// that started it. The command line re-states this launch's profile and
// account (and removes the ones it does not have), and marks the child.
func TestDashboardHostCreateArgs_PassesThisLaunchEnv(t *testing.T) {
	env := []string{"AGENTDECK_PROFILE=work", "CLAUDE_CONFIG_DIR=/home/u/.claude-work", "PATH=/usr/bin", "SECRET_TOKEN=x"}
	args := dashboardHostCreateArgs("deck-work", "/usr/bin/env", "/bin/agent-deck", nil, env, 0, 0)
	joined := strings.Join(args, " ")
	i := strings.Index(joined, "/usr/bin/env ")
	if i < 0 {
		t.Fatalf("command does not run through env(1):\n%s", joined)
	}
	cmdline := joined[i:]
	for _, want := range []string{
		"AGENTDECK_PROFILE=work", "CLAUDE_CONFIG_DIR=/home/u/.claude-work",
		"-u AGENTDECK_ACCOUNT", "-u CLAUDE_SECURESTORAGE_CONFIG_DIR",
		dashboardHostedEnv + "=1 /bin/agent-deck",
	} {
		if !strings.Contains(cmdline, want) {
			t.Errorf("command missing %q:\n%s", want, cmdline)
		}
	}
	if strings.Contains(joined, "SECRET_TOKEN") {
		t.Errorf("an unlisted variable reached the tmux command line:\n%s", joined)
	}
	// env(1) needs every -u before the first assignment.
	lastU := strings.LastIndex(cmdline, "-u ")
	firstAssign := strings.Index(cmdline, "AGENTDECK_PROFILE=")
	if lastU > firstAssign {
		t.Errorf("-u after an assignment:\n%s", cmdline)
	}
}

// The real identity check: an agent-deck process that started before its
// heartbeat row was written is the owner; one that started later reuses
// the pid, and only the probe's one-second precision is tolerated.
func TestOwnerIdentityOK(t *testing.T) {
	row := testOwner.Started
	cases := []struct {
		name    string
		comm    string
		start   time.Time
		startOK bool
		want    bool
	}{
		{"started long before its row (slow startup)", "agent-deck", row.Add(-10 * time.Minute), true, true},
		{"lstart rounding", "/usr/local/bin/agent-deck", row.Add(time.Second), true, true},
		{"started after the row: pid reused", "agent-deck", row.Add(3 * time.Second), true, false},
		{"started much later: pid reused", "agent-deck", row.Add(time.Hour), true, false},
		{"not agent-deck", "bash", row.Add(-time.Minute), true, false},
		{"start time unknown", "agent-deck", time.Time{}, false, false},
	}
	for _, c := range cases {
		if got := ownerIdentityOK(c.comm, c.start, c.startOK, testOwner); got != c.want {
			t.Errorf("%s: ownerIdentityOK = %v, want %v", c.name, got, c.want)
		}
	}
}

// tmux reads a command-line word ending in ";" as a command separator, so
// such an argument would split new-session and run the rest as tmux
// commands. Ordinary words pass; any word ending in ";" (a lone ";", an
// escaped "\;", an env value) is refused and the caller opens the dashboard
// without tmux.
func TestCheckTmuxWords(t *testing.T) {
	ok := append([]string{"deck-work", "/usr/bin/env", "/bin/agent-deck", "-p", "work", "mid;dle"},
		dashboardHostEnvArgs([]string{"PATH=/usr/bin"})...)
	if err := checkTmuxWords(ok); err != nil {
		t.Fatalf("ordinary words refused: %v", err)
	}
	for _, bad := range []string{"a;", `a\;`, ";", "PATH=/usr/bin;"} {
		if err := checkTmuxWords([]string{"deck-work", "-p", bad}); err == nil {
			t.Errorf("word %q not refused", bad)
		}
	}
}
