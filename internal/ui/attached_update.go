package ui

import (
	"log/slog"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/update"
	tea "github.com/charmbracelet/bubbletea"
)

// Updates while attached (defect 310). The binary watch and auto_restart
// run on the tick, which stops for the whole attach (the loop is parked in
// tea.Exec), so a deck left attached never took an update and nothing said
// one was waiting. The attach worker (heartbeat.go) now also looks for a
// newer build and tells the person in the attach to detach; the detach
// back to the home screen then runs the existing restart path at once
// instead of a tick later, which a quick re-attach used to beat. Nothing
// here interrupts an attach. [updates].auto_restart=false turns both off.

// attachUpdateNoticeEvery is how often the notice is repeated; the tmux
// status line (or a remote's) paints over it after a while.
const attachUpdateNoticeEvery = 10 * time.Minute

// attachUpdate is what the attach worker knows about a newer build. The
// loop publishes its binary watch here (shareUpdateState), the worker adds
// what it probed itself while attached, and the detach hands that back.
type attachUpdate struct {
	mu          sync.Mutex
	noticeMu    sync.Mutex     // serialises ShowAttachNotice calls between tick and async probe
	probeWG     sync.WaitGroup // joined when runAttachedHeartbeat exits
	exe         string
	running     string
	probed      binaryFingerprint // file the loop last probed
	installed   string            // newer build the loop knows of
	holdUntil   time.Time         // the loop holds that build back until this time (failed dry run)
	updating    bool              // the unattended updater is still running
	updaterDone bool              // the unattended updater goroutine finished while attached
	blocked     bool              // a non-attach restartBlockReason would refuse at detach
	probing     bool              // an async version probe goroutine is currently running
	gen         uint64            // bumped by each detach; a probe from before it is dropped
	found       binaryFingerprint // file the worker probed while attached
	foundVer    string            // its version when newer, else ""
	failed      binaryFingerprint // file whose probe failed
	failures    int               // failed probes of it, up to binaryProbeMaxFailures
	noticeAt    time.Time
	noticeVer   string
}

// shareUpdateState publishes the binary watch for the attach worker. Event
// loop only.
func (h *Home) shareUpdateState() {
	a := &h.attachUpdate
	a.mu.Lock()
	defer a.mu.Unlock()
	w := h.binaryWatch
	if w == nil {
		a.exe = ""
		return
	}
	a.exe, a.running, a.probed, a.installed = w.execPath, w.runningVersion, w.probed, w.installedVersion
	// A detach would not restart into a held target or past a running
	// updater (maybeAutoRestart), so the notice must not say it would.
	// Store holdUntil (not a frozen bool) so a hold that expires during a
	// long attach stops suppressing the notice, and respect updaterDone so
	// an updater goroutine that finishes while attached clears updating.
	a.holdUntil = h.autoRestartHoldUntil
	if h.autoInstallInFlight == "" {
		a.updating = false
		a.updaterDone = false
	} else if !a.updaterDone {
		a.updating = true
	}
	a.blocked = h.restartBlockedExcludingAttach()
}

// setUpdaterActive updates the attach worker's view of the unattended updater
// goroutine so an attach that started while the updater was running notices
// when the updater finishes before detach.
func (a *attachUpdate) setUpdaterActive(active bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if active {
		a.updating = true
		a.updaterDone = false
	} else {
		a.updating = false
		a.updaterDone = true
	}
}

// attachUpdateNotice is the line shown in the attach.
func attachUpdateNotice(version string) string {
	return "agent-deck v" + version + " is installed: detach to restart"
}

// attachedUpdateTick is the attach worker's update look: while attached it
// shows the notice when a newer build waits and auto_restart is on, at most
// every attachUpdateNoticeEvery or when the version changes. It never
// restarts anything and never blocks the heartbeat worker on a slow version
// probe: probing a newly landed file runs on its own goroutine.
func (h *Home) attachedUpdateTick(now time.Time) {
	a := &h.attachUpdate
	if !h.isAttaching.Load() {
		a.mu.Lock()
		a.noticeAt, a.noticeVer = time.Time{}, ""
		a.mu.Unlock()
		return
	}
	if !h.autoRestartEnabled() {
		return
	}
	version := h.attachedUpdateVersionOrStartProbe(now)
	if version == "" {
		return
	}
	h.maybeShowAttachedUpdateNotice(now, version)
}

func (h *Home) maybeShowAttachedUpdateNotice(now time.Time, version string) {
	h.maybeShowAttachedUpdateNoticeForGen(now, version, 0, false)
}

func (h *Home) maybeShowAttachedUpdateNoticeForGen(now time.Time, version string, gen uint64, checkGen bool) {
	a := &h.attachUpdate
	a.noticeMu.Lock()
	defer a.noticeMu.Unlock()
	a.mu.Lock()
	if !h.isAttaching.Load() || a.blocked || a.updating || (checkGen && a.gen != gen) {
		a.mu.Unlock()
		return
	}
	due := a.noticeAt.IsZero() || now.Sub(a.noticeAt) >= attachUpdateNoticeEvery || version != a.noticeVer
	a.mu.Unlock()
	if due && tmux.ShowAttachNotice(attachUpdateNotice(version)) {
		a.mu.Lock()
		if !checkGen || a.gen == gen {
			a.noticeAt, a.noticeVer = now, version
		}
		a.mu.Unlock()
		uiLog.Info("tui_update_notice_attached", slog.String("running", Version), slog.String("installed", version))
	}
}

// attachedUpdateVersionOrStartProbe returns a ready newer version without
// blocking, or starts at most one background goroutine to probe a newly landed
// binary off the heartbeat worker.
func (h *Home) attachedUpdateVersionOrStartProbe(now time.Time) string {
	a := &h.attachUpdate
	a.mu.Lock()
	exe, running, probed, installed, holdUntil, updating, blocked, probing := a.exe, a.running, a.probed, a.installed, a.holdUntil, a.updating, a.blocked, a.probing
	found, foundVer, failed, failures, gen := a.found, a.foundVer, a.failed, a.failures, a.gen
	a.mu.Unlock()
	if updating || blocked {
		return ""
	}
	// A failed restart invalidates the cached version for notice purposes.
	// At expiry even an unchanged file must pass the asynchronous checks.
	if holdUntil.IsZero() && installed != "" {
		return installed
	}
	if exe == "" || probing {
		return ""
	}
	fp, err := statBinary(exe)
	retryHeld := !holdUntil.IsZero() && !now.Before(holdUntil)
	if err != nil || (fp.Equal(probed) && !retryHeld) {
		return ""
	}
	if fp.Equal(found) {
		return foundVer
	}
	if fp.Equal(failed) && failures >= binaryProbeMaxFailures {
		return ""
	}
	a.mu.Lock()
	if a.probing || a.gen != gen {
		a.mu.Unlock()
		return ""
	}
	a.probing = true
	a.probeWG.Add(1)
	a.mu.Unlock()
	orphanFn, checkFn, probeFn, loadSettingsFn := orphanCheck, checkRestartExecutable, probeBinaryVersion, loadUpdateSettings
	go h.probeAttachedUpdate(exe, running, fp, gen, now, orphanFn, checkFn, probeFn, loadSettingsFn)
	return ""
}

func (h *Home) probeAttachedUpdate(
	exe, running string,
	fp binaryFingerprint,
	gen uint64,
	now time.Time,
	orphanFn func(string) string,
	checkFn func(string) error,
	probeFn func(string) (string, error),
	loadSettingsFn func() session.UpdateSettings,
) {
	a := &h.attachUpdate
	defer a.probeWG.Done()
	var version string
	var err error
	if orphanFn(exe) != "" || checkFn(exe) != nil {
		err = errRestartBlocked
	} else {
		version, err = probeFn(exe)
	}
	a.mu.Lock()
	a.probing = false
	if a.gen != gen {
		a.mu.Unlock()
		return // a detach came in between; this probe is stale
	}
	if err != nil || version == "" {
		if fp.Equal(a.failed) {
			a.failures++
		} else {
			a.failed, a.failures = fp, 1
		}
		a.mu.Unlock()
		return
	}
	if !update.InstalledVersionNeedsRestart(version, running) {
		version = ""
	}
	a.found, a.foundVer = fp, version
	a.mu.Unlock()
	if version != "" && h.autoUpdateSuppressedReason == "" && loadSettingsFn().GetAutoRestart() {
		h.maybeShowAttachedUpdateNoticeForGen(now, version, gen, true)
	}
}

// restartOnDetach runs when an attach returns to the home screen: it hands
// the worker's probe to the binary watch and runs the existing auto
// restart right away. Event loop only.
func (h *Home) restartOnDetach() tea.Cmd {
	a := &h.attachUpdate
	a.mu.Lock()
	found, version := a.found, a.foundVer
	a.found, a.foundVer, a.noticeAt, a.noticeVer = binaryFingerprint{}, "", time.Time{}, ""
	a.failed, a.failures = binaryFingerprint{}, 0
	a.gen++
	a.mu.Unlock()
	if version != "" && h.binaryWatch != nil {
		h.binaryWatch.recordProbe(found, version, nil)
	}
	if h.installedUpdateVersion() == "" {
		return nil
	}
	return h.maybeAutoRestart()
}
