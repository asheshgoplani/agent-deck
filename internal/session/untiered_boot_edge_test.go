package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A Claude child started with a custom or wrapped command gets no fresh-start
// token (#2954), so its idle or waiting edges at boot, before it ran any turn
// and before a transcript exists, took the legacy branch and woke the parent
// with an untiered (urgent) status-only record.
func TestUntieredBootEdge(t *testing.T) {
	const (
		drop   = "drop"    // consumed, nothing reaches the parent
		notYet = "not yet" // left for the next poll, nothing reaches the parent
		record = "record"  // the legacy urgent record, as before
	)
	for _, tc := range []struct {
		name, status string
		substate     Substate // cached for the edge
		pane         Substate // what a pane capture shows
		sessionStart bool     // the SessionStart hook fired
		turnRan      bool     // turn_seq moved: a turn started
		noHooks      bool     // Claude's hooks are not installed
		ownDir       bool     // the command sets its own CLAUDE_CONFIG_DIR
		age          time.Duration
		want         string
	}{
		{"before any hook", "idle", SubstateNone, SubstateNone, false, false, false, false, time.Second, notYet},
		{"prompt before any hook", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, false, false, false, false, time.Second, notYet},
		{"prompt after SessionStart", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, true, false, false, false, time.Second, drop},
		{"waiting, pane shows the prompt", "waiting", SubstateNone, SubstateIdleAtEmptyPrompt, true, false, false, false, 30 * time.Second, drop},
		{"waiting, pane unrecognised", "waiting", SubstateNone, SubstateNone, true, false, false, false, time.Second, notYet},
		{"error", "error", SubstateNone, SubstateNone, false, false, false, false, time.Second, record},
		{"menu", "waiting", SubstateInteractiveMenu, SubstateNone, true, false, false, false, time.Second, record},
		{"a turn ran", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, true, true, false, false, time.Second, record},
		{"hooks not installed", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, true, false, true, false, time.Second, record},
		{"command sets its own config dir", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, true, false, false, true, time.Second, record},
		{"past the boot timeout", "idle", SubstateNone, SubstateNone, false, false, false, false, 10 * time.Minute, record},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTurnTestFixture(t)
			if !tc.noHooks {
				if _, err := InjectClaudeHooks(GetClaudeConfigDir()); err != nil {
					t.Fatalf("InjectClaudeHooks: %v", err)
				}
			}
			path := hookStatusFilePath(f.child.ID)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.turnRan {
				if err := os.WriteFile(path, []byte(`{"status":"running","event":"UserPromptSubmit","turn_seq":1}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// A wrapped launch command gets no fresh-start token (#2954).
			f.child.Command = `/bin/sh -c 'exec claude "$@"' agentdeck`
			if tc.ownDir {
				// Hooks in a dir the deck does not resolve: turn_seq proves nothing.
				f.child.Command = `env CLAUDE_CONFIG_DIR=/tmp/other claude`
			}
			f.child.CreatedAt = time.Now().Add(-tc.age)
			f.untokenedSpawn(t, f.child.CreatedAt)
			if tc.sessionStart && !tc.turnRan {
				f.turnSeqFile(t, 0) // the handler's SessionStart records the zero
			}
			if tc.sessionStart {
				appendHookHistoryLine(t, f.child.ID, "SessionStart", time.Now())
			}
			savedSub, savedPane, savedHook := turnCachedSubstate, restartPaneSubstate, restartHookStatus
			turnCachedSubstate = func(*Instance) Substate { return tc.substate }
			restartPaneSubstate = func(*Instance) string { return string(tc.pane) }
			restartHookStatus = func(string) *HookStatus {
				if tc.sessionStart {
					return &HookStatus{Status: "waiting", Event: "SessionStart", UpdatedAt: time.Now()}
				}
				return nil
			}
			t.Cleanup(func() { turnCachedSubstate, restartPaneSubstate, restartHookStatus = savedSub, savedPane, savedHook })

			ev, ok := f.d.emitTurn("default", f.child, f.byID, "running", tc.status, time.Now(), true)
			got := f.inboxRecords(t)
			switch tc.want {
			case record:
				if !ok || len(got) != 1 || !got[0].IsUrgent() || *f.sends != 1 {
					t.Fatalf("legacy attention lost: ok=%v records=%+v wakes=%d", ok, got, *f.sends)
				}
				return
			case drop:
				if !ok || ev.DeliveryResult != transitionDeliveryDropped {
					t.Fatalf("the boot must be consumed as dropped: ok=%v result=%s", ok, ev.DeliveryResult)
				}
			case notYet:
				if ok {
					t.Fatalf("an unjudged boot must be left for the next poll: result=%s", ev.DeliveryResult)
				}
			}
			if len(got) != 0 || *f.sends != 0 {
				t.Fatalf("boot edge must not wake: records=%+v wakes=%d", got, *f.sends)
			}
			// The child's first real reply is still delivered, exactly once.
			turnCachedSubstate = func(*Instance) Substate { return SubstateIdleAtEmptyPrompt }
			f.appendTurn(t, fxHuman("u1", "review the change"), fxAssistantText("a1", "Should I post the findings?"))
			statuses := map[string]string{f.child.ID: tc.status, f.parent.ID: "waiting"}
			f.observeAllPaths(statuses)
			f.observeAllPaths(statuses)
			got = f.inboxRecords(t)
			if len(got) != 1 || got[0].TurnUUID != "a1" || got[0].Tier != TurnTierUrgent || *f.sends != 1 {
				t.Fatalf("first reply must wake once: records=%+v wakes=%d", got, *f.sends)
			}
		})
	}
}

// untokenedSpawn writes the record a spawn with no fresh-start token leaves,
// raw so that the test builds on a binary without it.
func (f *turnTestFixture) untokenedSpawn(t *testing.T, at time.Time) {
	t.Helper()
	writeTokenFile("untokened-start", f.child.ID, ".json", map[string]any{"at": at})
}

// untokenedBoot is a wrapped Claude child spawned at spawned: hooks installed,
// the count recorded as zero, its SessionStart fired a second later and its
// pane at the empty prompt. A test changes what its case is about.
type untokenedBoot struct {
	*turnTestFixture
	t    *testing.T
	hook *HookStatus
	pane Substate
}

func newUntokenedBoot(t *testing.T, spawned time.Time) *untokenedBoot {
	t.Helper()
	b := &untokenedBoot{turnTestFixture: newTurnTestFixture(t), t: t, pane: SubstateIdleAtEmptyPrompt}
	if _, err := InjectClaudeHooks(GetClaudeConfigDir()); err != nil {
		t.Fatalf("InjectClaudeHooks: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(hookStatusFilePath(b.child.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	b.child.Command = `/bin/sh -c 'exec claude "$@"' agentdeck`
	b.child.CreatedAt = spawned
	b.untokenedSpawn(t, spawned)
	b.turnSeqFile(t, 0)
	b.hookEvent("SessionStart", spawned.Add(time.Second))
	savedSub, savedPane, savedHook := turnCachedSubstate, restartPaneSubstate, restartHookStatus
	turnCachedSubstate = func(*Instance) Substate { return b.pane }
	restartPaneSubstate = func(*Instance) string { return string(b.pane) }
	restartHookStatus = func(string) *HookStatus { return b.hook }
	t.Cleanup(func() { turnCachedSubstate, restartPaneSubstate, restartHookStatus = savedSub, savedPane, savedHook })
	return b
}

// hookEvent is what the hook handler does for event at at: it writes the
// hook file, then appends the event to the history unless [health] is off.
func (b *untokenedBoot) hookEvent(event string, at time.Time) {
	b.hook = &HookStatus{Status: "waiting", Event: event, UpdatedAt: at.Truncate(time.Second), ReceivedAt: at}
	if cfg, err := LoadUserConfig(); err == nil && cfg != nil && !cfg.Health.IsEnabled() {
		return
	}
	appendHookHistoryLine(b.t, b.child.ID, event, at)
}

// appendHookHistoryLine appends event at at to id's hook event history, the
// file cmd/agent-deck/hook_events.go writes.
func appendHookHistoryLine(t *testing.T, id, event string, at time.Time) {
	t.Helper()
	path := filepath.Join(filepath.Dir(hookStatusFilePath(id)), id+".events.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, `{"at":%q,"event":%q}`+"\n", at.Format(time.RFC3339Nano), event); err != nil {
		t.Fatal(err)
	}
}

func (b *untokenedBoot) edge(status string, at time.Time) bool {
	_, ok := b.d.emitTurn("default", b.child, b.byID, "running", status, at, true)
	return ok
}

// boot is an edge that must be judged the boot now, not retried later.
func (b *untokenedBoot) boot(t *testing.T, status string, at time.Time) {
	t.Helper()
	if !b.edge(status, at) {
		t.Fatalf("the %s edge must be judged the boot, not left for the next poll", status)
	}
	b.wantQuiet(t)
}

func (b *untokenedBoot) wantWake(t *testing.T) {
	t.Helper()
	if got := b.inboxRecords(t); len(got) != 1 || !got[0].IsUrgent() || *b.sends != 1 {
		t.Fatalf("the edge must wake the parent once: records=%+v wakes=%d", got, *b.sends)
	}
}

func (b *untokenedBoot) wantQuiet(t *testing.T) {
	t.Helper()
	if got := b.inboxRecords(t); len(got) != 0 || *b.sends != 0 {
		t.Fatalf("the boot must not wake the parent: records=%+v wakes=%d", got, *b.sends)
	}
}

// The permission hook runs before its dialog is drawn, and neither it nor a
// blocking Notification moves turn_seq: the pane still shows the empty prompt,
// but the child waits for an answer.
func TestUntieredBootEdge_PermissionPromptIsNotBoot(t *testing.T) {
	for _, event := range []string{"PermissionRequest", "Notification"} {
		t.Run(event, func(t *testing.T) {
			now := time.Now()
			b := newUntokenedBoot(t, now.Add(-10*time.Second))
			b.hookEvent(event, now.Add(-time.Second))
			b.edge("waiting", now)
			b.wantWake(t)
		})
		t.Run(event+" after a confirmed boot", func(t *testing.T) {
			now := time.Now()
			b := newUntokenedBoot(t, now.Add(-10*time.Second))
			b.boot(t, "idle", now.Add(-5*time.Second))
			b.hookEvent(event, now.Add(-time.Second))
			b.edge("waiting", now)
			b.wantWake(t)
		})
	}
	// SessionStart is async: it can land over the permission hook in the hook
	// file, and only the event history still shows the request.
	t.Run("SessionStart lands last", func(t *testing.T) {
		now := time.Now()
		b := newUntokenedBoot(t, now.Add(-10*time.Second))
		line := fmt.Sprintf(`{"at":%q,"event":"PermissionRequest"}`+"\n", now.Add(-time.Second).Format(time.RFC3339Nano))
		path := filepath.Join(filepath.Dir(hookStatusFilePath(b.child.ID)), b.child.ID+".events.jsonl")
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		b.edge("waiting", now)
		b.wantWake(t)
	})
}

// A count that is missing or cannot be read is not a zero, and a hook of an
// earlier process says nothing about this one's config dir.
func TestUntieredBootEdge_UnknownTurnSeqIsNotZero(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, b *untokenedBoot, hook, sidecar string){
		"no count recorded": func(t *testing.T, _ *untokenedBoot, _, sidecar string) {
			if err := os.Remove(sidecar); err != nil {
				t.Fatal(err)
			}
		},
		"malformed count": func(t *testing.T, _ *untokenedBoot, _, sidecar string) {
			if err := os.WriteFile(sidecar, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"unreadable count": func(t *testing.T, _ *untokenedBoot, _, sidecar string) {
			if err := os.Remove(sidecar); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(sidecar, 0o700); err != nil { // root reads any mode
				t.Fatal(err)
			}
		},
		"malformed hook file": func(t *testing.T, b *untokenedBoot, _, _ string) {
			writeHookFileForTest(t, b.child.ID, `{"status":"waiting","event":"SessionStart","turn_seq":"x"}`)
		},
		"unreadable hook file": func(t *testing.T, _ *untokenedBoot, hook, _ string) {
			if err := os.Mkdir(hook, 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			b := newUntokenedBoot(t, now.Add(-10*time.Second))
			hook := hookStatusFilePath(b.child.ID)
			breakIt(t, b, hook, filepath.Join(filepath.Dir(hook), b.child.ID+".turnseq"))
			b.edge("idle", now)
			b.wantWake(t)
		})
	}
	t.Run("only an earlier process's hooks fired", func(t *testing.T) {
		now := time.Now()
		b := newUntokenedBoot(t, now.Add(-10*time.Second))
		b.hookEvent("SessionStart", now.Add(-time.Minute))
		if b.edge("idle", now) {
			t.Fatal("not the boot until this process's SessionStart fires")
		}
		b.wantQuiet(t)
		b.edge("idle", now.Add(10*time.Minute))
		b.wantWake(t)
	})
	t.Run("no spawn record", func(t *testing.T) {
		now := time.Now()
		b := newUntokenedBoot(t, now.Add(-10*time.Second))
		path, err := runtimeTokenPath("untokened-start", b.child.ID, ".json")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		b.edge("idle", now)
		b.wantWake(t)
	})
}

// The boot window starts at the spawn, not when the row was added: a launch
// can wait in its group's queue for longer than the window.
func TestUntieredBootEdge_WindowStartsAtSpawn(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-5*time.Second))
	b.child.CreatedAt = now.Add(-10 * time.Minute)
	b.boot(t, "idle", now)
}

// A confirmed boot stays one for that process: acknowledged after the window
// (waiting -> idle at the same prompt), it wakes nobody. A turn or a new spawn
// ends that.
func TestUntieredBootEdge_ConfirmedBootOutlivesWindow(t *testing.T) {
	later := func(now time.Time) time.Time { return now.Add(10 * time.Minute) }
	for name, tc := range map[string]struct {
		then func(t *testing.T, b *untokenedBoot, now time.Time)
		wake bool
	}{
		"acknowledged": {func(*testing.T, *untokenedBoot, time.Time) {}, false},
		// The TUI removes the hook file on attach-return (ClearHookStatus).
		"acknowledged by an attach": {func(_ *testing.T, b *untokenedBoot, _ time.Time) { b.hook = nil }, false},
		"daemon restarted":          {func(_ *testing.T, b *untokenedBoot, _ time.Time) { b.restartDaemon() }, false},
		"two days of sweeps": {func(t *testing.T, b *untokenedBoot, now time.Time) {
			for h := 1; h <= 48; h++ {
				b.d.sweepFreshStartTokens(b.byID, now.Add(time.Duration(h)*time.Hour))
			}
		}, false},
		"a turn ran": {func(t *testing.T, b *untokenedBoot, _ time.Time) { b.turnSeqFile(t, 1) }, true},
		"a new spawn, not confirmed": {func(t *testing.T, b *untokenedBoot, now time.Time) {
			b.untokenedSpawn(t, now.Add(time.Minute))
		}, true},
		"the process ended": {func(_ *testing.T, b *untokenedBoot, now time.Time) {
			b.hookEvent("SessionEnd", now.Add(time.Minute))
		}, true},
		"pane unrecognised": {func(_ *testing.T, b *untokenedBoot, _ time.Time) { b.pane = SubstateNone }, true},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			b := newUntokenedBoot(t, now.Add(-10*time.Second))
			b.boot(t, "waiting", now)
			tc.then(t, b, now)
			if tc.wake {
				b.edge("idle", later(now))
				b.wantWake(t)
			} else {
				b.boot(t, "idle", later(now))
			}
		})
	}
}

// The records of a session no profile holds any more do not pile up.
func TestUntieredBootEdge_OrphanRecordsAreSwept(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	b.boot(t, "idle", now)
	storage, err := NewStorageWithProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	// The registry row goes; the deletion's own cleanup does not run, so the
	// sweep alone must take the records.
	if _, err := storage.DeleteInstanceDeferredCleanup(b.child.ID); err != nil {
		t.Fatal(err)
	}
	b.d.sweepFreshStartTokens(nil, now.Add(25*time.Hour))
	for _, suffix := range []string{".json", ".boot"} {
		path, err := runtimeTokenPath("untokened-start", b.child.ID, suffix)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s outlived its session: %v", suffix, err)
		}
	}
}

// Every spawn starts its own boot window: a restart must replace the record of
// the process it ends, or its boot would be judged by the old one.
func TestUntieredBootEdge_EverySpawnIsRecorded(t *testing.T) {
	requireTmux(t)
	home := isolatedHomeDir(t)
	setupStubClaudeOnPATH(t, home)
	inst := newClaudeInstanceForDispatch(t, home)
	path, err := runtimeTokenPath("untokened-start", inst.ID, ".json")
	if err != nil {
		t.Fatal(err)
	}
	for _, spawn := range []struct {
		name string
		run  func() error
	}{{"start", inst.Start}, {"restart", inst.Restart}} {
		before := time.Now()
		if err := spawn.run(); err != nil {
			t.Fatalf("%s: %v", spawn.name, err)
		}
		var rec struct {
			At time.Time `json:"at"`
		}
		data, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(data, &rec) != nil || rec.At.Before(before) || rec.At.After(time.Now()) {
			t.Fatalf("%s left no record of its own spawn: %s (%v)", spawn.name, data, err)
		}
	}
}

// The daemon read a blocking hook event; the async SessionStart lands over it
// in the hook file before the edge is judged, and the event's history line
// has not landed yet. The event the daemon read is the news.
func TestUntieredBootEdge_CapturedBlockingEventIsNews(t *testing.T) {
	for _, event := range []string{"PermissionRequest", "Notification"} {
		t.Run(event, func(t *testing.T) {
			now := time.Now()
			b := newUntokenedBoot(t, now.Add(-10*time.Second))
			candidate := hookTransitionCandidate{ToStatus: "waiting", Timestamp: now.Add(-2 * time.Second).Truncate(time.Second), Event: event}
			statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
			b.d.emitHookTransitionCandidates("default", b.byID, statuses, statuses, map[string]hookTransitionCandidate{b.child.ID: candidate})
			b.wantWake(t)
		})
	}
}

// The handler appends the history line after it writes the hook file: a
// SessionStart that is not in the history yet proves no boot.
func TestUntieredBootEdge_SessionStartNeedsItsHistoryLine(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	noHookHistory(t, b.child.ID)
	if b.edge("idle", now) {
		t.Fatal("a SessionStart missing from the history must leave the edge for the next poll")
	}
	b.wantQuiet(t)
	appendHookHistoryLine(t, b.child.ID, "SessionStart", now.Add(-9*time.Second))
	b.boot(t, "idle", now)
}

// A menu held over many polls wakes the parent once, a daemon restart does not
// tell it again, and the menu closing is no news.
func TestUntieredBootEdge_HeldMenuWakesOnce(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	b.pane = SubstateInteractiveMenu
	for range 3 {
		poll()
	}
	b.wantWake(t)
	b.restartDaemon()
	b.d.seedTurnBaseline("default", b.byID, statuses)
	poll()
	b.pane = SubstateIdleAtEmptyPrompt
	poll()
	b.wantWake(t)
}

// A menu that opened while the daemon was down was never told: the restarted
// daemon's seed must not count it as told.
func TestUntieredBootEdge_MenuWhileDaemonDownWakes(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	b.d.recordTerminalTurns("default", b.byID, statuses, nil)
	b.wantQuiet(t)
	b.restartDaemon()
	b.pane = SubstateInteractiveMenu
	b.d.seedTurnBaseline("default", b.byID, statuses)
	b.d.recordTerminalTurns("default", b.byID, statuses, nil)
	b.wantWake(t)
}

// wantWakes is wantWake for the n-th wake of one child: n urgent records, n
// wakes.
func (b *untokenedBoot) wantWakes(t *testing.T, n int, why string) {
	t.Helper()
	got := b.inboxRecords(t)
	urgent := 0
	for _, r := range got {
		if r.IsUrgent() {
			urgent++
		}
	}
	if len(got) != n || urgent != n || *b.sends != n {
		t.Fatalf("%s: want %d wakes, got records=%+v wakes=%d", why, n, got, *b.sends)
	}
}

// A permission prompt answered in a quiet boot (the pane seen clear well
// after its hook) does not hide a menu that opens later: the hook stays in
// the history, but it no longer asks for anything.
func TestUntieredBootEdge_AnsweredHookDoesNotHideLaterMenu(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-60*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	b.hookEvent("PermissionRequest", now.Add(-30*time.Second))
	b.pane = SubstateInteractiveMenu
	poll()
	poll()
	b.wantWakes(t, 1, "the permission prompt")
	b.pane = SubstateIdleAtEmptyPrompt
	poll()
	b.wantWakes(t, 1, "the prompt answered")
	b.pane = SubstateInteractiveMenu
	poll()
	poll()
	b.wantWakes(t, 2, "a later menu after the answered prompt")
}

// Each menu of a quiet boot is its own wake: the second one must not share
// the first one's identity, or the notifier and the inbox fold it into the
// first.
func TestUntieredBootEdge_SecondMenuWakesAgain(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-60*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	b.pane = SubstateInteractiveMenu
	poll()
	b.wantWakes(t, 1, "the first menu")
	b.pane = SubstateIdleAtEmptyPrompt
	poll()
	b.pane = SubstateInteractiveMenu
	poll()
	poll()
	b.wantWakes(t, 2, "the second menu")
	b.restartDaemon()
	b.d.seedTurnBaseline("default", b.byID, statuses)
	poll()
	b.wantWakes(t, 2, "the second menu, held over a daemon restart")
}

// The restarted daemon seeds as told only the attention the last wake
// carried: a new permission prompt that came while it was down is news,
// though the last wake came after the boot.
func TestUntieredBootEdge_NewPromptWhileDaemonDownWakes(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-60*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	b.hookEvent("PermissionRequest", now.Add(-40*time.Second))
	b.pane = SubstateInteractiveMenu
	poll()
	b.wantWakes(t, 1, "the first prompt")
	b.restartDaemon()
	b.hookEvent("PermissionRequest", now.Add(-5*time.Second))
	b.d.seedTurnBaseline("default", b.byID, statuses)
	poll()
	b.wantWakes(t, 2, "the prompt that came while the daemon was down")
}

// A boot whose confirmation cannot be saved is not judged the boot: its
// dropped edge would commit the poll key, and with no confirmation the boot
// is not quiet, so a later menu would repeat that key and never wake.
func TestUntieredBootEdge_UnsavedConfirmationIsRetried(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	path, err := runtimeTokenPath("untokened-start", b.child.ID, ".boot") // literals: the test builds on main
	if err != nil {
		t.Fatal(err)
	}
	// A non-empty directory at the path: the rename over it fails.
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	poll()
	b.wantQuiet(t)
	b.pane = SubstateInteractiveMenu
	poll()
	b.wantWake(t)
}

// A pane capture stands in for the cached substate only until the cache
// shows something newer: a menu that comes back after a cached clear is a
// new occurrence, though the cache falls back to none within bootPaneRecheck
// of the capture that saw the first menu.
func TestUntieredBootEdge_MenuAfterCachedClearWakesAgain(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-60*time.Second))
	cached := SubstateIdleAtEmptyPrompt
	saved := turnCachedSubstate
	turnCachedSubstate = func(*Instance) Substate { return cached }
	t.Cleanup(func() { turnCachedSubstate = saved })
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	cached, b.pane = SubstateNone, SubstateInteractiveMenu
	poll()
	b.wantWakes(t, 1, "the first menu, seen by a pane capture")
	cached = SubstateIdleAtEmptyPrompt
	poll()
	cached = SubstateNone
	poll()
	poll()
	b.wantWakes(t, 2, "a menu after a cached clear")
}
