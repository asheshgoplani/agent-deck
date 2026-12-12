package ui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/teatest"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/triggers"
)

type launchFrameEvent struct {
	elapsed         time.Duration
	sinceFirstFrame time.Duration
	msgType         string
	changed         bool
	initialLoading  bool
	headerChanged   bool
	filterChanged   bool
	bodyShifted     bool
	sidebarDiffs    []string
	previewDiffs    []string
	otherDiffs      []string
}

type launchProfileModel struct {
	h               *Home
	t0              time.Time
	stopAfter       time.Duration
	mu              sync.Mutex
	firstFrameAt    time.Time
	firstFrameText  string
	firstFrameLines []string
	prevLines       []string
	events          []launchFrameEvent
}

type launchProfileStopMsg struct{}

func (m *launchProfileModel) Init() tea.Cmd {
	return tea.Batch(
		m.h.Init(),
		tea.Tick(m.stopAfter, func(time.Time) tea.Msg { return launchProfileStopMsg{} }),
	)
}

func (m *launchProfileModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if _, ok := msg.(launchProfileStopMsg); ok {
		return m, tea.Quit
	}
	now := time.Now()
	wasLoading := m.h.initialLoading
	_, cmd := m.h.Update(msg)
	rawView := m.h.View()
	stripped := ansi.Strip(rawView)
	lines := strings.Split(stripped, "\n")

	m.mu.Lock()
	defer m.mu.Unlock()

	elapsed := now.Sub(m.t0)
	isLoading := m.h.initialLoading
	if wasLoading && !isLoading && m.firstFrameAt.IsZero() {
		m.firstFrameAt = now
		m.firstFrameText = stripped
		m.firstFrameLines = append([]string(nil), lines...)
		m.prevLines = append([]string(nil), lines...)
		m.events = append(m.events, launchFrameEvent{
			elapsed:        elapsed,
			msgType:        fmt.Sprintf("%T (FIRST POPULATED FRAME)", msg),
			changed:        true,
			initialLoading: false,
		})
		return m, cmd
	}

	ev := launchFrameEvent{
		elapsed:        elapsed,
		msgType:        fmt.Sprintf("%T", msg),
		initialLoading: isLoading,
	}
	if !m.firstFrameAt.IsZero() {
		ev.sinceFirstFrame = now.Sub(m.firstFrameAt)
	}
	if !isLoading && len(m.prevLines) > 0 {
		diffLaunchLines(&ev, m.prevLines, lines)
		if ev.changed {
			m.prevLines = append([]string(nil), lines...)
		}
	}
	m.events = append(m.events, ev)
	return m, cmd
}

func (m *launchProfileModel) View() string {
	return m.h.View()
}

func diffLaunchLines(ev *launchFrameEvent, prev, cur []string) {
	maxLen := max(len(prev), len(cur))
	for i := 0; i < maxLen; i++ {
		var p, c string
		if i < len(prev) {
			p = prev[i]
		}
		if i < len(cur) {
			c = cur[i]
		}
		if p == c {
			continue
		}
		ev.changed = true
		switch {
		case i == 0:
			ev.headerChanged = true
			ev.otherDiffs = append(ev.otherDiffs, fmt.Sprintf("L0 header:\n  - %q\n  + %q", strings.TrimSpace(p), strings.TrimSpace(c)))
		case i == 1:
			ev.filterChanged = true
			ev.otherDiffs = append(ev.otherDiffs, fmt.Sprintf("L1 filter:\n  - %q\n  + %q", strings.TrimSpace(p), strings.TrimSpace(c)))
		default:
			pLeft, pRight, pHasSep := strings.Cut(p, " │ ")
			cLeft, cRight, cHasSep := strings.Cut(c, " │ ")
			if pHasSep && cHasSep {
				if pLeft != cLeft && len(ev.sidebarDiffs) < 8 {
					ev.sidebarDiffs = append(ev.sidebarDiffs, fmt.Sprintf("L%d left: %q -> %q", i, strings.TrimSpace(pLeft), strings.TrimSpace(cLeft)))
				}
				if pRight != cRight && len(ev.previewDiffs) < 8 {
					ev.previewDiffs = append(ev.previewDiffs, fmt.Sprintf("L%d right: %q -> %q", i, strings.TrimSpace(pRight), strings.TrimSpace(cRight)))
				}
			} else {
				if pHasSep != cHasSep {
					ev.bodyShifted = true
				}
				if len(ev.otherDiffs) < 8 {
					ev.otherDiffs = append(ev.otherDiffs, fmt.Sprintf("L%d: %q -> %q", i, strings.TrimSpace(p), strings.TrimSpace(c)))
				}
			}
		}
	}
}

func cleanupLaunchedHome(h *Home) {
	h.cancel()
	if h.storageWatcher != nil {
		_ = h.storageWatcher.Close()
	}
	if h.sysStatsCollector != nil {
		h.sysStatsCollector.Stop()
	}
	if h.voiceWatch != nil {
		h.voiceWatch.Stop()
	}
	if h.hookWatcher != nil {
		h.hookWatcher.Stop()
	}
	h.StopWatcherEngine()
	if h.statusWorkerDone != nil {
		select {
		case <-h.statusWorkerDone:
		case <-time.After(3 * time.Second):
		}
	}
	tmux.SetPipeManager(nil)
	if h.storage != nil {
		_ = h.storage.Close()
	}
}

func TestLaunchSteadyFleet_NoLateFrameChange(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}

	stubLogMaintenance(t)
	t.Setenv("AGENTDECK_SKIP_UPDATE_CHECK", "1")
	t.Setenv("AGENTDECK_SUPPRESS_TMUX_WARNING", "1")
	t.Setenv("AGENTDECK_TELEMETRY", "0")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	cfgPath, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	origCfg, origCfgErr := os.ReadFile(cfgPath)
	// refresh_seconds = 30 keeps the periodic host-stats refresh outside the 3s
	// observation window while still running the immediate initial collection.
	cfgBody := `
[system_stats]
enabled = true
refresh_seconds = 30

[feedback]
disabled = true

[telemetry]
enabled = false

[updates]
check_enabled = false
`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Cleanup(func() {
		if origCfgErr == nil {
			_ = os.WriteFile(cfgPath, origCfg, 0o600)
		} else {
			_ = os.Remove(cfgPath)
		}
		session.ClearUserConfigCache()
	})
	session.ClearUserConfigCache()

	profile := fmt.Sprintf("_lf%d", time.Now().UnixNano()%100000)
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}

	db := storage.GetDB()
	_ = db.SetMeta("hooks_prompted", "declined")
	_ = db.SetMeta("hermes_hooks_prompted", "declined")
	_ = db.SetMeta("kimi_hooks_prompted", "declined")
	markNavHintShown()

	costStore := costs.NewStore(db.DB())
	if err := costStore.WriteCostEvent(costs.CostEvent{
		ID:               "launch-cost-1",
		SessionID:        "sess-000",
		Timestamp:        time.Now(),
		Model:            "claude-sonnet-4-6",
		InputTokens:      10000,
		OutputTokens:     2000,
		CostMicrodollars: 4_250_000, // $4.25
		Source:           "hook",
	}); err != nil {
		t.Fatalf("WriteCostEvent: %v", err)
	}

	runTmux := func(args ...string) *exec.Cmd {
		if sock := tmux.DefaultSocketName(); sock != "" {
			args = append([]string{"-L", sock}, args...)
		}
		return exec.Command("tmux", args...)
	}

	var liveTmuxNames []string
	t.Cleanup(func() {
		for _, name := range liveTmuxNames {
			_ = runTmux("kill-session", "-t", name).Run()
		}
	})

	workDir := t.TempDir()
	instances := make([]*session.Instance, 0, 100)
	// Fixed 2h-old timestamps prevent relative-time labels from rolling over during the 3s window.
	baseTime := time.Now().Add(-2 * time.Hour)
	// A steady fleet: 5 live tmux sessions (StatusIdle matching their live sh panes)
	// plus 95 offline sessions (StatusStopped/StatusError matching no live tmux pane).
	offlineStatuses := []session.Status{session.StatusStopped, session.StatusStopped, session.StatusError}
	tools := []string{"claude", "codex", "shell"}

	for i := 0; i < 100; i++ {
		groupIdx := i / 10
		title := fmt.Sprintf("worker-%03d", i)
		tool := tools[i%len(tools)]
		inst := session.NewInstanceWithGroupAndTool(title, workDir, fmt.Sprintf("team-%02d", groupIdx), tool)
		inst.Order = i % 10
		inst.CreatedAt = baseTime.Add(-time.Duration(i) * time.Minute)
		inst.LastAccessedAt = baseTime.Add(-time.Duration(i) * time.Minute)
		inst.Status = offlineStatuses[i%len(offlineStatuses)]

		if i < 5 {
			tmuxName := fmt.Sprintf("agentdeck_lf_%d_%d", time.Now().UnixNano(), i)
			cmd := runTmux("new-session", "-d", "-s", tmuxName, "-c", workDir, "sh", "-c", "printf 'ready prompt > \\nhello from live pane\\n'; sleep 30")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("tmux new-session %s: %v (%s)", tmuxName, err, string(out))
			}
			liveTmuxNames = append(liveTmuxNames, tmuxName)
			if i == 0 {
				_ = runTmux("new-window", "-t", tmuxName, "-n", "logs", "sleep 30").Run()
				_ = runTmux("select-window", "-t", tmuxName+":0").Run()
			}
			ts := tmux.ReconnectSessionLazy(tmuxName, title, workDir, "sh", "idle")
			ts.SocketName = tmux.DefaultSocketName()
			inst.SetTmuxSessionForTest(ts)
			inst.TmuxSocketName = tmux.DefaultSocketName()
			inst.Status = session.StatusIdle
		}
		instances = append(instances, inst)
	}

	// Give the live sh command a moment to flush its initial prompt before launch.
	time.Sleep(100 * time.Millisecond)

	// Restore cursor on the live multi-window session so the first frame paints its preview.
	_ = db.SetMeta("ui_state", fmt.Sprintf(`{"cursor_session_id":%q}`, instances[0].ID))

	gt := session.NewGroupTree(instances)
	for _, g := range gt.GroupList {
		g.Expanded = true
	}
	if err := storage.SaveWithGroups(instances, gt); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}
	_ = storage.Close()

	// Start from cold caches, matching a real process launch.
	tmux.ResetViewersCacheForTest()
	tmux.ResetSocketSessionCacheForTest()
	prevGlobalDB := statedb.GetGlobal()
	statedb.SetGlobal(nil)
	t.Cleanup(func() { statedb.SetGlobal(prevGlobalDB) })

	origWorkers := homeBackgroundWorkersEnabled
	homeBackgroundWorkersEnabled = true
	t.Cleanup(func() { homeBackgroundWorkersEnabled = origWorkers })

	t0 := time.Now()
	h := NewHomeWithProfile(profile)
	if h.storage != nil && h.storage.GetDB() != nil {
		h.SetCostStore(costs.NewStore(h.storage.GetDB().DB()))
	}
	t.Cleanup(func() { cleanupLaunchedHome(h) })

	pm := &launchProfileModel{
		h:         h,
		t0:        t0,
		stopAfter: 3000 * time.Millisecond,
	}

	tm := teatest.NewTestModel(t, pm, teatest.WithInitialTermSize(160, 40))
	tm.FinalModel(t, teatest.WithFinalTimeout(10*time.Second))

	pm.mu.Lock()
	defer pm.mu.Unlock()

	if pm.firstFrameAt.IsZero() {
		t.Fatal("first populated frame was never rendered")
	}

	t.Logf("First populated frame at: %v", pm.firstFrameAt.Sub(t0))
	var lateChanges []launchFrameEvent
	for _, ev := range pm.events {
		isFirst := strings.Contains(ev.msgType, "FIRST POPULATED")
		if isFirst || !ev.changed {
			continue
		}
		lateChanges = append(lateChanges, ev)
		t.Logf("LATE CHANGE [+%7v | after-first +%7v] %s (header=%v filter=%v shift=%v sidebar=%d preview=%d other=%d)",
			ev.elapsed.Round(time.Millisecond),
			ev.sinceFirstFrame.Round(time.Millisecond),
			ev.msgType,
			ev.headerChanged, ev.filterChanged, ev.bodyShifted,
			len(ev.sidebarDiffs), len(ev.previewDiffs), len(ev.otherDiffs))
		for _, d := range ev.otherDiffs {
			t.Logf("  OTHER: %s", d)
		}
		for _, d := range ev.sidebarDiffs {
			t.Logf("  SIDEBAR: %s", d)
		}
		for _, d := range ev.previewDiffs {
			t.Logf("  PREVIEW: %s", d)
		}
	}

	firstHeader := ""
	if len(pm.firstFrameLines) > 0 {
		firstHeader = pm.firstFrameLines[0]
	}

	if strings.Contains(pm.firstFrameText, "Loading preview...") {
		t.Errorf("first frame showed placeholder 'Loading preview...' instead of live preview")
	}
	if !strings.Contains(pm.firstFrameText, "hello from live pane") {
		t.Errorf("first frame missing live pane preview content")
	}
	if strings.Contains(pm.firstFrameText, "viewers unknown") {
		t.Errorf("first frame showed 'viewers unknown' (cold viewers cache)")
	}
	if !strings.Contains(pm.firstFrameText, "no viewers") {
		t.Errorf("first frame missing resolved viewers status 'no viewers'")
	}
	if !strings.Contains(pm.firstFrameText, "▾○ worker-000") {
		t.Errorf("first frame missing multi-window chevron '▾○ worker-000' (cold pane/window cache)")
	}
	if !strings.Contains(firstHeader, "⛁") {
		t.Errorf("first frame header missing system stats segment: %q", firstHeader)
	}
	if !strings.Contains(firstHeader, "$4.25") {
		t.Errorf("first frame header missing today's cost '$4.25': %q", firstHeader)
	}
	if len(lateChanges) != 0 {
		t.Errorf("expected 0 frame changes after first populated frame on a steady fleet, got %d", len(lateChanges))
	}
}

func TestStorageWatcherInitialLoadDoesNotSpuriouslyReload(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveInstance(&statedb.InstanceRow{ID: "s1", Title: "steady", Status: "idle"}); err != nil {
		t.Fatalf("SaveInstance: %v", err)
	}
	w, err := NewStorageWatcher(db)
	if err != nil {
		t.Fatalf("NewStorageWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	// Real startup runs initial sessionLoadCmd (beginLoad -> Load -> endLoad -> acknowledge)
	// before checkAndNotify has ever ticked. That initial load must settle cleanly without
	// signalling a spurious reload.
	acknowledgeWatcher(t, w, db)
	requireNoWatcherSignal(t, w)
	w.checkAndNotify()
	requireNoWatcherSignal(t, w)
}

func TestLaunchInitialTriggersResolvedAgainstLoadedSessions(t *testing.T) {
	stubLogMaintenance(t)
	t.Setenv("AGENTDECK_SKIP_UPDATE_CHECK", "1")
	t.Setenv("AGENTDECK_SUPPRESS_TMUX_WARNING", "1")
	t.Setenv("AGENTDECK_TELEMETRY", "0")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	profile := fmt.Sprintf("_lt%d", time.Now().UnixNano()%100000)
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	db := storage.GetDB()
	_ = db.SetMeta("hooks_prompted", "declined")
	_ = db.SetMeta("hermes_hooks_prompted", "declined")
	_ = db.SetMeta("kimi_hooks_prompted", "declined")
	markNavHintShown()

	inst := session.NewInstanceWithTool("triggered-worker", t.TempDir(), "claude")
	inst.Status = session.StatusIdle
	gt := session.NewGroupTree([]*session.Instance{inst})
	if err := storage.SaveWithGroups([]*session.Instance{inst}, gt); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}
	_ = storage.Close()

	prevGlobalDB := statedb.GetGlobal()
	statedb.SetGlobal(nil)
	t.Cleanup(func() { statedb.SetGlobal(prevGlobalDB) })

	h := NewHomeWithProfile(profile)
	t.Cleanup(func() { cleanupLaunchedHome(h) })

	var mu sync.Mutex
	var capturedSessions [][]triggers.Resolved
	feed := &recordingTriggersFeed{
		rev: "rev-1",
		onLoad: func(sessions []triggers.Resolved) []triggers.View {
			mu.Lock()
			copied := append([]triggers.Resolved(nil), sessions...)
			capturedSessions = append(capturedSessions, copied)
			mu.Unlock()
			var views []triggers.View
			for _, s := range sessions {
				if s.SessionID == inst.ID {
					views = append(views, triggers.View{
						ID:       "hourly-check",
						Kind:     "cron",
						Target:   triggers.Target{SessionID: s.SessionID, Title: s.Title, Resolved: true},
						Health:   triggers.HealthOK,
						Schedule: "@hourly",
						Runnable: true,
					})
				}
			}
			return views
		},
	}
	h.triggersFeed = feed

	pm := &launchProfileModel{
		h:         h,
		t0:        time.Now(),
		stopAfter: 400 * time.Millisecond,
	}
	tm := teatest.NewTestModel(t, pm, teatest.WithInitialTermSize(120, 40))
	tm.FinalModel(t, teatest.WithFinalTimeout(5*time.Second))

	mu.Lock()
	defer mu.Unlock()
	if len(capturedSessions) == 0 {
		t.Fatal("triggers feed was never loaded during launch")
	}
	found := false
	for _, s := range capturedSessions[len(capturedSessions)-1] {
		if s.SessionID == inst.ID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("triggers feed resolved against %v; expected loaded session %q", capturedSessions[len(capturedSessions)-1], inst.ID)
	}
	if got := h.triggerBadges[inst.ID]; got.Count != 1 {
		t.Fatalf("trigger badge for %q = %+v, want count=1 on launch", inst.ID, got)
	}
}

type recordingTriggersFeed struct {
	rev    string
	onLoad func([]triggers.Resolved) []triggers.View
}

func (f *recordingTriggersFeed) Rev() (string, error) { return f.rev, nil }
func (f *recordingTriggersFeed) Load(_ string, sessions []triggers.Resolved) ([]triggers.View, error) {
	return f.onLoad(sessions), nil
}

// A background status pass can run while the first group headers are
// rendered, both before and after the render snapshot is published.
func TestBuildGroupRenderStats_ConcurrentStatusUpdate(t *testing.T) {
	inst := &session.Instance{ID: "worker", GroupPath: "demo", Status: session.StatusIdle}
	h := &Home{groupTree: session.NewGroupTree([]*session.Instance{inst})}
	snapshot := map[string]sessionRenderState{inst.ID: {status: session.StatusWaiting}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			inst.SetStatusThreadSafe(session.StatusRunning)
			inst.SetStatusThreadSafe(session.StatusIdle)
		}
	}()
	for range 100 {
		if got := h.buildGroupRenderStats(snapshot)["demo"]; got.waiting != 1 || got.running != 0 {
			t.Errorf("snapshot counts = (%d waiting, %d running), want (1, 0)", got.waiting, got.running)
			break
		}
		if got := h.buildGroupRenderStats(nil)["demo"]; got.waiting != 0 || got.sessionCount != 1 {
			t.Errorf("live counts = (%d waiting, %d total), want (0, 1)", got.waiting, got.sessionCount)
			break
		}
	}
	<-done
}

// A heartbeat can commit while the first watcher poll reads the registry.
// Confirm that an overlapping metadata write alone does not flash Reloading,
// but a new session committed at the same point still invalidates the list.
func TestStorageWatcherCommitDuringFirstPoll(t *testing.T) {
	for _, change := range []string{"metadata", "new session"} {
		t.Run(change, func(t *testing.T) {
			db := newTestDB(t)
			w, err := NewStorageWatcher(db)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = w.Close() }()
			acknowledgeWatcher(t, w, db)
			if err := db.SetMeta("poll", "start"); err != nil {
				t.Fatal(err)
			}
			fired := false
			restore := db.SetRegistryStatusReadHookForTest(func() {
				if fired {
					return
				}
				fired = true
				if change == "metadata" {
					if err := db.SetMeta("poll", "during"); err != nil {
						t.Fatal(err)
					}
				} else if err := db.SaveInstance(&statedb.InstanceRow{ID: "late", Title: "late", Status: "stopped"}); err != nil {
					t.Fatal(err)
				}
			})
			defer restore()
			w.checkAndNotify()
			if !fired {
				t.Fatal("expected a commit during the registry read")
			}
			if change == "metadata" {
				requireNoWatcherSignal(t, w)
			} else {
				requireWatcherSignal(t, w)
			}
		})
	}
}
