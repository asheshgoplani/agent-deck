package session

import (
	"log/slog"
	"time"
)

// Issue #3271: the idle-timeout watcher (#1143) ran only inside the TUI's
// status sweep, so with no TUI open (notify-daemon alone, or next to
// `web --no-tui`) a session's idle timeout was never enforced. While no TUI
// is alive the daemon is the only status prober and writer, so it enforces
// idle timeouts in that same pass. While a TUI is alive the TUI enforces them
// and the daemon drops its baselines (syncProfile), so a session is never
// watched by both.

// daemonIdleTimeoutTickEvery is how often the daemon ticks a profile's
// watcher: the TUI's cadence (home.go), since a tick runs capture-pane on
// every armed session.
const daemonIdleTimeoutTickEvery = 60 * time.Second

// daemonIdleTimeouts is one profile's watcher and the time of its last tick.
type daemonIdleTimeouts struct {
	watcher  *IdleTimeoutWatcher
	lastTick time.Time
}

// enforceIdleTimeouts ticks the profile's idle-timeout watcher over the
// instances this no-TUI pass probed, at most every d.idleTimeoutEvery. A
// session past its timeout is stopped like any other stop (defect 317: its
// row gets stopped right after the kill, so the idle-death watch (#2806)
// never reports it as a crash), and statuses records the stop for the rest of
// the pass.
func (d *TransitionDaemon) enforceIdleTimeouts(profile string, storage *Storage, probed []*Instance, statuses map[string]string) {
	armed := false
	for _, inst := range probed {
		if inst.IdleTimeoutSecs > 0 {
			armed = true
			break
		}
	}
	state := d.idleTimeouts[profile]
	if !armed {
		// Nothing to watch: no capture-pane, and no baseline to keep.
		delete(d.idleTimeouts, profile)
		return
	}
	now := time.Now()
	if state != nil && now.Sub(state.lastTick) < d.idleTimeoutEvery {
		return
	}
	if state == nil {
		state = &daemonIdleTimeouts{}
		state.watcher = NewIdleTimeoutWatcher(IdleTimeoutWatcherConfig{Stop: d.stopIdleTimedOut})
		d.idleTimeouts[profile] = state
	}
	state.lastTick = now
	d.idleStopPass = idleStopPass{storage: storage, statuses: statuses}
	defer func() { d.idleStopPass = idleStopPass{} }()
	state.watcher.Tick(probed)
}

// idleStopPass is the storage and status map of the pass whose watcher tick
// is running; Stop callbacks read it.
type idleStopPass struct {
	storage  *Storage
	statuses map[string]string
}

// stopIdleTimedOut stops inst the way the CLI and web stops do: read the row,
// kill, write stopped right after the kill.
func (d *TransitionDaemon) stopIdleTimedOut(inst *Instance) error {
	pass := d.idleStopPass
	pre := BeforeStopKill(pass.storage, inst.ID)
	if err := inst.Kill(); err != nil {
		return err
	}
	WriteStoppedAfterKill(pass.storage, inst, pre)
	if pass.statuses != nil {
		pass.statuses[inst.ID] = string(StatusStopped)
	}
	idleLog.Info("idle_timeout_daemon_stop",
		slog.String("instance_id", inst.ID),
		slog.Int64("idle_timeout_secs", inst.IdleTimeoutSecs),
	)
	return nil
}
