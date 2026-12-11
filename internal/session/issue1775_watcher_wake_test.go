package session

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Regression for #1775: a deliberate stop/restart only superseded the
// fast-death watcher on its next 250ms poll tick, a tail long enough for a
// stale watcher to write into whatever HOME was live by then (flaky TempDir
// cleanup). Superseding must wake the watcher immediately. The watcher here
// is parked on its first tick; it must return well before that tick fires.
func TestRegression_Issue1775_SupersedingWakesFastDeathWatcherImmediately(t *testing.T) {
	supersede := map[string]func(i *Instance){
		"bumpSpawnGenAndBarrier": func(i *Instance) { i.bumpSpawnGenAndBarrier() },
		"retireFastDeathWatchers": func(i *Instance) {
			i.retireFastDeathWatchers()
		},
		"newSpawnGenWatch (a newer spawn)": func(i *Instance) { _, _ = i.newSpawnGenWatch() },
		"Kill":                             func(i *Instance) { _ = i.Kill() },
	}
	for name, fn := range supersede {
		t.Run(name, func(t *testing.T) {
			inst := NewInstance("t-1775-"+time.Now().Format("150405.000000"), t.TempDir())
			inst.Tool = "shell"
			sess := tmux.NewSession(inst.Title, t.TempDir())

			gen, wake := inst.newSpawnGenWatch()
			inst.startFastDeathWatcher("sleep 60", gen, wake, sess, inst.ID, inst.Tool, nil, "", "")

			start := time.Now()
			fn(inst)
			done := make(chan struct{})
			go func() { inst.waitForFastDeathWatchers(); close(done) }()
			select {
			case <-done:
			case <-time.After(spawnFastDeathTick + 2*time.Second):
				t.Fatal("watcher never returned after being superseded")
			}
			if took := time.Since(start); took >= spawnFastDeathTick*3/4 {
				t.Errorf("#1775: superseded watcher needed %v to notice (tick is %v); the bump must wake it immediately", took, spawnFastDeathTick)
			}
		})
	}
}
