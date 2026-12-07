package web

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// fakeTmux3419 logs every tmux subprocess invocation (one line per launch) and
// serves batched list-windows / list-panes, capture-pane, show-environment,
// has-session and display-message from fixture files in $ISSUE3419_FIXTURE.
// It supports both the legacy 6-field list-panes format and the 7-field
// format that includes #{window_activity}.
const fakeTmux3419 = `#!/bin/sh
if [ -z "$ISSUE3419_SEGMENT" ]; then
	printf '%s\n' "$*" >> "$ISSUE3419_FIXTURE/calls"
fi
if [ "$1" = -u ]; then shift; fi
if [ "$1" = -L ] || [ "$1" = -S ]; then shift 2; fi
# A command sequence ("a ; b ; c") runs each command in turn, as tmux does.
# The fixture's arguments carry no spaces, so word splitting is safe here.
case " $* " in
*" ; "*)
	seg=""
	for a in "$@"; do
		if [ "$a" = ";" ]; then
			ISSUE3419_SEGMENT=1 "$0" $seg || exit 1
			seg=""
		else
			seg="$seg $a"
		fi
	done
	if [ -n "$seg" ]; then ISSUE3419_SEGMENT=1 "$0" $seg || exit 1; fi
	exit 0
	;;
esac
sub="$1"
shift
case "$sub" in
list-windows)
	cat "$ISSUE3419_FIXTURE/windows"
	;;
list-panes)
	case "$*" in
	*window_activity*)
		cat "$ISSUE3419_FIXTURE/panes_with_activity"
		;;
	*-a*)
		cat "$ISSUE3419_FIXTURE/panes"
		;;
	*)
		printf '0\n'
		;;
	esac
	;;
list-sessions)
	cat "$ISSUE3419_FIXTURE/names"
	;;
has-session)
	exit 0
	;;
capture-pane)
	t=""
	while [ $# -gt 0 ]; do
		if [ "$1" = -t ]; then t="$2"; shift 2; continue; fi
		shift
	done
	# Strip leading = exact-target prefix and trailing : or :0.0 from target
	t="${t#=}"
	t="${t%%:*}"
	if [ -f "$ISSUE3419_FIXTURE/pane_$t" ]; then
		cat "$ISSUE3419_FIXTURE/pane_$t"
	else
		printf 'Claude Code\n\n❯ \n'
	fi
	;;
show-environment)
	printf 'CLAUDE_SESSION_ID=claude-env-1\n'
	;;
display-message)
	if [ "$1" = -p ] && [ $# -eq 2 ]; then
		printf '%s\n' "$2"
	else
		printf '1700000000\n'
	fi
	;;
*)
	exit 0
	;;
esac
`

type issue3419Fixture struct {
	dir     string
	profile string
	socket  string
	n       int
	mu      sync.Mutex
	panes   []fakePane3419
}

type fakePane3419 struct {
	name     string
	activity int64
	cmd      string
	dead     int
	title    string
	content  string
}

func newIssue3419Fixture(t *testing.T, n int, baseActivity int64) (*issue3419Fixture, map[string]*session.HookStatus) {
	t.Helper()
	if os.Getenv("AGENT_DECK_TEST_HOME_ISOLATED") != "1" {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("XDG_DATA_HOME", "")
		t.Setenv("XDG_CACHE_HOME", "")
		session.ClearUserConfigCache()
		t.Cleanup(session.ClearUserConfigCache)
	}
	t.Setenv("AGENTDECK_SKIP_UPDATE_CHECK", "1")
	t.Setenv("AGENTDECK_SUPPRESS_TMUX_WARNING", "1")

	dir := t.TempDir()
	t.Setenv("ISSUE3419_FIXTURE", dir)
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(fakeTmux3419), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	seq := menuStatusPassSeq.Add(1)
	profile := fmt.Sprintf("issue3419-%d-%d", os.Getpid(), seq)
	socket := fmt.Sprintf("issue3419-%d-%d", os.Getpid(), seq)
	prevSock := tmux.DefaultSocketName()
	tmux.SetDefaultSocketName(socket)
	t.Cleanup(func() { tmux.SetDefaultSocketName(prevSock) })

	dbPath, err := session.GetDBPathForProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}

	home, _ := os.UserHomeDir()
	rows := make([]*statedb.InstanceRow, n)
	hooks := make(map[string]*session.HookStatus, n)
	panes := make([]fakePane3419, n)
	now := time.Now()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("q-%04d", i)
		tmuxName := "agentdeck_" + id
		rows[i] = &statedb.InstanceRow{
			ID:             id,
			Title:          "session " + id,
			ProjectPath:    home,
			GroupPath:      fmt.Sprintf("work/g-%d", i%4),
			Order:          i,
			Tool:           "claude",
			Command:        "claude",
			Status:         "waiting",
			TmuxSession:    tmuxName,
			TmuxSocketName: socket,
			CreatedAt:      now.Add(-time.Hour),
			ToolData:       json.RawMessage(`{}`),
		}
		// Mix fresh waiting hooks and older (>5m) waiting hooks, matching real
		// fleets where some sessions fall through the hook freshness window.
		hookAt := now.Add(-10 * time.Second)
		if i%2 == 1 {
			hookAt = now.Add(-10 * time.Minute)
		}
		hooks[id] = &session.HookStatus{
			Status:    "waiting",
			SessionID: fmt.Sprintf("claude-%d", i),
			Event:     "Stop",
			UpdatedAt: hookAt,
		}
		panes[i] = fakePane3419{
			name:     tmuxName,
			activity: baseActivity,
			cmd:      "claude",
			dead:     0,
			title:    "✳ Claude Code",
			content:  "Claude Code\n\n❯ \n",
		}
	}
	if err := db.SaveInstances(rows); err != nil {
		t.Fatal(err)
	}
	f := &issue3419Fixture{dir: dir, profile: profile, socket: socket, n: n, panes: panes}
	f.writeFiles(t)
	return f, hooks
}

func (f *issue3419Fixture) addShellSession(t *testing.T, id string, baseActivity int64) {
	t.Helper()
	dbPath, err := session.GetDBPathForProfile(f.profile)
	if err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	home, _ := os.UserHomeDir()
	tmuxName := "agentdeck_" + id
	if err := db.SaveInstance(&statedb.InstanceRow{
		ID:             id,
		Title:          "shell " + id,
		ProjectPath:    home,
		GroupPath:      "work/g-0",
		Order:          len(f.panes),
		Tool:           "shell",
		Command:        "",
		Status:         "idle",
		TmuxSession:    tmuxName,
		TmuxSocketName: f.socket,
		CreatedAt:      time.Now().Add(-time.Hour),
		ToolData:       json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.panes = append(f.panes, fakePane3419{
		name:     tmuxName,
		activity: baseActivity,
		cmd:      "bash",
		dead:     0,
		title:    "bash",
		content:  "$ \n",
	})
	f.n = len(f.panes)
	f.mu.Unlock()
	f.writeFiles(t)
}

func enableShellRunningIndicatorForTest(t *testing.T) {
	t.Helper()
	isoHome := t.TempDir()
	t.Setenv("HOME", isoHome)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	cfgDir := filepath.Join(isoHome, ".agent-deck")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte("[status]\nshell_running_indicator = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
}

func (f *issue3419Fixture) writeFiles(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var names, windows, panes, panesAct strings.Builder
	for _, p := range f.panes {
		fmt.Fprintln(&names, p.name)
		fmt.Fprintf(&windows, "%s|%d|0|@1|claude\n", p.name, p.activity)
		fmt.Fprintf(&panes, "%s|%s|%d|0|0|%s\n", p.name, p.cmd, p.dead, p.title)
		fmt.Fprintf(&panesAct, "%s|%d|%s|%d|0|0|%s\n", p.name, p.activity, p.cmd, p.dead, p.title)
		if err := os.WriteFile(filepath.Join(f.dir, "pane_"+p.name), []byte(p.content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string]string{
		"names":               names.String(),
		"windows":             windows.String(),
		"panes":               panes.String(),
		"panes_with_activity": panesAct.String(),
	} {
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *issue3419Fixture) resetCalls(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "calls"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *issue3419Fixture) readCalls(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

// TestIssue3419_QuietRecheckBackoffAndReset verifies the exponential backoff
// schedule (10s -> 20s -> 40s -> 60s cap) while unchanged, and immediate reset
// back to 10s when any key field changes.
func TestIssue3419_QuietRecheckBackoffAndReset(t *testing.T) {
	var memo quietStatusMemo
	baseTime := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	inst := session.NewInstanceWithTool("quiet-1", t.TempDir(), "claude")
	inst.Status = session.StatusWaiting
	key := quietStatusKey{
		tmuxName:     inst.GetTmuxSession().TmuxName(),
		storedStatus: session.StatusWaiting,
		hasHook:      true,
		hook:         session.HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: baseTime.Add(-time.Minute)},
		paneActivity: baseTime.Add(-30 * time.Second).Unix(),
		paneTitle:    "✳ Claude Code",
		paneCommand:  "claude",
	}

	// Initial record at t=0 -> interval 10s.
	memo.record(inst, key, baseTime)
	if !memo.reuse(inst, key, baseTime.Add(9*time.Second)) {
		t.Fatal("expected reuse at +9s")
	}
	// First forced recheck at +10s -> unchanged -> backs off to 20s.
	if memo.reuse(inst, key, baseTime.Add(10*time.Second)) {
		t.Fatal("expected forced recheck at +10s")
	}
	memo.record(inst, key, baseTime.Add(10*time.Second))

	// Reused at +29s (19s since last check), forced recheck at +30s (20s since last check).
	if !memo.reuse(inst, key, baseTime.Add(29*time.Second)) {
		t.Fatal("expected reuse at +29s (backoff should be 20s)")
	}
	if memo.reuse(inst, key, baseTime.Add(30*time.Second)) {
		t.Fatal("expected forced recheck at +30s")
	}
	memo.record(inst, key, baseTime.Add(30*time.Second))

	// Reused at +69s (39s since last check), forced recheck at +70s (40s since last check).
	if !memo.reuse(inst, key, baseTime.Add(69*time.Second)) {
		t.Fatal("expected reuse at +69s (backoff should be 40s)")
	}
	if memo.reuse(inst, key, baseTime.Add(70*time.Second)) {
		t.Fatal("expected forced recheck at +70s")
	}
	memo.record(inst, key, baseTime.Add(70*time.Second))

	// Capped at 60s: reused at +129s (59s since last check), forced recheck at +130s (60s).
	if !memo.reuse(inst, key, baseTime.Add(129*time.Second)) {
		t.Fatal("expected reuse at +129s (backoff cap should be 60s)")
	}
	if memo.reuse(inst, key, baseTime.Add(130*time.Second)) {
		t.Fatal("expected forced recheck at +130s (capped at 60s)")
	}
	memo.record(inst, key, baseTime.Add(130*time.Second))

	// Stays capped at 60s, not 120s.
	if !memo.reuse(inst, key, baseTime.Add(189*time.Second)) {
		t.Fatal("expected reuse at +189s (still capped at 60s)")
	}
	if memo.reuse(inst, key, baseTime.Add(190*time.Second)) {
		t.Fatal("expected forced recheck at +190s (must stay capped at 60s)")
	}

	// Any change (pane activity, title, command, or hook) resets backoff to 10s.
	changed := key
	changed.paneActivity++
	if memo.reuse(inst, changed, baseTime.Add(135*time.Second)) {
		t.Fatal("expected immediate miss when paneActivity changed")
	}
	memo.record(inst, changed, baseTime.Add(135*time.Second))
	if !memo.reuse(inst, changed, baseTime.Add(144*time.Second)) {
		t.Fatal("expected reuse 9s after reset")
	}
	if memo.reuse(inst, changed, baseTime.Add(145*time.Second)) {
		t.Fatal("expected forced recheck 10s after reset (backoff must reset to 10s)")
	}
}

// TestIssue3419_QuietRecheckBackoffThroughRefreshPath exercises the real
// SessionDataService.LoadMenuSnapshot -> refreshStatuses path across the full
// exponential backoff schedule (10s -> 20s -> 40s -> 60s cap), verifies
// status and quiet-probe state preservation (0 capture-pane on unchanged
// rechecks), and verifies immediate reset back to 10s when a key field changes
// (issue #3419 MINOR).
func TestIssue3419_QuietRecheckBackoffThroughRefreshPath(t *testing.T) {
	simNow := time.Now().Truncate(time.Second)
	t0 := simNow
	baseActivity := simNow.Add(-30 * time.Second).Unix()
	f, hooks := newIssue3419Fixture(t, 2, baseActivity)

	svc := NewSessionDataService(f.profile)
	svc.now = func() time.Time { return simNow }
	svc.loadHookStatuses = func() map[string]*session.HookStatus { return hooks }

	readEntry := func(id string) (quietStatusEntry, bool) {
		svc.quietStatus.mu.Lock()
		defer svc.quietStatus.mu.Unlock()
		e, ok := svc.quietStatus.entries[id]
		return e, ok
	}

	// Tick at t=0: initial real check populates memo with 10s interval.
	snap, err := svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatalf("t=0 LoadMenuSnapshot: %v", err)
	}
	initialStatus := menuSessionStatuses(snap)["q-0001"]
	if !strings.HasPrefix(initialStatus, string(session.StatusWaiting)+"/") {
		t.Fatalf("t=0 q-0001 status = %q, want waiting/*", initialStatus)
	}
	e, ok := readEntry("q-0001")
	if !ok || !e.checkedAt.Equal(t0) || e.recheckInterval != 10*time.Second {
		t.Fatalf("t=0 memo entry = (ok=%v checkedAt=%v interval=%v), want (true, %v, 10s)",
			ok, e.checkedAt, e.recheckInterval, t0)
	}

	f.resetCalls(t)

	steps := []struct {
		offset       time.Duration
		wantChecked  time.Duration
		wantInterval time.Duration
		desc         string
	}{
		{9 * time.Second, 0, 10 * time.Second, "+9s reuse"},
		{10 * time.Second, 10 * time.Second, 20 * time.Second, "+10s forced recheck -> 20s"},
		{29 * time.Second, 10 * time.Second, 20 * time.Second, "+29s reuse at 20s backoff"},
		{30 * time.Second, 30 * time.Second, 40 * time.Second, "+30s forced recheck -> 40s"},
		{69 * time.Second, 30 * time.Second, 40 * time.Second, "+69s reuse at 40s backoff"},
		{70 * time.Second, 70 * time.Second, 60 * time.Second, "+70s forced recheck -> 60s cap"},
		{129 * time.Second, 70 * time.Second, 60 * time.Second, "+129s reuse at 60s cap"},
		{130 * time.Second, 130 * time.Second, 60 * time.Second, "+130s forced recheck stays capped at 60s"},
		{189 * time.Second, 130 * time.Second, 60 * time.Second, "+189s reuse at 60s cap"},
		{190 * time.Second, 190 * time.Second, 60 * time.Second, "+190s forced recheck stays capped at 60s"},
	}

	for _, st := range steps {
		simNow = t0.Add(st.offset)
		snap, err := svc.LoadMenuSnapshot()
		if err != nil {
			t.Fatalf("%s: LoadMenuSnapshot: %v", st.desc, err)
		}
		if got := menuSessionStatuses(snap)["q-0001"]; got != initialStatus {
			t.Fatalf("%s: q-0001 status/substate = %q, want %q", st.desc, got, initialStatus)
		}
		e, ok := readEntry("q-0001")
		if !ok {
			t.Fatalf("%s: expected memo entry for q-0001", st.desc)
		}
		if !e.checkedAt.Equal(t0.Add(st.wantChecked)) || e.recheckInterval != st.wantInterval {
			t.Fatalf("%s: got (checkedAt=+%v, interval=%v), want (+%v, %v)",
				st.desc, e.checkedAt.Sub(t0), e.recheckInterval, st.wantChecked, st.wantInterval)
		}
	}

	for _, c := range f.readCalls(t) {
		if strings.Contains(c, "capture-pane") {
			t.Fatalf("unexpected capture-pane during unchanged backoff schedule: %s", c)
		}
	}

	// Any key change (e.g. pane title updates while staying waiting) resets backoff to 10s.
	simNow = t0.Add(195 * time.Second)
	f.panes[1].title = "✳ Finished updated task"
	f.writeFiles(t)
	snap, err = svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatalf("+195s change LoadMenuSnapshot: %v", err)
	}
	if got := menuSessionStatuses(snap)["q-0001"]; !strings.HasPrefix(got, string(session.StatusWaiting)+"/") {
		t.Fatalf("+195s q-0001 status = %q, want waiting/*", got)
	}
	e, ok = readEntry("q-0001")
	if !ok || !e.checkedAt.Equal(t0.Add(195*time.Second)) || e.recheckInterval != 10*time.Second {
		t.Fatalf("+195s after change: got (ok=%v checkedAt=+%v interval=%v), want (true, +195s, 10s)",
			ok, e.checkedAt.Sub(t0), e.recheckInterval)
	}

	// Verify next forced recheck runs 10s after the reset (not 60s).
	simNow = t0.Add(204 * time.Second)
	if _, err := svc.LoadMenuSnapshot(); err != nil {
		t.Fatal(err)
	}
	e, _ = readEntry("q-0001")
	if !e.checkedAt.Equal(t0.Add(195 * time.Second)) {
		t.Fatalf("+204s should reuse after reset, got checkedAt=+%v", e.checkedAt.Sub(t0))
	}
	simNow = t0.Add(205 * time.Second)
	if _, err := svc.LoadMenuSnapshot(); err != nil {
		t.Fatal(err)
	}
	e, _ = readEntry("q-0001")
	if !e.checkedAt.Equal(t0.Add(205*time.Second)) || e.recheckInterval != 20*time.Second {
		t.Fatalf("+205s after reset: got (checkedAt=+%v interval=%v), want (+205s, 20s)",
			e.checkedAt.Sub(t0), e.recheckInterval)
	}
}

// TestIssue3419_57SessionsSteadyStateTmuxLaunches simulates 57 quiet sessions
// polled once per second using a fake tmux binary that counts every launch.
// Steady-state tmux launches/s must stay under 2.0/s (one batched list-panes -a
// per tick, backed-off forced rechecks, capture-pane only on activity change).
func TestIssue3419_57SessionsSteadyStateTmuxLaunches(t *testing.T) {
	const (
		sessions     = 57
		steadyTicks  = 180 // 3 minutes of 1 Hz polling
		maxLaunchesS = 2.0
	)
	enableShellRunningIndicatorForTest(t)
	simNow := time.Now()
	baseActivity := simNow.Add(-30 * time.Second).Unix()
	f, hooks := newIssue3419Fixture(t, sessions-1, baseActivity)
	f.addShellSession(t, "q-shell", baseActivity)

	svc := NewSessionDataService(f.profile)
	svc.now = func() time.Time { return simNow }
	svc.loadHookStatuses = func() map[string]*session.HookStatus { return hooks }

	// Warmup load populates the quiet memo for all 57 sessions.
	first, err := svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatalf("warmup LoadMenuSnapshot: %v", err)
	}
	if got := len(menuSessionStatuses(first)); got != sessions {
		t.Fatalf("warmup sessions = %d, want %d", got, sessions)
	}

	// Measure steady state over 180 simulated seconds at 1 reload/second.
	f.resetCalls(t)
	for sec := 1; sec <= steadyTicks; sec++ {
		simNow = simNow.Add(time.Second)
		snap, err := svc.LoadMenuSnapshot()
		if err != nil {
			t.Fatalf("tick %d LoadMenuSnapshot: %v", sec, err)
		}
		if got := len(menuSessionStatuses(snap)); got != sessions {
			t.Fatalf("tick %d sessions = %d, want %d", sec, got, sessions)
		}
	}

	calls := f.readCalls(t)
	var batched, listWindows, listPanes, captures, showEnv int
	for _, c := range calls {
		switch {
		case strings.Contains(c, " ; "):
			// One client listing windows, panes and clients together.
			batched++
		case strings.Contains(c, "list-windows"):
			listWindows++
		case strings.Contains(c, "list-panes"):
			listPanes++
		case strings.Contains(c, "capture-pane"):
			captures++
		case strings.Contains(c, "show-environment"):
			showEnv++
		}
	}
	launchesPerSec := float64(len(calls)) / float64(steadyTicks)
	t.Logf("57 sessions over %ds steady state: total=%d (%.2f/s) [batched=%d list-windows=%d list-panes=%d capture-pane=%d show-env=%d]",
		steadyTicks, len(calls), launchesPerSec, batched, listWindows, listPanes, captures, showEnv)

	if listWindows > 0 || listPanes > 0 {
		t.Errorf("expected only batched listings, got %d list-windows and %d list-panes clients of their own", listWindows, listPanes)
	}
	// One batched listing per menu pass at most, each listing panes.
	if batched > steadyTicks {
		t.Errorf("batched listings = %d over %d passes, want at most one per pass", batched, steadyTicks)
	}
	for _, c := range calls {
		if strings.Contains(c, " ; ") && !strings.Contains(c, "list-panes -a") {
			t.Errorf("batched listing without list-panes -a: %s", c)
		}
	}
	if captures > 0 {
		t.Errorf("expected 0 capture-pane calls while no pane activity changed, got %d", captures)
	}
	if launchesPerSec >= maxLaunchesS {
		t.Fatalf("steady-state tmux launches/s = %.2f, want < %.2f (total=%d over %ds)",
			launchesPerSec, maxLaunchesS, len(calls), steadyTicks)
	}

	// After 180s steady state (all 57 sessions backed off to 60s), verify every
	// watched quietStatusKey field (hook, title, command, activity) is detected
	// immediately on the very next 1s tick (issue #3419 MINOR).
	// 1) Hook change.
	simNow = simNow.Add(time.Second)
	hooks["q-0000"] = &session.HookStatus{
		Status: "running", SessionID: "claude-0", Event: "UserPromptSubmit", UpdatedAt: simNow,
	}
	snap, err := svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := menuSessionStatuses(snap)["q-0000"]; got != string(session.StatusRunning)+"/" {
		t.Fatalf("post-steady-state hook change: q-0000 status = %q, want running/", got)
	}

	// 2) Pane title change.
	simNow = simNow.Add(time.Second)
	f.panes[1].title = "⠋ Working on task"
	f.writeFiles(t)
	snap, err = svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := menuSessionStatuses(snap)["q-0001"]; got != string(session.StatusRunning)+"/" {
		t.Fatalf("post-steady-state title change: q-0001 status = %q, want running/", got)
	}

	// 3) Foreground command change (shell session: bash -> node with unchanged title & activity).
	simNow = simNow.Add(time.Second)
	shellIdx := len(f.panes) - 1
	f.panes[shellIdx].cmd = "node"
	f.writeFiles(t)
	snap, err = svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := menuSessionStatuses(snap)["q-shell"]; got != string(session.StatusRunning)+"/" {
		t.Fatalf("post-steady-state command change: q-shell status = %q, want running/", got)
	}

	// 4) Pane activity change (triggers capture-pane and surfaces error banner).
	simNow = simNow.Add(time.Second)
	f.panes[3].activity = simNow.Unix()
	f.panes[3].content = "API Error: 401 unauthorized\nPlease run /login\n"
	f.writeFiles(t)
	f.resetCalls(t)
	snap, err = svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := menuSessionStatuses(snap)["q-0003"]; !strings.HasPrefix(got, string(session.StatusError)+"/") {
		t.Fatalf("post-steady-state activity change: q-0003 status = %q, want error/*", got)
	}
	activityCaptured := false
	for _, c := range f.readCalls(t) {
		if strings.Contains(c, "capture-pane") && strings.Contains(c, "agentdeck_q-0003") {
			activityCaptured = true
			break
		}
	}
	if !activityCaptured {
		t.Fatalf("post-steady-state activity change did not trigger capture-pane for agentdeck_q-0003")
	}
}

// TestIssue3419_StatusFlipsImmediatelyOnChange proves that even after a quiet
// session has backed off to the 60s recheck interval, a change in hook status,
// pane activity, pane title, or foreground command flips status on the very
// next 1s tick (well within the old 10s bound).
func TestIssue3419_StatusFlipsImmediatelyOnChange(t *testing.T) {
	const sessions = 6
	enableShellRunningIndicatorForTest(t)
	simNow := time.Now()
	baseActivity := simNow.Add(-30 * time.Second).Unix()
	f, hooks := newIssue3419Fixture(t, sessions, baseActivity)
	f.addShellSession(t, "q-shell", baseActivity)

	svc := NewSessionDataService(f.profile)
	svc.now = func() time.Time { return simNow }
	svc.loadHookStatuses = func() map[string]*session.HookStatus { return hooks }

	if _, err := svc.LoadMenuSnapshot(); err != nil {
		t.Fatal(err)
	}
	// Advance 140s so every session has backed off all the way to the 60s cap.
	for sec := 0; sec < 140; sec++ {
		simNow = simNow.Add(time.Second)
		if _, err := svc.LoadMenuSnapshot(); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Hook change flips session 0 to running on the very next 1s tick.
	simNow = simNow.Add(time.Second)
	hooks["q-0000"] = &session.HookStatus{
		Status: "running", SessionID: "claude-0", Event: "UserPromptSubmit", UpdatedAt: simNow,
	}
	snap, err := svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := menuSessionStatuses(snap)["q-0000"]; got != string(session.StatusRunning)+"/" {
		t.Fatalf("after running hook at 60s backoff: q-0000 status = %q, want running/", got)
	}

	// 2. Pane title spinner change flips session 1 (stale hook) to running on the very next 1s tick.
	simNow = simNow.Add(time.Second)
	f.panes[1].title = "⠋ Working on task"
	f.writeFiles(t)
	snap, err = svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := menuSessionStatuses(snap)["q-0001"]; got != string(session.StatusRunning)+"/" {
		t.Fatalf("after spinner pane title at 60s backoff: q-0001 status = %q, want running/", got)
	}

	// 3. Pane activity + error banner content change triggers capture-pane and flips session 3 to error on the very next 1s tick.
	simNow = simNow.Add(time.Second)
	f.panes[3].activity = simNow.Unix()
	f.panes[3].content = "API Error: 401 unauthorized\nPlease run /login\n"
	f.writeFiles(t)
	f.resetCalls(t)
	snap, err = svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := menuSessionStatuses(snap)["q-0003"]; !strings.HasPrefix(got, string(session.StatusError)+"/") {
		t.Fatalf("after activity+error banner at 60s backoff: q-0003 status = %q, want error/*", got)
	}
	calls := f.readCalls(t)
	captured := false
	for _, c := range calls {
		if strings.Contains(c, "capture-pane") && strings.Contains(c, "agentdeck_q-0003") {
			captured = true
			break
		}
	}
	if !captured {
		t.Fatalf("expected capture-pane for pane whose activity changed (agentdeck_q-0003); calls=%v", calls)
	}

	// 4. Foreground command change flips shell session from idle to running on
	// the very next 1s tick (with unchanged title and activity), and also breaks
	// the quiet memo for a Claude session (triggering a fresh capture-pane).
	simNow = simNow.Add(time.Second)
	shellIdx := len(f.panes) - 1
	f.panes[shellIdx].cmd = "node"
	f.panes[5].cmd = "python3"
	f.panes[5].content = "API Error: 401 unauthorized\nPlease run /login\n"
	f.writeFiles(t)
	f.resetCalls(t)
	snap, err = svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := menuSessionStatuses(snap)["q-shell"]; got != string(session.StatusRunning)+"/" {
		t.Fatalf("after foreground command change at 60s backoff: q-shell status = %q, want running/", got)
	}
	if got := menuSessionStatuses(snap)["q-0005"]; !strings.HasPrefix(got, string(session.StatusError)+"/") {
		t.Fatalf("after Claude foreground command change at 60s backoff: q-0005 status = %q, want error/*", got)
	}
	cmdCaptured := false
	for _, c := range f.readCalls(t) {
		if strings.Contains(c, "capture-pane") && strings.Contains(c, "agentdeck_q-0005") {
			cmdCaptured = true
			break
		}
	}
	if !cmdCaptured {
		t.Fatalf("expected capture-pane when pane_current_command changed on agentdeck_q-0005")
	}
}

// TestIssue3419_QuietRecheckConfigOverride verifies optional [web] quiet_recheck_s.
func TestIssue3419_QuietRecheckConfigOverride(t *testing.T) {
	var memo quietStatusMemo
	memo.setMinAge((session.WebSettings{QuietRecheckSeconds: 25}).GetQuietRecheckInterval())
	baseTime := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	inst := session.NewInstanceWithTool("quiet-cfg", t.TempDir(), "claude")
	inst.Status = session.StatusWaiting
	key := quietStatusKey{
		tmuxName:     inst.GetTmuxSession().TmuxName(),
		storedStatus: session.StatusWaiting,
		paneActivity: baseTime.Add(-30 * time.Second).Unix(),
		paneTitle:    "✳ Claude Code",
		paneCommand:  "claude",
	}
	memo.record(inst, key, baseTime)
	if !memo.reuse(inst, key, baseTime.Add(24*time.Second)) {
		t.Fatal("expected reuse before configured 25s quiet_recheck_s")
	}
	if memo.reuse(inst, key, baseTime.Add(25*time.Second)) {
		t.Fatal("expected forced recheck at configured 25s quiet_recheck_s")
	}
	memo.record(inst, key, baseTime.Add(25*time.Second))
	if !memo.reuse(inst, key, baseTime.Add(74*time.Second)) {
		t.Fatal("expected backed-off reuse up to 50s (25s * 2)")
	}
	if memo.reuse(inst, key, baseTime.Add(75*time.Second)) {
		t.Fatal("expected forced recheck at +75s (25s + 50s)")
	}
}
