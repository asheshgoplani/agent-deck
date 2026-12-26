package autostart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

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

	unitMarker  = "# Managed by agent-deck autostart\n"
	plistMarker = `<?xml version="1.0" encoding="UTF-8"?>` + "\n<!-- Managed by agent-deck autostart -->\n"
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
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// #nosec G204 -- argv comes from fixed service management plans.
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("%s timed out: %w", argv[0], ctx.Err())
	}
	return string(out), err
}

// Step is one atomic operation in a service install or uninstall Plan.
type Step struct {
	Desc       string
	MkdirPath  string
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
	Steps   []Step
	service ServiceConfig
}

// Describe renders the plan for --dry-run output.
func (p Plan) Describe() string {
	var b strings.Builder
	for i, s := range p.Steps {
		switch {
		case s.MkdirPath != "":
			fmt.Fprintf(&b, "[%d] create directory %s\n", i+1, s.MkdirPath)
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
func (p Plan) Execute(r Runner, log *slog.Logger) (resultErr error) {
	if log == nil {
		log = autostartLog
	}
	filesOnly := false
	for _, s := range p.Steps {
		// A plan may have been constructed before another installer or the
		// user changed a file. Check again before each operation.
		if err := p.service.checkPaths(); err != nil {
			return err
		}
		switch {
		case s.MkdirPath != "":
			if err := os.MkdirAll(s.MkdirPath, 0o700); err != nil {
				return fmt.Errorf("%s: %w", s.Desc, err)
			}
		case s.WritePath != "":
			var previous []byte
			var hadLink bool
			if p.service.GOOS == "linux" {
				var err error
				previous, err = os.ReadFile(s.WritePath)
				if err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("read previous unit: %w", err)
				}
				hadLink = pathExistsLstat(p.service.SystemdWantsLinkPath())
			}
			if err := writeFileAtomic(s.WritePath, s.Content, s.Mode); err != nil {
				return fmt.Errorf("%s: write %s: %w", s.Desc, s.WritePath, err)
			}
			if p.service.GOOS == "linux" {
				defer func() {
					if resultErr != nil {
						resultErr = errors.Join(resultErr, p.service.rollbackUnit(r, s.Content, previous, hadLink))
					}
				}()
			}
			log.Info("autostart_plan_write", slog.String("path", s.WritePath), slog.Int("bytes", len(s.Content)))
		case s.RemovePath != "":
			if err := os.Remove(s.RemovePath); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("%s: remove %s: %w", s.Desc, s.RemovePath, err)
			}
			log.Info("autostart_plan_remove", slog.String("path", s.RemovePath))
		default:
			if len(s.Argv) >= 3 && s.Argv[0] == "systemctl" {
				if filesOnly {
					continue
				}
				if s.Argv[2] == "disable" || s.Argv[2] == "stop" {
					out, err := r.Run("systemctl", "--user", "show", "-p", "FragmentPath", SystemdServiceName)
					fragment := strings.TrimSuffix(out, "\n")
					empty := fragment == "" || fragment == "FragmentPath="
					if err != nil {
						if (s.Tolerate != nil && s.Tolerate(out, err)) ||
							(empty && commandExitCode(err, 4) && !servicePermissionDenied(out, err)) {
							filesOnly = true
							continue
						}
						return fmt.Errorf("verify systemd FragmentPath: %w (%s)", err, strings.TrimSpace(out))
					}
					if empty {
						filesOnly = true
						continue
					}
					path, ok := strings.CutPrefix(fragment, "FragmentPath=")
					if !ok || !filepath.IsAbs(path) || resolvedServicePath(path) != resolvedServicePath(p.service.UnitPath()) {
						return fmt.Errorf("refusing to modify foreign systemd unit: %q", fragment)
					}
					// The manager query may have raced a replacement on disk.
					if err := p.service.checkPaths(); err != nil {
						return err
					}
					if !fileExists(p.service.UnitPath()) {
						return fmt.Errorf("managed systemd unit disappeared: %s", p.service.UnitPath())
					}
				}
			}
			out, err := r.Run(s.Argv...)
			if err != nil && len(s.Argv) == 3 && s.Argv[0] == "launchctl" && s.Argv[1] == "bootout" && commandExitCode(err, 5) {
				// Exit 5 can also mean an I/O failure. Confirm absence before
				// removing the plist.
				checkOut, checkErr := r.Run("launchctl", "print", s.Argv[2])
				if checkErr != nil && launchctlNotLoaded(checkOut, checkErr) {
					continue
				}
				return fmt.Errorf("%s: could not confirm agent removal: %w (%s)", s.Desc, err, strings.TrimSpace(out))
			}
			if err != nil && s.Tolerate != nil && s.Tolerate(out, err) {
				log.Info("autostart_plan_run_tolerated",
					slog.String("cmd", update.ShellQuote(s.Argv)),
					slog.String("out", strings.TrimSpace(out)),
				)
				continue
			}
			if err != nil {
				if s.Argv[0] == "systemctl" && systemdUserBusUnavailable(out, err) {
					return fmt.Errorf("%s: systemd user manager unavailable: %w (%s)", s.Desc, err, strings.TrimSpace(out))
				}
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
	cfg, err := DefaultUninstallServiceConfig()
	if err != nil {
		return ServiceConfig{}, err
	}
	raw, err := os.Executable()
	if err != nil {
		return ServiceConfig{}, fmt.Errorf("resolve executable: %w", err)
	}
	exe := raw
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		exe = resolved
	}
	if stable := update.StableExecutablePath(raw, update.TimerInstallDirs(cfg.Home)); stable != "" {
		exe = stable
	}
	logDir, err := agentpaths.EffectiveDataPath("logs", "logs")
	if err != nil {
		return ServiceConfig{}, fmt.Errorf("resolve log directory: %w", err)
	}
	if u, err := user.Current(); err == nil {
		cfg.Username = u.Username
	}
	cfg.Exe, cfg.LogDir = exe, logDir
	cfg.Path = buildServicePath(exe, os.Getenv("PATH"))
	if cfg.Term = strings.TrimSpace(os.Getenv("TERM")); cfg.Term == "" {
		cfg.Term = "xterm-256color"
	}
	cfg.ConfigHome = unitenv.Normalize(os.Getenv(unitenv.ConfigHomeEnv))
	cfg.DataHome = unitenv.Normalize(os.Getenv("XDG_DATA_HOME"))
	cfg.CacheHome = unitenv.Normalize(os.Getenv("XDG_CACHE_HOME"))
	cfg.TmuxTmpDir = unitenv.Normalize(os.Getenv("TMUX_TMPDIR"))
	cfg.ClaudeConfigDir = sanitizeClaudeConfigDir(os.Getenv("CLAUDE_CONFIG_DIR"))
	cfg.Profile = strings.TrimSpace(profile)
	return cfg, nil
}

// DefaultUninstallServiceConfig resolves only the host paths needed to inspect
// and remove an existing autostart service, without failing on unrelated log
// directory or executable path resolution.
func DefaultUninstallServiceConfig() (ServiceConfig, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return ServiceConfig{}, fmt.Errorf("resolve home directory: %w", err)
	}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(configHome) {
		configHome = filepath.Join(home, ".config")
	}
	return ServiceConfig{
		GOOS:            runtime.GOOS,
		UID:             os.Getuid(),
		Home:            home,
		LaunchAgentsDir: filepath.Join(home, "Library", "LaunchAgents"),
		SystemdUserDir:  filepath.Join(configHome, "systemd", "user"),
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

func checkManagedFile(path, marker string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to modify non-regular service file %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if !bytes.HasPrefix(data, []byte(marker)) {
		return fmt.Errorf("refusing to modify unmanaged service file %s", path)
	}
	return nil
}

// resolvedServicePath also resolves the directory of a file that is gone, so a
// leftover wants link is still recognised when the home directory is a symlink.
func resolvedServicePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return filepath.Clean(path)
}

func (c ServiceConfig) checkPaths() error {
	switch c.GOOS {
	case "linux":
		if err := checkManagedFile(c.UnitPath(), unitMarker); err != nil {
			return err
		}
		link := c.SystemdWantsLinkPath()
		target, err := os.Readlink(link)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("refusing to modify invalid wants link %s: %w", link, err)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(link), target)
		}
		if resolvedServicePath(target) != resolvedServicePath(c.UnitPath()) {
			return fmt.Errorf("refusing to modify foreign wants link %s", link)
		}
	case "darwin":
		return checkManagedFile(c.PlistPath(), plistMarker)
	}
	return nil
}

func (c ServiceConfig) rollbackUnit(r Runner, written, previous []byte, hadLink bool) error {
	if err := c.checkPaths(); err != nil {
		return err
	}
	current, err := os.ReadFile(c.UnitPath())
	if err != nil {
		return fmt.Errorf("inspect unit during rollback: %w", err)
	}
	if !bytes.Equal(current, written) {
		return fmt.Errorf("unit changed during installation, leaving %s untouched", c.UnitPath())
	}
	if !hadLink {
		if err := os.Remove(c.SystemdWantsLinkPath()); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("roll back wants link: %w", err)
		}
	}
	if previous != nil {
		err = writeFileAtomic(c.UnitPath(), previous, 0o600)
	} else {
		err = os.Remove(c.UnitPath())
	}
	if err == nil {
		_, _ = r.Run("systemctl", "--user", "daemon-reload")
	}
	return err
}

func (c ServiceConfig) validateEnv() error {
	const what = "the autostart service"
	for _, item := range [][2]string{
		{"PATH", c.Path}, {"TERM", c.Term}, {unitenv.ConfigHomeEnv, c.ConfigHome},
		{"XDG_DATA_HOME", c.DataHome}, {"XDG_CACHE_HOME", c.CacheHome},
		{"TMUX_TMPDIR", c.TmuxTmpDir}, {"CLAUDE_CONFIG_DIR", c.ClaudeConfigDir},
		{"profile", c.Profile}, {"executable", c.Exe},
		{"HOME", c.Home}, {"log directory", c.LogDir},
	} {
		if err := unitenv.Check(item[0], item[1], what); err != nil {
			return err
		}
	}
	if !filepath.IsAbs(c.Exe) {
		return errors.New("absolute executable path is required for the autostart service")
	}
	if c.GOOS == "darwin" && !filepath.IsAbs(c.LogDir) {
		return errors.New("absolute log directory is required for the launchd agent")
	}
	return nil
}

func (c ServiceConfig) runArgs() []string {
	if c.Profile != "" {
		return []string{"-p", c.Profile, "autostart", "run"}
	}
	return []string{"autostart", "run", "--all-profiles"}
}

func (c ServiceConfig) extraEnvPairs() [][2]string {
	pairs := [][2]string{
		{"XDG_DATA_HOME", c.DataHome},
		{"XDG_CACHE_HOME", c.CacheHome},
		{"TMUX_TMPDIR", c.TmuxTmpDir},
	}
	if c.ClaudeConfigDir != "" && !IsWorkerScratchPath(c.ClaudeConfigDir) {
		pairs = append(pairs, [2]string{"CLAUDE_CONFIG_DIR", c.ClaudeConfigDir})
	}
	return pairs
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
	for _, kv := range c.extraEnvPairs() {
		if kv[1] != "" {
			envLines.WriteString(unitenv.SystemdLine(kv[0], kv[1]))
		}
	}

	execParts := make([]string, 0, 1+len(c.runArgs()))
	execParts = append(execParts, systemdQuoteExe(c.Exe))
	for _, a := range c.runArgs() {
		execParts = append(execParts, systemdQuoteArg(a))
	}

	unit := unitMarker + `[Unit]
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
	for _, kv := range c.extraEnvPairs() {
		if kv[1] != "" {
			envEntries.WriteString(unitenv.LaunchdEntry(kv[0], kv[1]))
		}
	}

	plist := plistMarker + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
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
	if err := c.checkPaths(); err != nil {
		return Plan{}, err
	}
	switch c.GOOS {
	case "linux":
		unit, err := c.SystemdUnit()
		if err != nil {
			return Plan{}, err
		}
		steps := []Step{
			{Desc: "check systemd user manager", Argv: []string{"systemctl", "--user", "show", "--property=Version", "--value"}},
			{Desc: "write systemd user service", WritePath: c.UnitPath(), Content: unit, Mode: 0o600},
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
		return Plan{Steps: steps, service: c}, nil
	case "darwin":
		plist, err := c.LaunchdPlist()
		if err != nil {
			return Plan{}, err
		}
		// RunAtLoad takes effect when launchd loads the plist at next login.
		// Bootstrapping here would immediately run the reconciler.
		return Plan{service: c, Steps: []Step{
			{Desc: "create launchd log directory", MkdirPath: c.LogDir},
			{Desc: "write launchd plist", WritePath: c.PlistPath(), Content: plist, Mode: 0o600},
		}}, nil
	default:
		return Plan{}, fmt.Errorf("autostart service is not supported on %s", c.GOOS)
	}
}

// UninstallPlan returns the steps that disable and remove the per-user
// autostart service. An empty plan means nothing is installed.
func UninstallPlan(c ServiceConfig) (Plan, error) {
	if err := c.checkPaths(); err != nil {
		return Plan{}, err
	}
	switch c.GOOS {
	case "linux":
		unitExists := fileExists(c.UnitPath())
		linkExists := pathExistsLstat(c.SystemdWantsLinkPath())
		if !unitExists && !linkExists {
			return Plan{}, nil
		}
		var steps []Step
		if unitExists {
			steps = append(steps, Step{
				Desc:     "disable autostart service",
				Argv:     []string{"systemctl", "--user", "disable", "--now", SystemdServiceName},
				Tolerate: systemdUnitAbsent,
			})
		}
		if linkExists {
			steps = append(steps, Step{Desc: "remove systemd wants symlink", RemovePath: c.SystemdWantsLinkPath()})
		}
		if unitExists {
			steps = append(steps,
				Step{Desc: "remove systemd user service", RemovePath: c.UnitPath()},
				Step{Desc: "reload systemd", Argv: []string{"systemctl", "--user", "daemon-reload"}},
			)
		}
		return Plan{Steps: steps, service: c}, nil
	case "darwin":
		if !fileExists(c.PlistPath()) {
			return Plan{}, nil
		}
		target := fmt.Sprintf("gui/%d/%s", c.UID, LaunchdLabel)
		return Plan{service: c, Steps: []Step{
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
// Linux, when the systemd user manager is unreachable, it removes the unit
// file and default.target.wants symlink directly and reports that in Note.
func ExecuteUninstall(c ServiceConfig, r Runner, log *slog.Logger) (UninstallResult, error) {
	if log == nil {
		log = autostartLog
	}
	plan, err := UninstallPlan(c)
	if err != nil || len(plan.Steps) == 0 {
		return UninstallResult{}, err
	}
	result := UninstallResult{Removed: true}
	if c.GOOS == "linux" {
		for i := range plan.Steps {
			step := &plan.Steps[i]
			if len(step.Argv) == 0 {
				continue
			}
			tolerate := step.Tolerate
			step.Tolerate = func(out string, err error) bool {
				if systemdUserBusUnavailable(out, err) {
					result.Note = "systemd user manager unreachable, removed managed service files directly"
					return true
				}
				return tolerate != nil && tolerate(out, err)
			}
		}
	}
	if err := plan.Execute(r, log); err != nil {
		return UninstallResult{}, err
	}
	return result, nil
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
		if err := c.checkPaths(); err != nil {
			st.Note = "foreign or inaccessible systemd service: " + err.Error()
			return st
		}
		if !fileExists(c.UnitPath()) {
			if pathExistsLstat(c.SystemdWantsLinkPath()) {
				// Full uninstall uses Installed to decide whether cleanup runs.
				st.Installed = true
				st.Note = "orphaned systemd wants link"
			} else {
				st.Kind = ServiceKindNone
			}
		} else {
			st.Installed = true
			if r != nil {
				enOut, enErr := r.Run("systemctl", "--user", "is-enabled", SystemdServiceName)
				st.Enabled = enErr == nil && strings.TrimSpace(enOut) == "enabled"
				actOut, actErr := r.Run("systemctl", "--user", "is-active", SystemdServiceName)
				st.Active = actErr == nil && strings.TrimSpace(actOut) == "active"
				if systemdUserBusUnavailable(enOut, enErr) || systemdUserBusUnavailable(actOut, actErr) {
					st.Note = "systemd user manager unavailable"
				}
			}
		}
		if r != nil && c.Username != "" {
			st.Linger = QueryLinger(r, c.Username)
		}
		return st
	case "darwin":
		st := ServiceStatus{Kind: ServiceKindLaunchd, Path: c.PlistPath()}
		if err := c.checkPaths(); err != nil {
			st.Note = "foreign or inaccessible launchd service: " + err.Error()
			return st
		}
		if !fileExists(c.PlistPath()) {
			st.Kind = ServiceKindNone
			return st
		}
		st.Installed = true
		if r != nil {
			target := fmt.Sprintf("gui/%d/%s", c.UID, LaunchdLabel)
			out, err := r.Run("launchctl", "print", target)
			st.Enabled = err == nil
			st.Active = err == nil
			if err != nil && launchctlNotLoaded(out, err) {
				st.Note = "LaunchAgent installed for the next login"
			}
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

func servicePermissionDenied(out string, err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(out + " " + err.Error())
	return errors.Is(err, os.ErrPermission) ||
		strings.Contains(low, "denied") ||
		strings.Contains(low, "not permitted") ||
		strings.Contains(low, "not authorized") ||
		strings.Contains(low, "authentication required")
}

func systemdUserBusUnavailable(out string, err error) bool {
	if err == nil || servicePermissionDenied(out, err) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	low := strings.ToLower(out + " " + err.Error())
	return strings.Contains(low, "failed to connect to bus") ||
		strings.Contains(low, "failed to connect to user scope bus") ||
		strings.Contains(low, "failed to get d-bus connection") ||
		strings.Contains(low, "system has not been booted with systemd")
}

func systemdUnitAbsent(out string, err error) bool {
	if err == nil {
		return true
	}
	if servicePermissionDenied(out, err) || systemdUserBusUnavailable(out, err) {
		return false
	}
	low := strings.ToLower(out)
	return strings.Contains(low, "not loaded") ||
		strings.Contains(low, "could not be found") ||
		(strings.Contains(low, "unit") && strings.Contains(low, "does not exist")) ||
		(strings.Contains(low, "unit") && strings.Contains(low, "not found"))
}

func commandExitCode(err error, code int) bool {
	var status interface{ ExitCode() int }
	return errors.As(err, &status) && status.ExitCode() == code
}

func launchctlNotLoaded(out string, err error) bool {
	if err == nil {
		return true
	}
	if servicePermissionDenied(out, err) {
		return false
	}
	low := strings.ToLower(out)
	return strings.Contains(low, "could not find service") ||
		strings.Contains(low, "no such process") ||
		commandExitCode(err, 3)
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
	if p == ";" {
		return `\;`
	}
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
