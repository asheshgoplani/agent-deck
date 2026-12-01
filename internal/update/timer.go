package update

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/unitenv"
)

// Names of the scheduled-update units on each platform.
const (
	LaunchdTimerPlistName = AutoupdateLabel + ".plist"
	SystemdTimerUnitBase  = "agent-deck-autoupdate"
	SystemdTimerService   = SystemdTimerUnitBase + ".service"
	SystemdTimerTimer     = SystemdTimerUnitBase + ".timer"
	// LegacySystemdTimerBase is the hand-made unit pair some hosts carry
	// from before --install-timer existed (no hyphen between agent and
	// deck, #2472). It is recognised, reported and migrated, never written.
	LegacySystemdTimerBase    = "agentdeck-autoupdate"
	LegacySystemdTimerService = LegacySystemdTimerBase + ".service"
	LegacySystemdTimerTimer   = LegacySystemdTimerBase + ".timer"
	// TimerLogFileName is the file the timer's stdout/stderr go to under the
	// agent-deck log dir (launchd only; systemd keeps it in the journal).
	TimerLogFileName = "auto-update.log"
	// TimerHour is the local hour the daily run is scheduled at.
	TimerHour = 7
	// TriggerEnv is the environment variable the timer sets so the run logs
	// itself as timer-triggered even when the flag is missing.
	TriggerEnv = "AGENTDECK_UPDATE_TRIGGER"
	// ConfigHomeEnv is carried into the timer's environment when this run
	// uses a custom one, so the timer reads the same config.toml.
	ConfigHomeEnv = unitenv.ConfigHomeEnv
)

// Timer kinds as TimerStatus.Kind reports them.
const (
	TimerKindLaunchd       = "launchd"
	TimerKindSystemd       = "systemd"
	TimerKindSystemdLegacy = "systemd-legacy"
	TimerKindNone          = "none"
	// TimerKindUnknown is what a controller reports for a remote whose
	// binary cannot say (too old for `update --timer-status --json`, or
	// unreachable).
	TimerKindUnknown = "unknown"
)

// TimerConfig is everything the timer plans depend on. DefaultTimerConfig
// resolves it from the host; tests build it by hand.
type TimerConfig struct {
	GOOS string
	// Exe is the absolute path of the agent-deck binary the timer runs.
	Exe  string
	UID  int
	Home string
	// LogDir receives auto-update.log (launchd).
	LogDir string
	// LaunchAgentsDir is ~/Library/LaunchAgents unless overridden.
	LaunchAgentsDir string
	// SystemdUserDir is ~/.config/systemd/user unless overridden.
	SystemdUserDir string
	// Minute is the launchd StartCalendarInterval minute (0-59), drawn at
	// random at install time. launchd has no RandomizedDelaySec, so spreading
	// installs across the hour is the closest equivalent.
	Minute int
	// Unpinnable is why Exe is not a stable install path (a dev build
	// under a temp or repo dir), empty when it is. The automatic install
	// and heal never pin such a binary into a timer; the explicit
	// --install-timer still may.
	Unpinnable string
	// ConfigHome is the XDG_CONFIG_HOME the timer's run must see so it
	// reads the same config.toml (and its [updates] check_enabled) as this
	// run. Empty when unset or relative (agentpaths ignores a relative
	// one): the units then carry nothing and stay as they always were.
	ConfigHome string
	// InTimer reports that this run is the timer's own job (TriggerEnv is
	// "timer"). The automatic heal never boots that launchd job out from
	// under itself.
	InTimer bool
	// LaunchdJob is the label of the launchd job this process runs in
	// (XPC_SERVICE_NAME), "" outside one. The off-mode service heal never
	// rewrites or reloads that job's own plist.
	LaunchdJob string
	// ConfigOff reports whether the config.toml a timer run carrying the
	// given XDG_CONFIG_HOME ("" for none) reads turns automatic updates
	// off (session.TimerConfigUpdatesOff). The automatic heal never points
	// the timer away from such a config.toml; nil means it cannot be told,
	// and then the heal with updates on never re-points an installed timer.
	ConfigOff func(configHome string) bool
	// Now stamps legacy-unit backups; nil means time.Now.
	Now func() time.Time
}

func (c TimerConfig) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// DefaultTimerConfig resolves the timer configuration for this host.
func DefaultTimerConfig() (TimerConfig, error) {
	raw, err := os.Executable()
	if err != nil {
		return TimerConfig{}, fmt.Errorf("resolve executable: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return TimerConfig{}, fmt.Errorf("resolve home: %w", err)
	}
	exe := raw
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		exe = resolved
	}
	unpinnable := ""
	if stable := StableExecutablePath(raw, TimerInstallDirs(home)); stable != "" {
		exe = stable
	} else {
		unpinnable = "unpinnable dev build: " + exe + " is not in an install directory"
	}
	logDir, err := agentpaths.EffectiveDataPath("logs", "logs")
	if err != nil {
		return TimerConfig{}, fmt.Errorf("resolve log dir: %w", err)
	}
	return TimerConfig{
		GOOS:            runtime.GOOS,
		Exe:             exe,
		UID:             os.Getuid(),
		Home:            home,
		LogDir:          logDir,
		LaunchAgentsDir: filepath.Join(home, "Library", "LaunchAgents"),
		SystemdUserDir:  filepath.Join(home, ".config", "systemd", "user"),
		Minute:          rand.Intn(60), // #nosec G404 -- schedule jitter, not security
		Unpinnable:      unpinnable,
		ConfigHome:      timerConfigHome(os.Getenv(ConfigHomeEnv)),
		InTimer:         os.Getenv(TriggerEnv) == "timer",
		LaunchdJob:      os.Getenv("XPC_SERVICE_NAME"),
	}, nil
}

// timerConfigHome is the XDG_CONFIG_HOME value a timer carries: the
// trimmed value when absolute, "" otherwise (the rule agentpaths applies,
// so the timer resolves the same config dir as this run).
func timerConfigHome(v string) string {
	return unitenv.Normalize(v)
}

// configHomeErr refuses a ConfigHome no unit file can carry as one value
// (see unitenv.Check).
func (c TimerConfig) configHomeErr() error {
	return unitenv.Check(ConfigHomeEnv, c.ConfigHome, "the update timer")
}

// TimerInstallDirs lists the directories a timer may pin the binary in:
// the package-manager and user-local bin directories an install lands in
// and an upgrade replaces in place (the same set the Claude hook entries
// pin from).
func TimerInstallDirs(home string) []string {
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/home/linuxbrew/.linuxbrew/bin"}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	return dirs
}

// StableExecutablePath picks the path a timer should run for the binary
// exe: exe as invoked, else the binary's name in each install directory,
// the first that sits directly in one of dirs and resolves to the same
// file as exe. A Homebrew Cellar keg is never chosen over its bin symlink,
// so the pinned path survives a package upgrade. "" means the binary is
// unpinnable (a dev build anywhere else).
func StableExecutablePath(exe string, dirs []string) string {
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return ""
	}
	real = filepath.Clean(real)
	candidates := []string{filepath.Clean(exe)}
	for _, dir := range dirs {
		candidates = append(candidates, filepath.Join(dir, filepath.Base(real)))
	}
	for _, candidate := range candidates {
		if !filepath.IsAbs(candidate) || !dirListed(filepath.Dir(candidate), dirs) {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil && filepath.Clean(resolved) == real {
			return candidate
		}
	}
	return ""
}

func dirListed(dir string, dirs []string) bool {
	for _, d := range dirs {
		if d != "" && filepath.Clean(d) == dir {
			return true
		}
	}
	return false
}

// PlistPath is where the launchd timer plist lives.
func (c TimerConfig) PlistPath() string {
	return filepath.Join(c.LaunchAgentsDir, LaunchdTimerPlistName)
}

// ServicePath and TimerPath are the systemd user unit files.
func (c TimerConfig) ServicePath() string {
	return filepath.Join(c.SystemdUserDir, SystemdTimerService)
}

func (c TimerConfig) TimerPath() string {
	return filepath.Join(c.SystemdUserDir, SystemdTimerTimer)
}

// timerPATH is the PATH the timer run sees: the binary's own directory first
// (so a re-exec or helper lookup finds the same install), then the usual
// system and Homebrew locations. launchd's default PATH lacks all of them.
func (c TimerConfig) timerPATH() string {
	return strings.Join([]string{
		filepath.Dir(c.Exe),
		"/usr/local/bin", "/opt/homebrew/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin",
	}, ":")
}

// LaunchdPlist renders ~/Library/LaunchAgents/com.agentdeck.autoupdate.plist.
//
// The program launchd registers is /bin/sh, not agent-deck: macOS BTM binds a
// user agent's identity to the file at its program path, and an agent whose
// program is the agent-deck binary crash-loops with EX_CONFIG after that
// binary is replaced (2026-07-30 incident). Wrapping the call in
// `sh -c 'exec "$0" ...' <exe>` keeps the identity on /bin/sh, which the
// update never touches, so the timer survives every install without being
// re-bootstrapped.
func (c TimerConfig) LaunchdPlist() []byte {
	esc := func(s string) string {
		var sb strings.Builder
		_ = xml.EscapeText(&sb, []byte(s))
		return sb.String()
	}
	logPath := filepath.Join(c.LogDir, TimerLogFileName)
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>` + AutoupdateLabel + `</string>

    <!-- Program identity stays /bin/sh so macOS BTM never ties this agent to
         the agent-deck binary that the run itself replaces. -->
    <key>ProgramArguments</key>
    <array>
        <string>/bin/sh</string>
        <string>-c</string>
        <string>exec "$0" update --unattended --trigger timer</string>
        <string>` + esc(c.Exe) + `</string>
    </array>

    <!-- Daily at 07:` + fmt.Sprintf("%02d", c.Minute) + ` local time. launchd has no RandomizedDelaySec; the
         minute is drawn at random when the timer is installed instead. -->
    <key>StartCalendarInterval</key>
    <dict>
        <key>Hour</key>
        <integer>` + fmt.Sprint(TimerHour) + `</integer>
        <key>Minute</key>
        <integer>` + fmt.Sprint(c.Minute) + `</integer>
    </dict>

    <key>RunAtLoad</key>
    <false/>

    <key>StandardOutPath</key>
    <string>` + esc(logPath) + `</string>
    <key>StandardErrorPath</key>
    <string>` + esc(logPath) + `</string>

    <key>EnvironmentVariables</key>
    <dict>
        <key>PATH</key>
        <string>` + esc(c.timerPATH()) + `</string>
        <key>HOME</key>
        <string>` + esc(c.Home) + `</string>
        <key>` + TriggerEnv + `</key>
        <string>timer</string>` + c.launchdConfigHomeEntry() + `
    </dict>
</dict>
</plist>
`)
}

// SystemdService renders the oneshot service the timer fires.
func (c TimerConfig) SystemdService() []byte {
	return []byte(`[Unit]
Description=agent-deck unattended update
After=network-online.target

[Service]
Type=oneshot
Environment=` + TriggerEnv + `=timer
` + c.systemdConfigHomeLine() + `ExecStart=` + systemdQuote(c.Exe) + ` update --unattended --trigger timer
`)
}

// SystemdTimer renders the daily timer with a randomized delay.
func (c TimerConfig) SystemdTimer() []byte {
	return []byte(`[Unit]
Description=Daily agent-deck unattended update

[Timer]
OnCalendar=daily
RandomizedDelaySec=1h
Persistent=true

[Install]
WantedBy=timers.target
`)
}

// launchdConfigHomeEntry is the plist EnvironmentVariables entry carrying
// ConfigHome, "" when there is none. The value is XML-escaped.
func (c TimerConfig) launchdConfigHomeEntry() string {
	return unitenv.LaunchdConfigHomeEntry(c.ConfigHome)
}

// systemdConfigHomeLine is the service's Environment= line carrying
// ConfigHome (with its newline), "" when there is none, quoted and escaped
// by unitenv.SystemdLine so the value can never end the line or add a
// setting.
func (c TimerConfig) systemdConfigHomeLine() string {
	return unitenv.SystemdConfigHomeLine(c.ConfigHome)
}

// ErrTimerConfigHomeUnknown is InstalledTimerConfigHome's answer for a unit
// it cannot read the value from (an EnvironmentFile=, a specifier, quoting
// it does not follow, a plist that does not parse).
var ErrTimerConfigHomeUnknown = errors.New("cannot tell which config.toml the installed update timer reads")

// InstalledTimerConfigHome returns the XDG_CONFIG_HOME the installed
// canonical timer passes to its run, "" when it passes none (or a value
// agentpaths ignores), normalised as timerConfigHome does. On Linux the
// service's <unit>.d/*.conf drop-ins in the user unit dir count, applied
// after it in file name order as systemd does; only files are read, never
// the init system. An error
// wrapping os.ErrNotExist means no canonical timer is installed.
func InstalledTimerConfigHome(c TimerConfig) (string, error) {
	switch c.GOOS {
	case "darwin":
		data, err := os.ReadFile(c.PlistPath())
		if err != nil {
			return "", err
		}
		v, ok := plistConfigHome(data)
		if !ok {
			return "", ErrTimerConfigHomeUnknown
		}
		return timerConfigHome(v), nil
	case "linux":
		if !fileExists(c.TimerPath()) {
			return "", fmt.Errorf("%s: %w", c.TimerPath(), os.ErrNotExist)
		}
		data, err := os.ReadFile(c.ServicePath())
		if err != nil {
			return "", err
		}
		v, ok := systemdUnitConfigHome(c.SystemdUserDir, SystemdTimerService, string(data))
		if !ok {
			return "", ErrTimerConfigHomeUnknown
		}
		return timerConfigHome(v), nil
	}
	return "", fmt.Errorf("update timer is not supported on %s", c.GOOS)
}

// sameConfigHome reports whether two timerConfigHome values name the same
// directory.
func sameConfigHome(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// systemdServiceConfigHome reads the XDG_CONFIG_HOME a service's
// [Service] section sets: the last Environment= assignment wins and an
// empty Environment= resets the list. ok is false when it cannot be told.
func systemdServiceConfigHome(unit string) (string, bool) {
	return systemdApplyConfigHome(unit, "")
}

// systemdUnitConfigHome reads the XDG_CONFIG_HOME the service file unit
// (its text main, in dir) passes once its <unit>.d/*.conf drop-ins in dir
// are applied in file name order. ok is false when it cannot be told.
// Type and prefix drop-in dirs (service.d, agent-deck-.service.d) and the
// system-wide unit dirs are not read.
func systemdUnitConfigHome(dir, unit, main string) (string, bool) {
	value, ok := systemdApplyConfigHome(main, "")
	if !ok {
		return "", false
	}
	for _, p := range systemdDropIns(dir, unit) {
		data, err := os.ReadFile(p)
		if err != nil {
			return "", false
		}
		if value, ok = systemdApplyConfigHome(string(data), value); !ok {
			return "", false
		}
	}
	return value, true
}

// systemdDropIns lists dir/<unit>.d/*.conf in the order systemd applies
// them (file name order).
func systemdDropIns(dir, unit string) []string {
	d := filepath.Join(dir, unit+".d")
	entries, err := os.ReadDir(d)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries { // os.ReadDir sorts by file name
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		out = append(out, filepath.Join(d, e.Name()))
	}
	return out
}

// systemdConfigHomeDropIns lists the drop-ins of unit in dir that change
// the XDG_CONFIG_HOME its service passes (set it, reset the environment)
// or make it impossible to tell: the ones a rewrite of the service moves
// to a backup so the rewrite takes effect.
func systemdConfigHomeDropIns(dir, unit string) []string {
	const untouched = "\x00untouched"
	var out []string
	for _, p := range systemdDropIns(dir, unit) {
		data, err := os.ReadFile(p)
		if err != nil {
			out = append(out, p)
			continue
		}
		if v, ok := systemdApplyConfigHome(string(data), untouched); !ok || v != untouched {
			out = append(out, p)
		}
	}
	return out
}

// systemdApplyConfigHome applies one unit file or drop-in to value, the
// XDG_CONFIG_HOME set so far, as systemdServiceConfigHome describes.
func systemdApplyConfigHome(unit, value string) (string, bool) {
	inService := false
	for _, raw := range strings.Split(unit, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
			continue
		case strings.HasPrefix(line, "["):
			inService = line == "[Service]"
			continue
		case strings.HasSuffix(line, "\\"):
			return "", false // a continued line
		case !inService:
			continue
		}
		key, rest, _ := strings.Cut(line, "=")
		switch strings.TrimSpace(key) {
		case "EnvironmentFile", "PassEnvironment":
			return "", false
		case "UnsetEnvironment":
			if strings.Contains(rest, ConfigHomeEnv) {
				return "", false
			}
		case "Environment":
			words, ok := systemdWords(strings.TrimSpace(rest))
			if !ok {
				return "", false
			}
			if len(words) == 0 {
				value = ""
			}
			for _, w := range words {
				if v, found := strings.CutPrefix(w, ConfigHomeEnv+"="); found {
					value = v
				}
			}
		}
	}
	return value, true
}

// systemdWords splits an Environment= value the way systemd does: words
// separated by blanks, single or double quotes, C escapes, then "%%" as
// "%". ok is false for quoting it does not follow or any other specifier.
func systemdWords(s string) ([]string, bool) {
	var words []string
	var b strings.Builder
	inWord := false
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case quote != 0 && ch == quote:
			quote = 0
		case quote == 0 && (ch == '"' || ch == '\''):
			quote, inWord = ch, true
		case quote == 0 && (ch == ' ' || ch == '\t'):
			if inWord {
				words = append(words, b.String())
				b.Reset()
				inWord = false
			}
		case ch == '\\':
			if i+1 >= len(s) {
				return nil, false
			}
			i++
			switch s[i] {
			case '\\', '"', '\'', ' ':
				b.WriteByte(s[i])
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'x':
				if i+2 >= len(s) {
					return nil, false
				}
				n, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
				if err != nil {
					return nil, false
				}
				b.WriteByte(byte(n))
				i += 2
			default:
				return nil, false
			}
			inWord = true
		default:
			b.WriteByte(ch)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inWord {
		words = append(words, b.String())
	}
	for i, w := range words {
		var out strings.Builder
		for j := 0; j < len(w); j++ {
			if w[j] != '%' {
				out.WriteByte(w[j])
				continue
			}
			if j+1 >= len(w) || w[j+1] != '%' {
				return nil, false
			}
			out.WriteByte('%')
			j++
		}
		words[i] = out.String()
	}
	return words, true
}

// systemdQuote quotes a path for an ExecStart line.
func systemdQuote(p string) string {
	if strings.ContainsAny(p, " \t\"'\\") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `"`
	}
	return p
}

// InstallTimerPlan returns the steps that install (or replace) the timer.
func InstallTimerPlan(c TimerConfig) (Plan, error) {
	if err := c.configHomeErr(); err != nil {
		return Plan{}, err
	}
	switch c.GOOS {
	case "darwin":
		target := launchctlTarget(c.UID, AutoupdateLabel)
		return Plan{Steps: []Step{
			{Desc: "write launchd plist", WritePath: c.PlistPath(), Content: c.LaunchdPlist(), Mode: 0o644},
			{Desc: "unload previous timer", Argv: []string{"launchctl", "bootout", target}, Tolerate: launchctlNotLoaded},
			{Desc: "load timer", Argv: []string{"launchctl", "bootstrap", launchctlDomain(c.UID), c.PlistPath()}},
			{Desc: "verify timer", Argv: []string{"launchctl", "print", target}},
		}}, nil
	case "linux":
		return Plan{Steps: systemdInstallSteps(c)}, nil
	}
	return Plan{}, fmt.Errorf("update timer is not supported on %s", c.GOOS)
}

// systemdInstallSteps writes, enables and verifies the canonical unit pair.
func systemdInstallSteps(c TimerConfig) []Step {
	return append([]Step{
		{Desc: "write systemd service", WritePath: c.ServicePath(), Content: c.SystemdService(), Mode: 0o644},
		{Desc: "write systemd timer", WritePath: c.TimerPath(), Content: c.SystemdTimer(), Mode: 0o644},
	}, systemdEnableSteps()...)
}

// systemdEnableSteps reloads, enables and verifies the canonical timer.
func systemdEnableSteps() []Step {
	return []Step{
		{Desc: "reload systemd", Argv: []string{"systemctl", "--user", "daemon-reload"}},
		{Desc: "enable timer", Argv: []string{"systemctl", "--user", "enable", "--now", SystemdTimerTimer}},
		{Desc: "verify timer", Argv: []string{"systemctl", "--user", "is-active", SystemdTimerTimer}},
	}
}

// UninstallTimerPlan returns the steps that remove the timer. An empty plan
// means nothing is installed.
func UninstallTimerPlan(c TimerConfig) (Plan, error) {
	switch c.GOOS {
	case "darwin":
		if !fileExists(c.PlistPath()) {
			return Plan{}, nil
		}
		return Plan{Steps: []Step{
			{Desc: "unload timer", Argv: []string{"launchctl", "bootout", launchctlTarget(c.UID, AutoupdateLabel)}, Tolerate: launchctlNotLoaded},
			{Desc: "remove launchd plist", RemovePath: c.PlistPath()},
		}}, nil
	case "linux":
		if !fileExists(c.ServicePath()) && !fileExists(c.TimerPath()) {
			return Plan{}, nil
		}
		return Plan{Steps: []Step{
			{Desc: "disable timer", Argv: []string{"systemctl", "--user", "disable", "--now", SystemdTimerTimer}, Tolerate: func(string, error) bool { return true }},
			{Desc: "remove systemd timer", RemovePath: c.TimerPath()},
			{Desc: "remove systemd service", RemovePath: c.ServicePath()},
			{Desc: "reload systemd", Argv: []string{"systemctl", "--user", "daemon-reload"}},
		}}, nil
	}
	return Plan{}, fmt.Errorf("update timer is not supported on %s", c.GOOS)
}

// TimerStatus describes whether the scheduled update is installed.
type TimerStatus struct {
	Installed bool `json:"installed"`
	// Kind is launchd | systemd | systemd-legacy | none (and unknown for a
	// remote that cannot say, see TimerKindUnknown).
	Kind string `json:"kind"`
	Path string `json:"path,omitempty"`
	// Active reports whether the init system currently has the unit loaded
	// (launchctl print / systemctl is-active). Only queried when a Runner is
	// given and the unit file exists.
	Active bool `json:"active"`
	// Detail is the schedule line for humans (e.g. "daily at 07:23").
	Detail string `json:"detail,omitempty"`
	// LegacyUnit names a hand-made agentdeck-autoupdate.timer found on the
	// host (#2472), LegacyPath its unit file. Set for kind systemd-legacy
	// and also next to a canonical timer, so the migration knows to retire
	// it. A lone hand-made agentdeck-autoupdate.service (no legacy timer)
	// is named the same way, with any kind.
	LegacyUnit string `json:"legacy_unit,omitempty"`
	LegacyPath string `json:"legacy_path,omitempty"`
	// LastRun and NextRun are the timer's last trigger and next elapse
	// (systemd only; RFC 3339 UTC when systemctl's answer parses, its raw
	// text otherwise).
	LastRun string `json:"last_run,omitempty"`
	NextRun string `json:"next_run,omitempty"`
	// Note says why the state could not be read fully (no systemd user
	// session, a remote too old to report), empty when it was.
	Note string `json:"note,omitempty"`
}

// QueryTimerStatus reports the timer's install state. r may be nil to skip
// the init-system queries (then a legacy unit is only found in the user
// unit dir).
func QueryTimerStatus(c TimerConfig, r Runner) TimerStatus {
	switch c.GOOS {
	case "darwin":
		st := TimerStatus{Kind: TimerKindLaunchd, Path: c.PlistPath()}
		if !fileExists(st.Path) {
			st.Kind = TimerKindNone
			return st
		}
		st.Installed = true
		if data, err := os.ReadFile(st.Path); err == nil {
			st.Detail = launchdScheduleDetail(data)
		}
		if r != nil {
			_, err := r.Run("launchctl", "print", launchctlTarget(c.UID, AutoupdateLabel))
			st.Active = err == nil
		}
		return st
	case "linux":
		legacyPath, legacyUnit := findLegacySystemdTimer(c, r)
		// A hand-made service whose timer is already gone runs nothing,
		// but it is named so the migration backs it up too.
		var orphanService string
		if legacyPath == "" {
			if p := filepath.Join(c.SystemdUserDir, LegacySystemdTimerService); fileExists(p) {
				orphanService = p
			}
		}
		if !fileExists(c.TimerPath()) {
			if legacyPath == "" {
				st := TimerStatus{Kind: TimerKindNone, Path: c.TimerPath()}
				if orphanService != "" {
					st.LegacyUnit, st.LegacyPath = LegacySystemdTimerService, orphanService
				}
				return st
			}
			// A working hand-made timer is a timer: never "not installed"
			// (#2472). It is reported under its own kind so the owner and
			// the heal both know it wants migrating.
			st := TimerStatus{Kind: TimerKindSystemdLegacy, Installed: true, Path: legacyPath, LegacyUnit: LegacySystemdTimerTimer, LegacyPath: legacyPath}
			st.Detail = legacyScheduleDetail(legacyUnit)
			if r != nil {
				st.Active, st.Note = systemdUnitActive(r, LegacySystemdTimerTimer)
				st.LastRun, st.NextRun = systemdTimerTimes(r, LegacySystemdTimerTimer)
			}
			return st
		}
		st := TimerStatus{Kind: TimerKindSystemd, Path: c.TimerPath(), Installed: true, Detail: "daily, randomized delay up to 1h"}
		switch {
		case legacyPath != "":
			st.LegacyUnit, st.LegacyPath = LegacySystemdTimerTimer, legacyPath
		case orphanService != "":
			st.LegacyUnit, st.LegacyPath = LegacySystemdTimerService, orphanService
		}
		if r != nil {
			st.Active, st.Note = systemdUnitActive(r, SystemdTimerTimer)
			st.LastRun, st.NextRun = systemdTimerTimes(r, SystemdTimerTimer)
		}
		return st
	}
	return TimerStatus{Kind: TimerKindNone}
}

// launchdScheduleDetail pulls Hour/Minute out of an installed plist so the
// status line can say when the run happens.
func launchdScheduleDetail(data []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(data))
	root, err := plistRootDict(dec)
	if err != nil {
		return ""
	}
	cal, ok := root["StartCalendarInterval"].(map[string]any)
	if !ok {
		return ""
	}
	hour, _ := cal["Hour"].(int64)
	minute, _ := cal["Minute"].(int64)
	return fmt.Sprintf("daily at %02d:%02d local time", hour, minute)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
