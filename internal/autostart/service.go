package autostart

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/unitenv"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// Service unit and launchd identifiers.
const (
	SystemdServiceName = "agent-deck-autostart.service"
	LaunchdLabel       = "com.agentdeck.autostart"
	LaunchdPlistName   = LaunchdLabel + ".plist"
	LogFileName        = "autostart.log"
)

// Service kinds reported by ServiceStatus.Kind.
const (
	ServiceKindSystemd = "systemd"
	ServiceKindLaunchd = "launchd"
	ServiceKindNone    = "none"
)

// Runner executes an external command and returns combined output. Production
// uses ExecRunner; tests inject a fake so no test ever touches systemctl,
// loginctl, or launchctl.
type Runner interface {
	Run(argv ...string) (string, error)
}

// ExecRunner runs commands via os/exec.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(argv ...string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("empty command")
	}
	// #nosec G204 -- argv comes from fixed service management plans (systemctl,
	// loginctl, launchctl with generated unit paths), never raw shell input.
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	return string(out), err
}

// Step is one atomic operation in a service install or uninstall Plan.
type Step struct {
	Desc       string
	WritePath  string
	Content    []byte
	Mode       os.FileMode
	RemovePath string
	Argv       []string
	Tolerate   func(out string, err error) bool
}

// Plan is a pure-data ordered list of service installation/removal steps so
// --dry-run can print them and tests can verify them without executing.
type Plan struct {
	Steps []Step
}

// Describe renders the plan for --dry-run output.
func (p Plan) Describe() string {
	var b strings.Builder
	for i, s := range p.Steps {
		switch {
		case s.WritePath != "":
			fmt.Fprintf(&b, "[%d] write %s (mode %04o):\n", i+1, s.WritePath, s.Mode)
			for _, line := range strings.Split(strings.TrimRight(string(s.Content), "\n"), "\n") {
				b.WriteString("    " + line + "\n")
			}
		case s.RemovePath != "":
			fmt.Fprintf(&b, "[%d] remove %s\n", i+1, s.RemovePath)
		default:
			fmt.Fprintf(&b, "[%d] run   %s\n", i+1, update.ShellQuote(s.Argv))
		}
	}
	return b.String()
}

// Execute runs each step in order, stopping at the first non-tolerated error.
func (p Plan) Execute(r Runner, log *slog.Logger) error {
	if log == nil {
		log = autostartLog
	}
	for _, s := range p.Steps {
		switch {
		case s.WritePath != "":
			if err := writeFileAtomic(s.WritePath, s.Content, s.Mode); err != nil {
				return fmt.Errorf("%s: write %s: %w", s.Desc, s.WritePath, err)
			}
			log.Info("autostart_plan_write", slog.String("path", s.WritePath), slog.Int("bytes", len(s.Content)))
		case s.RemovePath != "":
			if err := os.Remove(s.RemovePath); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("%s: remove %s: %w", s.Desc, s.RemovePath, err)
			}
			log.Info("autostart_plan_remove", slog.String("path", s.RemovePath))
		default:
			out, err := r.Run(s.Argv...)
			if err != nil && s.Tolerate != nil && s.Tolerate(out, err) {
				log.Info("autostart_plan_run_tolerated",
					slog.String("cmd", update.ShellQuote(s.Argv)),
					slog.String("out", strings.TrimSpace(out)),
				)
				continue
			}
			if err != nil {
				return fmt.Errorf("%s: %s failed: %w (%s)", s.Desc, update.ShellQuote(s.Argv), err, strings.TrimSpace(out))
			}
			log.Info("autostart_plan_run", slog.String("cmd", update.ShellQuote(s.Argv)))
		}
	}
	return nil
}

// ServiceConfig captures all host paths and environment values needed to render
// and manage the per-user autostart service.
type ServiceConfig struct {
	GOOS            string
	Exe             string
	UID             int
	Username        string
	Home            string
	Path            string
	Term            string
	LogDir          string
	LaunchAgentsDir string
	SystemdUserDir  string
	ConfigHome      string
	DataHome        string
	CacheHome       string
	// TmuxTmpDir and ClaudeConfigDir are carried when set in the installing
	// shell so sessions started at boot land on the same tmux server and read
	// the same Claude config as the user's interactive shell.
	TmuxTmpDir      string
	ClaudeConfigDir string
	// Profile pins the service to one profile when non-empty; empty runs
	// --all-profiles so one per-user service covers every opted-in profile.
	Profile string
	// EnableLinger, when true on Linux, appends an explicit
	// `loginctl enable-linger <user>` step to InstallPlan (shown in --dry-run).
	// False by default so install never mutates lingering silently.
	EnableLinger bool
}

// DefaultServiceConfig resolves ServiceConfig from the current host environment.
func DefaultServiceConfig(profile string) (ServiceConfig, error) {
	raw, err := os.Executable()
	if err != nil {
		return ServiceConfig{}, fmt.Errorf("resolve executable: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ServiceConfig{}, fmt.Errorf("resolve home directory: %w", err)
	}
	exe := raw
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		exe = resolved
	}
	if stable := update.StableExecutablePath(raw, update.TimerInstallDirs(home)); stable != "" {
		exe = stable
	}
	logDir, err := agentpaths.EffectiveDataPath("logs", "logs")
	if err != nil {
		return ServiceConfig{}, fmt.Errorf("resolve log directory: %w", err)
	}
	username := ""
	if u, err := user.Current(); err == nil {
		username = u.Username
	}
	term := strings.TrimSpace(os.Getenv("TERM"))
	if term == "" {
		term = "xterm-256color"
	}
	return ServiceConfig{
		GOOS:            runtime.GOOS,
		Exe:             exe,
		UID:             os.Getuid(),
		Username:        username,
		Home:            home,
		Path:            buildServicePath(exe, os.Getenv("PATH")),
		Term:            term,
		LogDir:          logDir,
		LaunchAgentsDir: filepath.Join(home, "Library", "LaunchAgents"),
		SystemdUserDir:  filepath.Join(home, ".config", "systemd", "user"),
		ConfigHome:      unitenv.Normalize(os.Getenv(unitenv.ConfigHomeEnv)),
		DataHome:        unitenv.Normalize(os.Getenv("XDG_DATA_HOME")),
		CacheHome:       unitenv.Normalize(os.Getenv("XDG_CACHE_HOME")),
		TmuxTmpDir:      unitenv.Normalize(os.Getenv("TMUX_TMPDIR")),
		ClaudeConfigDir: sanitizeClaudeConfigDir(os.Getenv("CLAUDE_CONFIG_DIR")),
		Profile:         strings.TrimSpace(profile),
	}, nil
}

// DefaultUninstallServiceConfig resolves only the host paths needed to inspect
// and remove an existing autostart service, without failing on unrelated log
// directory or executable path resolution.
func DefaultUninstallServiceConfig() (ServiceConfig, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return ServiceConfig{}, fmt.Errorf("resolve home directory: %w", err)
	}
	return ServiceConfig{
		GOOS:            runtime.GOOS,
		UID:             os.Getuid(),
		Home:            home,
		LaunchAgentsDir: filepath.Join(home, "Library", "LaunchAgents"),
		SystemdUserDir:  filepath.Join(home, ".config", "systemd", "user"),
	}, nil
}

// IsWorkerScratchPath reports whether p points to or inside an agent-deck
// worker-scratch directory (XDG data dir, legacy ~/.agent-deck, or any
// agent-deck/.agent-deck worker-scratch tree).
func IsWorkerScratchPath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, p[2:])
		}
	}
	check := func(candidate string) bool {
		clean := filepath.Clean(candidate)
		if root, err := agentpaths.EffectiveDataPath("worker-scratch", "worker-scratch"); err == nil && root != "" {
			rootClean := filepath.Clean(root)
			if resolvedRoot, err := filepath.EvalSymlinks(rootClean); err == nil {
				rootClean = filepath.Clean(resolvedRoot)
			}
			if clean == rootClean || strings.HasPrefix(clean, rootClean+string(os.PathSeparator)) {
				return true
			}
		}
		parts := strings.Split(clean, string(os.PathSeparator))
		for i := 0; i < len(parts)-1; i++ {
			if (parts[i] == ".agent-deck" || parts[i] == "agent-deck") && parts[i+1] == "worker-scratch" {
				return true
			}
		}
		return false
	}
	if check(p) {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != p {
		return check(resolved)
	}
	return false
}

func sanitizeClaudeConfigDir(raw string) string {
	norm := unitenv.Normalize(raw)
	if norm == "" || IsWorkerScratchPath(norm) {
		return ""
	}
	return norm
}

// UnitPath returns the Linux systemd user service file path.
func (c ServiceConfig) UnitPath() string {
	return filepath.Join(c.SystemdUserDir, SystemdServiceName)
}

// SystemdWantsLinkPath returns the Linux systemd enablement symlink path under
// default.target.wants.
func (c ServiceConfig) SystemdWantsLinkPath() string {
	return filepath.Join(c.SystemdUserDir, "default.target.wants", SystemdServiceName)
}

// PlistPath returns the macOS launchd plist file path.
func (c ServiceConfig) PlistPath() string {
	return filepath.Join(c.LaunchAgentsDir, LaunchdPlistName)
}

func (c ServiceConfig) validateEnv() error {
	const what = "the autostart service"
	checks := []struct {
		name, value string
	}{
		{"PATH", c.Path},
		{"TERM", c.Term},
		{unitenv.ConfigHomeEnv, c.ConfigHome},
		{"XDG_DATA_HOME", c.DataHome},
		{"XDG_CACHE_HOME", c.CacheHome},
		{"TMUX_TMPDIR", c.TmuxTmpDir},
		{"CLAUDE_CONFIG_DIR", c.ClaudeConfigDir},
		{"profile", c.Profile},
		{"executable", c.Exe},
	}
	for _, item := range checks {
		if err := unitenv.Check(item.name, item.value, what); err != nil {
			return err
		}
	}
	if strings.TrimSpace(c.Exe) == "" {
		return errors.New("executable path is required for the autostart service")
	}
	return nil
}

func (c ServiceConfig) runArgs() []string {
	if c.Profile != "" {
		return []string{"-p", c.Profile, "autostart", "run"}
	}
	return []string{"autostart", "run", "--all-profiles"}
}

// SystemdUnit renders the Linux systemd user oneshot service for once-per-boot
// session autostart. KillMode=process ensures stopping or restarting the unit
// never kills tmux servers spawned under launch_as="direct", and no UMask is
// forced so files created by started agent sessions keep normal permissions.
func (c ServiceConfig) SystemdUnit() ([]byte, error) {
	if err := c.validateEnv(); err != nil {
		return nil, err
	}
	var envLines strings.Builder
	if c.Path != "" {
		envLines.WriteString(unitenv.SystemdLine("PATH", c.Path))
	}
	term := c.Term
	if term == "" {
		term = "xterm-256color"
	}
	envLines.WriteString(unitenv.SystemdLine("TERM", term))
	envLines.WriteString(unitenv.SystemdConfigHomeLine(c.ConfigHome))
	if c.DataHome != "" {
		envLines.WriteString(unitenv.SystemdLine("XDG_DATA_HOME", c.DataHome))
	}
	if c.CacheHome != "" {
		envLines.WriteString(unitenv.SystemdLine("XDG_CACHE_HOME", c.CacheHome))
	}
	if c.TmuxTmpDir != "" {
		envLines.WriteString(unitenv.SystemdLine("TMUX_TMPDIR", c.TmuxTmpDir))
	}
	if c.ClaudeConfigDir != "" && !IsWorkerScratchPath(c.ClaudeConfigDir) {
		envLines.WriteString(unitenv.SystemdLine("CLAUDE_CONFIG_DIR", c.ClaudeConfigDir))
	}

	execParts := make([]string, 0, 1+len(c.runArgs()))
	execParts = append(execParts, systemdQuoteExe(c.Exe))
	for _, a := range c.runArgs() {
		execParts = append(execParts, systemdQuoteArg(a))
	}

	unit := `[Unit]
Description=Agent Deck opt-in session autostart
After=default.target

[Service]
Type=oneshot
RemainAfterExit=yes
KillMode=process
` + envLines.String() + `ExecStart=` + strings.Join(execParts, " ") + `
TimeoutStopSec=100

[Install]
WantedBy=default.target
`
	return []byte(unit), nil
}

// LaunchdPlist renders ~/Library/LaunchAgents/com.agentdeck.autostart.plist.
// ProgramArguments wraps execution through /bin/sh so macOS BTM binds the
// agent identity to /bin/sh rather than the replaceable agent-deck binary.
// RunAtLoad runs once per login session and exits cleanly (no KeepAlive loop).
func (c ServiceConfig) LaunchdPlist() ([]byte, error) {
	if err := c.validateEnv(); err != nil {
		return nil, err
	}
	logPath := filepath.Join(c.LogDir, LogFileName)
	term := c.Term
	if term == "" {
		term = "xterm-256color"
	}

	var shellCmd string
	var extraArgs strings.Builder
	if c.Profile != "" {
		shellCmd = `exec "$0" -p "$1" autostart run`
		extraArgs.WriteString("\n        <string>" + unitenv.XMLText(c.Profile) + "</string>")
	} else {
		shellCmd = `exec "$0" autostart run --all-profiles`
	}

	var envEntries strings.Builder
	if c.Path != "" {
		envEntries.WriteString(unitenv.LaunchdEntry("PATH", c.Path))
	}
	if c.Home != "" {
		envEntries.WriteString(unitenv.LaunchdEntry("HOME", c.Home))
	}
	envEntries.WriteString(unitenv.LaunchdEntry("TERM", term))
	envEntries.WriteString(unitenv.LaunchdConfigHomeEntry(c.ConfigHome))
	if c.DataHome != "" {
		envEntries.WriteString(unitenv.LaunchdEntry("XDG_DATA_HOME", c.DataHome))
	}
	if c.CacheHome != "" {
		envEntries.WriteString(unitenv.LaunchdEntry("XDG_CACHE_HOME", c.CacheHome))
	}
	if c.TmuxTmpDir != "" {
		envEntries.WriteString(unitenv.LaunchdEntry("TMUX_TMPDIR", c.TmuxTmpDir))
	}
	if c.ClaudeConfigDir != "" && !IsWorkerScratchPath(c.ClaudeConfigDir) {
		envEntries.WriteString(unitenv.LaunchdEntry("CLAUDE_CONFIG_DIR", c.ClaudeConfigDir))
	}

	plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>` + LaunchdLabel + `</string>

    <!-- Program identity stays /bin/sh so macOS BTM never ties this agent to
         the agent-deck binary that self-updates replace in place. -->
    <key>ProgramArguments</key>
    <array>
        <string>/bin/sh</string>
        <string>-c</string>
        <string>` + shellCmd + `</string>
        <string>` + unitenv.XMLText(c.Exe) + `</string>` + extraArgs.String() + `
    </array>

    <key>RunAtLoad</key>
    <true/>

    <key>StandardOutPath</key>
    <string>` + unitenv.XMLText(logPath) + `</string>
    <key>StandardErrorPath</key>
    <string>` + unitenv.XMLText(logPath) + `</string>

    <key>EnvironmentVariables</key>
    <dict>` + envEntries.String() + `
    </dict>
</dict>
</plist>
`
	return []byte(plist), nil
}

// InstallPlan returns the steps that install and enable the per-user once-per-
// boot autostart service. On Linux, lingering is only modified when
// c.EnableLinger is explicitly set (so --dry-run always shows every mutation).
func InstallPlan(c ServiceConfig) (Plan, error) {
	switch c.GOOS {
	case "linux":
		unit, err := c.SystemdUnit()
		if err != nil {
			return Plan{}, err
		}
		steps := []Step{
			{Desc: "write systemd user service", WritePath: c.UnitPath(), Content: unit, Mode: 0o644},
			{Desc: "reload systemd", Argv: []string{"systemctl", "--user", "daemon-reload"}},
			{Desc: "enable autostart service", Argv: []string{"systemctl", "--user", "enable", SystemdServiceName}},
			{Desc: "verify autostart service enabled", Argv: []string{"systemctl", "--user", "is-enabled", SystemdServiceName}},
		}
		if c.EnableLinger && c.Username != "" {
			steps = append(steps, Step{
				Desc: "enable systemd user lingering",
				Argv: []string{"loginctl", "enable-linger", c.Username},
			})
		}
		return Plan{Steps: steps}, nil
	case "darwin":
		plist, err := c.LaunchdPlist()
		if err != nil {
			return Plan{}, err
		}
		domain := fmt.Sprintf("gui/%d", c.UID)
		target := fmt.Sprintf("gui/%d/%s", c.UID, LaunchdLabel)
		return Plan{Steps: []Step{
			{Desc: "write launchd plist", WritePath: c.PlistPath(), Content: plist, Mode: 0o644},
			{Desc: "unload previous launchd agent", Argv: []string{"launchctl", "bootout", target}, Tolerate: launchctlNotLoaded},
			{Desc: "load launchd agent", Argv: []string{"launchctl", "bootstrap", domain, c.PlistPath()}},
			{Desc: "verify launchd agent", Argv: []string{"launchctl", "print", target}},
		}}, nil
	default:
		return Plan{}, fmt.Errorf("autostart service is not supported on %s", c.GOOS)
	}
}

// UninstallPlan returns the steps that disable and remove the per-user
// autostart service. An empty plan means nothing is installed.
func UninstallPlan(c ServiceConfig) (Plan, error) {
	switch c.GOOS {
	case "linux":
		unitExists := fileExists(c.UnitPath())
		linkExists := pathExistsLstat(c.SystemdWantsLinkPath())
		if !unitExists && !linkExists {
			return Plan{}, nil
		}
		steps := []Step{
			{Desc: "disable autostart service", Argv: []string{"systemctl", "--user", "disable", "--now", SystemdServiceName}, Tolerate: systemdUnitAbsent},
		}
		if linkExists && !unitExists {
			steps = append(steps, Step{Desc: "remove systemd wants symlink", RemovePath: c.SystemdWantsLinkPath()})
		}
		if unitExists {
			steps = append(steps, Step{Desc: "remove systemd user service", RemovePath: c.UnitPath()})
		}
		steps = append(steps, Step{Desc: "reload systemd", Argv: []string{"systemctl", "--user", "daemon-reload"}})
		return Plan{Steps: steps}, nil
	case "darwin":
		if !fileExists(c.PlistPath()) {
			return Plan{}, nil
		}
		target := fmt.Sprintf("gui/%d/%s", c.UID, LaunchdLabel)
		return Plan{Steps: []Step{
			{Desc: "unload launchd agent", Argv: []string{"launchctl", "bootout", target}, Tolerate: launchctlNotLoaded},
			{Desc: "remove launchd plist", RemovePath: c.PlistPath()},
		}}, nil
	default:
		return Plan{}, fmt.Errorf("autostart service is not supported on %s", c.GOOS)
	}
}

// UninstallResult summarizes what ExecuteUninstall removed.
type UninstallResult struct {
	Removed bool
	Note    string
}

// ExecuteUninstall disables and removes the per-user autostart service. On
// Linux, when the systemd user manager is unreachable (for example inside a
// container without a user bus), it falls back to deleting the unit file and
// its default.target.wants symlink directly and reports that in Note.
func ExecuteUninstall(c ServiceConfig, r Runner, log *slog.Logger) (UninstallResult, error) {
	if log == nil {
		log = autostartLog
	}
	plan, err := UninstallPlan(c)
	if err != nil {
		return UninstallResult{}, err
	}
	if len(plan.Steps) == 0 {
		return UninstallResult{Removed: false}, nil
	}
	if c.GOOS != "linux" {
		if err := plan.Execute(r, log); err != nil {
			return UninstallResult{}, err
		}
		return UninstallResult{Removed: true}, nil
	}

	removeDirect := func() error {
		for _, p := range []string{c.SystemdWantsLinkPath(), c.UnitPath()} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove %s: %w", p, err)
			}
		}
		return nil
	}

	out, err := r.Run("systemctl", "--user", "disable", "--now", SystemdServiceName)
	if err != nil {
		if systemdUserBusUnavailable(out, err) {
			if rmErr := removeDirect(); rmErr != nil {
				return UninstallResult{}, rmErr
			}
			log.Info("autostart_uninstall_direct_fallback", slog.String("unit", c.UnitPath()))
			return UninstallResult{
				Removed: true,
				Note:    "systemd user manager unreachable; removed unit file and default.target.wants symlink directly",
			}, nil
		}
		if !systemdUnitAbsent(out, err) {
			return UninstallResult{}, fmt.Errorf("disable autostart service: systemctl --user disable --now %s failed: %w (%s)", SystemdServiceName, err, strings.TrimSpace(out))
		}
	}
	if err := removeDirect(); err != nil {
		return UninstallResult{}, err
	}
	out, err = r.Run("systemctl", "--user", "daemon-reload")
	if err != nil {
		if systemdUserBusUnavailable(out, err) {
			return UninstallResult{
				Removed: true,
				Note:    "systemd user manager unreachable during daemon-reload; removed unit file and default.target.wants symlink directly",
			}, nil
		}
		return UninstallResult{}, fmt.Errorf("reload systemd: systemctl --user daemon-reload failed: %w (%s)", err, strings.TrimSpace(out))
	}
	return UninstallResult{Removed: true}, nil
}

// ServiceStatus describes the current state of the per-user autostart service.
type ServiceStatus struct {
	Installed bool   `json:"installed"`
	Kind      string `json:"kind"`
	Path      string `json:"path,omitempty"`
	Enabled   bool   `json:"enabled"`
	Active    bool   `json:"active"`
	Linger    string `json:"linger,omitempty"`
	Note      string `json:"note,omitempty"`
}

// QueryServiceStatus inspects whether the autostart service is installed,
// enabled/active, and (on Linux) whether loginctl user lingering is enabled.
// r may be nil to skip querying the init system.
func QueryServiceStatus(c ServiceConfig, r Runner) ServiceStatus {
	switch c.GOOS {
	case "linux":
		st := ServiceStatus{Kind: ServiceKindSystemd, Path: c.UnitPath()}
		if !fileExists(c.UnitPath()) {
			st.Kind = ServiceKindNone
		} else {
			st.Installed = true
			if r != nil {
				enOut, enErr := r.Run("systemctl", "--user", "is-enabled", SystemdServiceName)
				if enErr == nil && strings.TrimSpace(enOut) == "enabled" {
					st.Enabled = true
				}
				actOut, actErr := r.Run("systemctl", "--user", "is-active", SystemdServiceName)
				if actErr == nil && strings.TrimSpace(actOut) == "active" {
					st.Active = true
				} else if enErr != nil && actErr != nil && strings.TrimSpace(enOut) == "" && strings.TrimSpace(actOut) == "" {
					st.Note = "systemd user session unavailable"
				}
			}
		}
		if r != nil && c.Username != "" {
			st.Linger = QueryLinger(r, c.Username)
		}
		return st
	case "darwin":
		st := ServiceStatus{Kind: ServiceKindLaunchd, Path: c.PlistPath()}
		if !fileExists(c.PlistPath()) {
			st.Kind = ServiceKindNone
			return st
		}
		st.Installed = true
		if r != nil {
			target := fmt.Sprintf("gui/%d/%s", c.UID, LaunchdLabel)
			_, err := r.Run("launchctl", "print", target)
			st.Enabled = err == nil
			st.Active = err == nil
		}
		return st
	default:
		return ServiceStatus{Kind: ServiceKindNone, Note: fmt.Sprintf("autostart service is not supported on %s", c.GOOS)}
	}
}

// QueryLinger reports whether systemd user lingering is enabled ("yes", "no",
// or "" if loginctl is unavailable). It never mutates system state.
func QueryLinger(r Runner, username string) string {
	if r == nil || username == "" {
		return ""
	}
	out, err := r.Run("loginctl", "show-user", username, "-p", "Linger", "--value")
	if err != nil {
		return ""
	}
	val := strings.TrimSpace(out)
	if val == "yes" || val == "no" {
		return val
	}
	return ""
}

func systemdUserBusUnavailable(out string, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	low := strings.ToLower(out + " " + err.Error())
	return strings.Contains(low, "connect to bus") ||
		strings.Contains(low, "scope bus") ||
		strings.Contains(low, "system has not been booted with systemd") ||
		strings.Contains(low, "can't operate")
}

func systemdUnitAbsent(out string, err error) bool {
	if err == nil {
		return true
	}
	if systemdUserBusUnavailable(out, err) {
		return false
	}
	low := strings.ToLower(out)
	return strings.Contains(low, "not loaded") ||
		strings.Contains(low, "could not be found") ||
		(strings.Contains(low, "unit") && strings.Contains(low, "does not exist")) ||
		(strings.Contains(low, "unit") && strings.Contains(low, "not found"))
}

func launchctlNotLoaded(out string, err error) bool {
	if err == nil {
		return true
	}
	low := strings.ToLower(out + " " + err.Error())
	return strings.Contains(low, "could not find service") ||
		strings.Contains(low, "no such process") ||
		strings.Contains(low, "exit status 3") ||
		strings.Contains(low, "exit status 5")
}

func buildServicePath(exe, currentPath string) string {
	seen := make(map[string]struct{})
	var parts []string
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || !filepath.IsAbs(dir) {
			return
		}
		clean := filepath.Clean(dir)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		parts = append(parts, clean)
	}
	if exe != "" {
		add(filepath.Dir(exe))
	}
	for _, p := range filepath.SplitList(currentPath) {
		add(p)
	}
	for _, fallback := range []string{"/usr/local/bin", "/opt/homebrew/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		add(fallback)
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

// systemdQuoteExe escapes the executable path (argv[0]) of an ExecStart= line.
// systemd expands `%` specifiers on the path before resolving it, but does NOT
// perform `$` environment substitution on the executable path itself, so `$`
// must stay literal while `%` is doubled.
func systemdQuoteExe(p string) string {
	escaped := strings.ReplaceAll(p, `%`, `%%`)
	if strings.ContainsAny(p, " \t\"'\\") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(escaped) + `"`
	}
	return escaped
}

// systemdQuoteArg escapes a non-executable argument (argv[1:]) on an ExecStart=
// line: `%` is doubled to prevent specifier expansion, `$` is doubled to
// prevent environment-variable substitution, and arguments containing spaces or
// quotes are double-quoted with `\` and `"` escaped.
func systemdQuoteArg(p string) string {
	escaped := strings.NewReplacer(`%`, `%%`, `$`, `$$`).Replace(p)
	if strings.ContainsAny(p, " \t\"'\\") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(escaped) + `"`
	}
	return escaped
}

func writeFileAtomic(path string, content []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err = tmp.Write(content); err == nil {
		err = tmp.Chmod(mode)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmpPath, path)
	}
	if err != nil {
		_ = os.Remove(tmpPath)
	}
	return err
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func pathExistsLstat(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
