package update

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Installing and healing the update timer without a separate step (#2472).
//
// Three of four Linux remotes once had no canonical agent-deck-autoupdate
// timer at all, only a hand-made agentdeck-autoupdate pair (no hyphen) that
// `update --check` did not recognise, so their timely update depended on the
// controller's SSH nudge alone. EnsureTimer is the one decision every path
// shares: the explicit `update --install-timer`, and the automatic install
// and heal (`update --unattended`, the TUI's periodic check, the notify
// daemon at start, `update --ensure-timer` that `remote update` runs). The
// automatic form leaves an active canonical timer as its owner wrote it,
// installs one where none exists, re-enables an inactive one and repairs a
// pin to a binary that is gone; the explicit form also rewrites a stale
// pair, backing up what it replaces. Both migrate the legacy pair: the
// canonical pair is installed and verified first, then the legacy timer is
// disabled and the legacy unit files are moved to a backup next to them,
// never deleted.

// Timer ensure actions, as TimerEnsureResult.Action reports them.
const (
	// TimerActionNone: an active, current timer was left alone.
	TimerActionNone = "none"
	// TimerActionInstalled: the canonical timer was installed (or its
	// units rewritten and re-enabled).
	TimerActionInstalled = "installed"
	// TimerActionMigrated: the legacy pair was retired in favour of the
	// canonical timer.
	TimerActionMigrated = "migrated"
	// TimerActionLoaded: an installed but unloaded or inactive timer was
	// loaded again without rewriting it (automatic mode: launchd
	// bootstrap, systemd enable --now).
	TimerActionLoaded = "loaded"
	// TimerActionStopped: a legacy timer in a directory this user cannot
	// write was stopped and left in place (Note says where). Nothing was
	// migrated: an admin's enable can bring it back at the next login.
	TimerActionStopped = "stopped"
	// TimerActionRepointed: the installed timer's service (or plist) was
	// rewritten, with a backup, so its run reads this run's config.toml
	// (XDG_CONFIG_HOME); nothing else changed.
	TimerActionRepointed = "repointed"
	// TimerActionSkipped: nothing could or may be done here; Reason says
	// why (no systemd user session, unpinnable build, manage_timer off).
	TimerActionSkipped = "skipped"
)

// legacyBackupSuffix is appended (with a timestamp) to a retired legacy
// unit file.
const legacyBackupSuffix = ".bak-agentdeck-"

// TimerEnsureResult is what EnsureTimer did, for the one output line, the
// --json document and the logs.
type TimerEnsureResult struct {
	Action string `json:"action"`
	Reason string `json:"reason,omitempty"`
	// Migrated names the legacy unit retired by this run.
	Migrated string `json:"migrated,omitempty"`
	// Backups lists where retired legacy unit files, and canonical unit
	// files a rewrite replaced, were moved.
	Backups []string `json:"backups,omitempty"`
	// Services lists the other background services' unit files or plists
	// the off-mode heal pointed at this run's config.toml
	// (WithServiceHealWhenOff).
	Services []string `json:"services,omitempty"`
	// Note says what was deliberately left as found (a legacy unit in a
	// directory this user cannot write).
	Note string `json:"note,omitempty"`
	// Status is the timer state after the run (before it, for a dry run).
	Status TimerStatus `json:"status"`
}

// Changed reports whether the run installed, migrated, loaded or
// rewrote anything.
func (r TimerEnsureResult) Changed() bool {
	if len(r.Services) > 0 {
		return true
	}
	switch r.Action {
	case TimerActionInstalled, TimerActionMigrated, TimerActionLoaded, TimerActionStopped, TimerActionRepointed:
		return true
	}
	return false
}

// Line is the one-line summary every caller prints.
func (r TimerEnsureResult) Line() string {
	line := r.line()
	if r.Note != "" {
		line += " (" + r.Note + ")"
	}
	return line
}

func (r TimerEnsureResult) line() string {
	switch r.Action {
	case TimerActionMigrated:
		if r.Migrated == LegacySystemdTimerService {
			return "migrated legacy service " + r.Migrated + " -> " + SystemdTimerTimer
		}
		return "migrated legacy timer " + r.Migrated + " -> " + SystemdTimerTimer
	case TimerActionStopped:
		if r.Reason != "" {
			return "stopped legacy timer " + LegacySystemdTimerTimer + ": " + r.Reason
		}
		return "stopped legacy timer " + LegacySystemdTimerTimer + "; " + SystemdTimerTimer + " runs the updates"
	case TimerActionInstalled:
		return fmt.Sprintf("installed update timer (%s): %s", r.Status.Kind, r.Status.Path)
	case TimerActionRepointed:
		return fmt.Sprintf("update timer now reads this run's config.toml (%s): %s", r.Status.Kind, r.Status.Path)
	case TimerActionLoaded:
		return fmt.Sprintf("loaded update timer (%s): %s", r.Status.Kind, r.Status.Path)
	case TimerActionNone:
		return fmt.Sprintf("update timer already active (%s): %s", r.Status.Kind, r.Status.Path)
	case TimerActionSkipped:
		return "update timer not managed: " + r.Reason
	}
	return "update timer: " + r.Action
}

// TimerEnsurePlan is the plan EnsureTimer would run and the result it
// predicts; an empty plan means nothing to do (Result says why).
type TimerEnsurePlan struct {
	Plan
	Result TimerEnsureResult
}

// PlanEnsureTimer decides what bringing the timer to "installed, active,
// current, no legacy unit" takes on this host. auto is the automatic
// install/heal: it never pins an unpinnable build, needs a reachable init
// system first, never rewrites an active canonical unit (an owner's edit
// survives) except to add this run's custom XDG_CONFIG_HOME to one that
// passes none and reads a config.toml that does not turn updates off
// (repointWhenOn), and on macOS never replaces the loaded plist from
// inside its own job. The explicit form (auto false) rewrites a stale
// timer and moves the replaced files to a backup first.
// Read-only: it queries the init system through r but changes nothing.
func PlanEnsureTimer(c TimerConfig, r Runner, auto bool) (TimerEnsurePlan, error) {
	if err := c.configHomeErr(); err != nil {
		return TimerEnsurePlan{}, err
	}
	switch c.GOOS {
	case "linux":
		return planEnsureSystemd(c, r, auto), nil
	case "darwin":
		return planEnsureLaunchd(c, r, auto), nil
	}
	return TimerEnsurePlan{}, fmt.Errorf("update timer is not supported on %s", c.GOOS)
}

// EnsureTimer plans and runs PlanEnsureTimer. A skip is not an error; a
// failed step is, with Result still naming what was attempted.
func EnsureTimer(c TimerConfig, r Runner, auto bool, log *slog.Logger) (TimerEnsureResult, error) {
	if log == nil {
		log = updateLog
	}
	p, err := PlanEnsureTimer(c, r, auto)
	if err != nil {
		return TimerEnsureResult{Action: TimerActionSkipped, Reason: err.Error(), Status: QueryTimerStatus(c, nil)}, err
	}
	return RunEnsurePlan(c, r, p, log)
}

// RunEnsurePlan executes a plan from PlanEnsureTimer and reports the timer
// state afterwards.
func RunEnsurePlan(c TimerConfig, r Runner, p TimerEnsurePlan, log *slog.Logger) (TimerEnsureResult, error) {
	if log == nil {
		log = updateLog
	}
	res := p.Result
	if len(p.Steps) == 0 {
		return res, nil
	}
	if err := p.Execute(r, log); err != nil {
		res.Status = QueryTimerStatus(c, r)
		log.Error("update_timer_ensure_failed", slog.String("action", res.Action), slog.String("err", err.Error()))
		return res, err
	}
	res.Status = QueryTimerStatus(c, r)
	log.Info("update_timer_ensured", slog.String("action", res.Action), slog.String("kind", res.Status.Kind), slog.String("migrated", res.Migrated))
	return res, nil
}

func planEnsureSystemd(c TimerConfig, r Runner, auto bool) TimerEnsurePlan {
	st := QueryTimerStatus(c, r)
	p := TimerEnsurePlan{Result: TimerEnsureResult{Status: st}}
	if auto && c.Unpinnable != "" {
		p.Result.Action, p.Result.Reason = TimerActionSkipped, c.Unpinnable
		return p
	}
	if reason := systemdUserBusUnavailable(r); reason != "" {
		p.Result.Action, p.Result.Reason = TimerActionSkipped, reason
		return p
	}
	stamp := c.now().UTC().Format("20060102-150405")
	canonical, action := TimerActionNone, ""
	switch {
	case st.Kind != TimerKindSystemd:
		// No canonical timer unit at all: install it.
		action = TimerActionInstalled
	case auto:
		// The automatic heal leaves an existing canonical pair as its
		// owner wrote it (a customised schedule, a pin to another
		// installed binary) and only repairs what stops it running: a
		// missing service, a pinned binary that is gone, a timer that is
		// not active. Rewriting a working unit on every unattended run
		// would silently revert the owner's edits (#2472 review). A
		// service written before the timer carried a custom
		// XDG_CONFIG_HOME gets this run's (service only: the timer unit
		// and its schedule stay), unless the config.toml it reads now
		// turns updates off.
		switch {
		case !fileExists(c.ServicePath()) || pinnedBinaryMissing(c.ServicePath(), c.Exe):
			action = TimerActionInstalled
			// Repairing the pin never points the timer away from a
			// config.toml that turns updates off: the rewritten
			// service keeps passing the one the old service did.
			if offHome, ok := c.installedOffConfigHome(); ok {
				c.ConfigHome = offHome
			}
		case c.repointWhenOn():
			steps, backups := repointSteps(c, st, stamp, true)
			p.Steps = append(p.Steps, steps...)
			p.Result.Backups = append(p.Result.Backups, backups...)
			canonical = TimerActionRepointed
		case !st.Active:
			p.Steps = append(p.Steps, systemdEnableSteps()...)
			canonical = TimerActionLoaded
		}
	default:
		// The explicit --install-timer brings the pair to what this
		// binary renders, backing up whatever it replaces.
		if !st.Active || !fileHasContent(c.ServicePath(), c.SystemdService()) || !fileHasContent(c.TimerPath(), c.SystemdTimer()) {
			action = TimerActionInstalled
		}
	}
	if action == TimerActionInstalled {
		steps, backups := canonicalBackupSteps(c, stamp)
		p.Steps = append(append(p.Steps, steps...), systemdInstallSteps(c)...)
		p.Result.Backups = append(p.Result.Backups, backups...)
		canonical = TimerActionInstalled
	}
	p.Result.Action = canonical
	if st.LegacyPath != "" {
		steps, backups, note := legacyRetireSteps(c, r, st, stamp)
		p.Steps = append(p.Steps, steps...)
		p.Result.Backups = append(p.Result.Backups, backups...)
		p.Result.Note = note
		switch {
		case len(steps) == 0:
		case note == "":
			p.Result.Action, p.Result.Migrated = TimerActionMigrated, st.LegacyUnit
		case canonical == TimerActionNone:
			// Only stopped: its files stay where they are, so this is
			// not a migration (an install or load in the same run keeps
			// its own action; the note says the legacy timer stopped).
			p.Result.Action = TimerActionStopped
		}
	}
	return p
}

// canonicalBackupSteps moves an existing canonical unit file whose content
// differs from what this binary renders to a timestamped backup beside it,
// so a rewrite never loses the owner's version of it.
func canonicalBackupSteps(c TimerConfig, stamp string) ([]Step, []string) {
	var steps []Step
	var backups []string
	for _, f := range []struct {
		desc, path string
		want       []byte
	}{{"back up systemd service", c.ServicePath(), c.SystemdService()}, {"back up systemd timer", c.TimerPath(), c.SystemdTimer()}} {
		if !fileExists(f.path) || fileHasContent(f.path, f.want) {
			continue
		}
		to := uniqueBackupPath(f.path + legacyBackupSuffix + stamp)
		steps = append(steps, Step{Desc: f.desc, MovePath: f.path, MoveTo: to})
		backups = append(backups, to)
	}
	return steps, backups
}

// pinnedBinaryMissing reports whether the service's ExecStart runs an
// absolute path that no longer exists. A path equal to exe is the running
// binary's own stable path, so it exists; a relative command or a shell
// wrapper cannot be judged and counts as present.
func pinnedBinaryMissing(servicePath, exe string) bool {
	data, err := os.ReadFile(servicePath)
	if err != nil {
		return false
	}
	pinned := execStartBinary(string(data))
	if pinned == "" || pinned == exe || !filepath.IsAbs(pinned) {
		return false
	}
	_, err = os.Stat(pinned)
	return os.IsNotExist(err)
}

// execStartBinary returns the program of a unit's first ExecStart line,
// unquoted and without systemd's prefix characters; "" when there is none.
func execStartBinary(unit string) string {
	for _, line := range strings.Split(unit, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart=")
		if !ok {
			continue
		}
		v = strings.TrimLeft(strings.TrimSpace(v), "-@:+!")
		if rest, ok := strings.CutPrefix(v, `"`); ok {
			var b strings.Builder
			for i := 0; i < len(rest); i++ {
				switch rest[i] {
				case '\\':
					if i+1 < len(rest) {
						i++
						b.WriteByte(rest[i])
					}
				case '"':
					return b.String()
				default:
					b.WriteByte(rest[i])
				}
			}
			return b.String()
		}
		if fields := strings.Fields(v); len(fields) > 0 {
			return fields[0]
		}
		return ""
	}
	return ""
}

// legacyRetireSteps retires the hand-made unit st names: it disables the
// legacy timer and moves the legacy unit files to a timestamped backup
// beside them. The steps run after the canonical timer is verified active,
// so a failure here never leaves the host with no timer.
//
// A legacy unit whose directory this user cannot write (found through
// `systemctl --user cat` in /etc/systemd/user, say) is never moved: it is
// stopped while it is active and otherwise left alone with a note, so the
// automatic heal does not fail, or repeat the disable, on every run. A
// lone legacy service (its timer already gone) runs nothing; it is backed
// up the same way so it does not linger.
func legacyRetireSteps(c TimerConfig, r Runner, st TimerStatus, stamp string) (steps []Step, backups []string, note string) {
	dir := filepath.Dir(st.LegacyPath)
	isTimer := st.LegacyUnit == LegacySystemdTimerTimer
	if !dirWritable(dir) {
		note = "legacy unit " + st.LegacyPath + " left in place: " + dir + " is not writable"
		if isTimer {
			if active, _ := systemdUnitActive(r, LegacySystemdTimerTimer); active {
				steps = append(steps, Step{Desc: "stop legacy timer", Argv: []string{"systemctl", "--user", "disable", "--now", LegacySystemdTimerTimer}, Tolerate: func(string, error) bool { return true }})
				note += "; stopped it"
			}
		}
		return steps, nil, note
	}
	if isTimer {
		steps = append(steps, Step{Desc: "disable legacy timer", Argv: []string{"systemctl", "--user", "disable", "--now", LegacySystemdTimerTimer}, Tolerate: func(string, error) bool { return true }})
	}
	files := []struct{ desc, path string }{{"back up legacy service", filepath.Join(dir, LegacySystemdTimerService)}}
	if isTimer {
		files = append([]struct{ desc, path string }{{"back up legacy timer", st.LegacyPath}}, files...)
	}
	for _, f := range files {
		if !fileExists(f.path) {
			continue
		}
		to := uniqueBackupPath(f.path + legacyBackupSuffix + stamp)
		steps = append(steps, Step{Desc: f.desc, MovePath: f.path, MoveTo: to})
		backups = append(backups, to)
	}
	if len(steps) > 0 {
		steps = append(steps, Step{Desc: "reload systemd", Argv: []string{"systemctl", "--user", "daemon-reload"}})
	}
	return steps, backups, ""
}

// uniqueBackupPath returns p, or p.N for the first N that does not exist, so
// a backup never overwrites an earlier one.
func uniqueBackupPath(p string) string {
	if !fileExists(p) {
		return p
	}
	for i := 1; ; i++ {
		candidate := p + "." + strconv.Itoa(i)
		if !fileExists(candidate) {
			return candidate
		}
	}
}

func planEnsureLaunchd(c TimerConfig, r Runner, auto bool) TimerEnsurePlan {
	// Keep the schedule an existing plist chose: re-rendering with a fresh
	// random minute would make every check think the file is stale.
	if data, err := os.ReadFile(c.PlistPath()); err == nil {
		if minute, ok := launchdScheduleMinute(data); ok {
			c.Minute = minute
		}
	}
	st := QueryTimerStatus(c, r)
	p := TimerEnsurePlan{Result: TimerEnsureResult{Status: st}}
	if auto {
		if c.Unpinnable != "" {
			p.Result.Action, p.Result.Reason = TimerActionSkipped, c.Unpinnable
			return p
		}
		if out, err := r.Run("launchctl", "print", launchctlDomain(c.UID)); err != nil {
			p.Result.Action, p.Result.Reason = TimerActionSkipped, "launchd gui domain unavailable: "+firstLine(out)
			return p
		}
		switch {
		case !st.Installed:
			install, _ := InstallTimerPlan(c)
			p.Plan, p.Result.Action = install, TimerActionInstalled
		case c.repointWhenOn() && (!st.Active || !c.InTimer):
			// A plist written before the timer carried a custom
			// XDG_CONFIG_HOME: rewrite it (with a backup) and reload it,
			// unless this run is that loaded job itself.
			steps, backups := repointSteps(c, st, c.now().UTC().Format("20060102-150405"), true)
			p.Steps, p.Result.Backups, p.Result.Action = steps, backups, TimerActionRepointed
		case !st.Active:
			// Installed but not loaded, so this run cannot be inside it:
			// bootstrap it again, never rewrite it.
			target := launchctlTarget(c.UID, AutoupdateLabel)
			p.Steps = []Step{
				{Desc: "load timer", Argv: []string{"launchctl", "bootstrap", launchctlDomain(c.UID), c.PlistPath()}},
				{Desc: "verify timer", Argv: []string{"launchctl", "print", target}},
			}
			p.Result.Action = TimerActionLoaded
		default:
			p.Result.Action = TimerActionNone
		}
		return p
	}
	if st.Installed && st.Active && fileHasContent(c.PlistPath(), c.LaunchdPlist()) {
		p.Result.Action = TimerActionNone
		return p
	}
	install, _ := InstallTimerPlan(c)
	p.Plan, p.Result.Action = install, TimerActionInstalled
	return p
}

// launchdScheduleMinute reads StartCalendarInterval.Minute from a plist.
func launchdScheduleMinute(data []byte) (int, bool) {
	detail := launchdScheduleDetail(data)
	var hour, minute int
	if _, err := fmt.Sscanf(detail, "daily at %d:%d", &hour, &minute); err != nil {
		return 0, false
	}
	return minute, true
}

func fileHasContent(path string, want []byte) bool {
	got, err := os.ReadFile(path)
	return err == nil && string(got) == string(want)
}

// findLegacySystemdTimer locates a hand-made agentdeck-autoupdate.timer: in
// the user unit dir, else wherever `systemctl --user cat` says it lives.
// Returns its path and contents, both empty when there is none.
func findLegacySystemdTimer(c TimerConfig, r Runner) (path, content string) {
	p := filepath.Join(c.SystemdUserDir, LegacySystemdTimerTimer)
	if data, err := os.ReadFile(p); err == nil {
		return p, string(data)
	}
	if r == nil {
		return "", ""
	}
	out, err := r.Run("systemctl", "--user", "cat", LegacySystemdTimerTimer)
	if err != nil {
		return "", ""
	}
	// `systemctl cat` prints "# <fragment path>" before the unit body.
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# /") && strings.HasSuffix(line, "/"+LegacySystemdTimerTimer) {
			return strings.TrimPrefix(line, "# "), out
		}
	}
	return "", ""
}

// legacyScheduleDetail renders the legacy timer's OnCalendar lines.
func legacyScheduleDetail(unit string) string {
	var cal []string
	for _, line := range strings.Split(unit, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "OnCalendar="); ok {
			cal = append(cal, v)
		}
	}
	if len(cal) == 0 {
		return "hand-made legacy unit"
	}
	return strings.Join(cal, ", ") + " (hand-made legacy unit)"
}

// systemdUnitActive asks `systemctl --user is-active unit`; note is set when
// the answer says there is no user manager to ask.
func systemdUnitActive(r Runner, unit string) (active bool, note string) {
	out, err := r.Run("systemctl", "--user", "is-active", unit)
	if reason := noUserBusReason(out, err); reason != "" {
		return false, reason
	}
	return err == nil && strings.TrimSpace(out) == "active", ""
}

// systemdUserBusUnavailable returns why `systemctl --user` cannot manage
// units here (no systemctl, no user bus, no user manager), "" when it can.
// `is-system-running` exits non-zero for a merely degraded manager, so only
// the answer's text decides.
func systemdUserBusUnavailable(r Runner) string {
	out, err := r.Run("systemctl", "--user", "is-system-running")
	if reason := noUserBusReason(out, err); reason != "" {
		return reason
	}
	if strings.TrimSpace(out) == "offline" {
		return "no systemd user session: user manager offline"
	}
	return ""
}

// noUserBusReason classifies a systemctl --user answer that never reached a
// user manager.
func noUserBusReason(out string, err error) string {
	if err != nil && exitCode(err) == -1 {
		return "no systemd user session: " + err.Error()
	}
	lower := strings.ToLower(out)
	if strings.Contains(lower, "failed to connect to bus") || strings.Contains(lower, "failed to connect to user scope bus") ||
		strings.Contains(lower, "dbus_session_bus_address") {
		return "no systemd user session: " + firstLine(out)
	}
	return ""
}

// systemdTimerTimes reads a timer's last trigger and next elapse. UTC
// timestamps are asked for first; a systemd too old for --timestamp gets
// the plain query, parsed in local time.
func systemdTimerTimes(r Runner, unit string) (last, next string) {
	props := []string{"-p", "LastTriggerUSec", "-p", "NextElapseUSecRealtime", unit}
	out, err := r.Run(append([]string{"systemctl", "--user", "show", "--timestamp=utc"}, props...)...)
	if err != nil {
		if out, err = r.Run(append([]string{"systemctl", "--user", "show"}, props...)...); err != nil {
			return "", ""
		}
	}
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "LastTriggerUSec":
			last = systemdTimestamp(value)
		case "NextElapseUSecRealtime":
			next = systemdTimestamp(value)
		}
	}
	return last, next
}

// systemdTimestamp normalises a `systemctl show` timestamp to RFC 3339 UTC,
// keeping the raw text when it does not parse; "n/a" and zero become "".
func systemdTimestamp(v string) string {
	v = strings.TrimSpace(v)
	switch v {
	case "", "n/a", "0":
		return ""
	}
	for _, layout := range []string{"Mon 2006-01-02 15:04:05 MST", "Mon 2006-01-02 15:04:05.000000 MST"} {
		t, err := time.ParseInLocation(layout, v, time.Local)
		if err != nil {
			continue
		}
		// An abbreviation that is neither UTC nor known to the local zone
		// parses with offset 0 (Go cannot know its offset): keep the raw
		// text rather than report a wrong instant.
		if name, offset := t.Zone(); offset == 0 && name != "UTC" && name != "GMT" {
			return v
		}
		return t.UTC().Format(time.RFC3339)
	}
	return v
}

// repointWhenOn reports whether the automatic heal, with automatic updates
// on, points the installed timer at this run's XDG_CONFIG_HOME: only when
// this run has one, the unit passes none (it predates the timer carrying
// one) and the config.toml it reads now does not turn updates off. A unit
// that already passes a value is left alone, so runs with different values
// never rewrite it back and forth.
func (c TimerConfig) repointWhenOn() bool {
	if c.ConfigHome == "" || c.ConfigOff == nil {
		return false
	}
	carried, err := InstalledTimerConfigHome(c)
	return err == nil && carried == "" && !c.ConfigOff("")
}

// installedOffConfigHome returns the XDG_CONFIG_HOME the installed
// service passes when it differs from this run's and the config.toml it
// names turns updates off (ConfigOff); ok is false otherwise, or when the
// value cannot be read or carried.
func (c TimerConfig) installedOffConfigHome() (string, bool) {
	if c.ConfigOff == nil {
		return "", false
	}
	carried, err := InstalledTimerConfigHome(c)
	if err != nil || sameConfigHome(carried, timerConfigHome(c.ConfigHome)) || !c.ConfigOff(carried) {
		return "", false
	}
	if (TimerConfig{ConfigHome: carried}).configHomeErr() != nil {
		return "", false
	}
	return carried, true
}

// repointWhenOff reports whether, with automatic updates off in this run's
// config.toml, the installed timer must be pointed at it: it reads another
// config.toml that does not turn updates off, or which one it reads cannot
// be told.
func (c TimerConfig) repointWhenOff() bool {
	carried, err := InstalledTimerConfigHome(c)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false
	case err != nil:
		return true
	case sameConfigHome(carried, timerConfigHome(c.ConfigHome)):
		return false
	}
	return c.ConfigOff == nil || !c.ConfigOff(carried)
}

// PlanRepointWhenOff is the timer heal while automatic updates are off in
// this run's config.toml (check_enabled = false or an unreadable file).
// It checks for and installs nothing: it only rewrites the installed
// timer's service (or plist), keeping a backup, so the timer's run reads
// this config.toml, and only when the timer now reads another one that
// does not turn updates off (ConfigOff). It never installs a missing
// timer, never loads or enables one that is not, never migrates a legacy
// unit, never pins an unpinnable build and on macOS never reloads the
// timer from inside its own job. An active hand-made legacy timer that
// reads another, updates-on config.toml is stopped, its files kept (see
// withLegacyStopWhenOff). Read-only, like PlanEnsureTimer.
func PlanRepointWhenOff(c TimerConfig, r Runner) (TimerEnsurePlan, error) {
	if err := c.configHomeErr(); err != nil {
		return TimerEnsurePlan{}, err
	}
	switch c.GOOS {
	case "linux":
	case "darwin":
		if data, err := os.ReadFile(c.PlistPath()); err == nil {
			if minute, ok := launchdScheduleMinute(data); ok {
				c.Minute = minute
			}
		}
	default:
		return TimerEnsurePlan{}, fmt.Errorf("update timer is not supported on %s", c.GOOS)
	}
	p := TimerEnsurePlan{Result: TimerEnsureResult{Action: TimerActionSkipped, Status: QueryTimerStatus(c, nil)}}
	if !c.repointWhenOff() {
		p.Result.Reason = "no update timer reads a config.toml that allows updates"
		return c.withLegacyStopWhenOff(r, p, false), nil
	}
	if c.Unpinnable != "" {
		p.Result.Reason = c.Unpinnable
		return c.withLegacyStopWhenOff(r, p, false), nil
	}
	if c.GOOS == "linux" {
		if reason := systemdUserBusUnavailable(r); reason != "" {
			p.Result.Reason = reason
			return p, nil
		}
	} else if out, err := r.Run("launchctl", "print", launchctlDomain(c.UID)); err != nil {
		p.Result.Reason = "launchd gui domain unavailable: " + firstLine(out)
		return p, nil
	}
	st := QueryTimerStatus(c, r)
	p.Result.Status = st
	if c.GOOS == "darwin" && st.Active && c.InTimer {
		p.Result.Reason = "running inside the update timer's own job; the next run outside it rewrites the timer"
		return p, nil
	}
	steps, backups := repointSteps(c, st, c.now().UTC().Format("20060102-150405"), false)
	p.Steps, p.Result.Backups, p.Result.Action = steps, backups, TimerActionRepointed
	return c.withLegacyStopWhenOff(r, p, true), nil
}

// legacyStopWhenOffReason is why the off-mode heal stopped a legacy timer.
const legacyStopWhenOffReason = "automatic updates are off in this run's config.toml"

// withLegacyStopWhenOff adds to an off-mode plan (PlanRepointWhenOff) the
// stop of a hand-made legacy agentdeck-autoupdate.timer (Linux) that is
// active and whose service reads another config.toml that does not turn
// updates off, or one that cannot be told. Only the user unit dir is
// searched (a legacy timer elsewhere is migrated by the next updates-on
// run, as before). The legacy unit cannot be
// pointed at this config.toml (its service is hand-made), so it is
// stopped (`disable --now`) and its files are kept: nothing is installed,
// enabled or moved. busChecked says the caller already asked whether a
// systemd user manager is there.
func (c TimerConfig) withLegacyStopWhenOff(r Runner, p TimerEnsurePlan, busChecked bool) TimerEnsurePlan {
	// Only a legacy timer in the user unit dir is looked for: while
	// updates are off, a host without one gets no init-system call at all.
	legacyTimer := filepath.Join(c.SystemdUserDir, LegacySystemdTimerTimer)
	if c.GOOS != "linux" || r == nil || !fileExists(legacyTimer) {
		return p
	}
	if !busChecked && systemdUserBusUnavailable(r) != "" {
		return p
	}
	if data, err := os.ReadFile(filepath.Join(c.SystemdUserDir, LegacySystemdTimerService)); err == nil {
		if v, ok := systemdUnitConfigHome(c.SystemdUserDir, LegacySystemdTimerService, string(data)); ok {
			carried := timerConfigHome(v)
			if sameConfigHome(carried, timerConfigHome(c.ConfigHome)) || (c.ConfigOff != nil && c.ConfigOff(carried)) {
				return p
			}
		}
	}
	if active, _ := systemdUnitActive(r, LegacySystemdTimerTimer); !active {
		return p
	}
	p.Steps = append(p.Steps, Step{Desc: "stop legacy timer", Argv: []string{"systemctl", "--user", "disable", "--now", LegacySystemdTimerTimer}})
	if p.Result.Action == TimerActionSkipped {
		p.Result.Action, p.Result.Reason = TimerActionStopped, legacyStopWhenOffReason
	} else {
		p.Result.Note = "stopped legacy timer " + LegacySystemdTimerTimer + ": " + legacyStopWhenOffReason
	}
	return p
}

// repointSteps rewrites the installed systemd service (the timer unit and
// its schedule stay as they are) or launchd plist (its minute kept by the
// caller) for c, moving the old file to a timestamped backup first, and
// reloads what was loaded. load also loads (enables) a timer that is not.
func repointSteps(c TimerConfig, st TimerStatus, stamp string, load bool) ([]Step, []string) {
	if c.GOOS == "darwin" {
		backup := uniqueBackupPath(c.PlistPath() + legacyBackupSuffix + stamp)
		steps := []Step{
			{Desc: "back up launchd plist", MovePath: c.PlistPath(), MoveTo: backup},
			{Desc: "write launchd plist", WritePath: c.PlistPath(), Content: c.LaunchdPlist(), Mode: 0o644},
		}
		target := launchctlTarget(c.UID, AutoupdateLabel)
		if st.Active {
			steps = append(steps, Step{Desc: "unload previous timer", Argv: []string{"launchctl", "bootout", target}, Tolerate: launchctlNotLoaded})
		}
		if st.Active || load {
			steps = append(steps,
				Step{Desc: "load timer", Argv: []string{"launchctl", "bootstrap", launchctlDomain(c.UID), c.PlistPath()}},
				Step{Desc: "verify timer", Argv: []string{"launchctl", "print", target}})
		}
		return steps, []string{backup}
	}
	// A drop-in that sets XDG_CONFIG_HOME (or resets the environment, or
	// cannot be read) would override the rewritten service: it is moved
	// to a backup too (the backup's name no longer ends in .conf).
	var steps []Step
	var backups []string
	for _, d := range systemdConfigHomeDropIns(c.SystemdUserDir, SystemdTimerService) {
		to := uniqueBackupPath(d + legacyBackupSuffix + stamp)
		steps = append(steps, Step{Desc: "back up systemd drop-in", MovePath: d, MoveTo: to})
		backups = append(backups, to)
	}
	backup := uniqueBackupPath(c.ServicePath() + legacyBackupSuffix + stamp)
	steps = append(steps,
		Step{Desc: "back up systemd service", MovePath: c.ServicePath(), MoveTo: backup},
		Step{Desc: "write systemd service", WritePath: c.ServicePath(), Content: c.SystemdService(), Mode: 0o644},
	)
	backups = append(backups, backup)
	if load && !st.Active {
		steps = append(steps, systemdEnableSteps()...)
	} else {
		steps = append(steps, Step{Desc: "reload systemd", Argv: []string{"systemctl", "--user", "daemon-reload"}})
	}
	return steps, backups
}
