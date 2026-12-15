package main

// Getting the dashboard back after its terminal went away (#3253).
//
// A dropped ssh connection often leaves the old dashboard running: sshd has
// not noticed the client is gone, so no SIGHUP arrives, and the process
// keeps the profile's primary role on a terminal nobody can see. Typing
// agent-deck again used to stop at "already running for this profile" and
// the user had to find and kill the old pid by hand.
//
// Two ways back, both keeping the one-dashboard-per-profile guard:
//
//   - Everyone: the "already running" exit names the running dashboard
//     (pid, start time, terminal) and, on a terminal, offers to stop it and
//     open the dashboard here. Yes sends SIGTERM (the normal shutdown path:
//     sessions keep running in tmux), waits, and asks again before a
//     SIGKILL. Only a pid that is provably an agent-deck process is offered.
//
//   - Opt-in [instances] dashboard_in_tmux = true: the dashboard runs inside
//     its own small tmux server (-L agent-deck-ui, no user tmux.conf, prefix
//     and status line off). Typing agent-deck from any plain shell attaches
//     to that same running dashboard. attach -d detaches the previous
//     terminal, so the newest terminal owns the dashboard and two terminals
//     never fight over it. Quitting the dashboard ends the host session.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// dashboardHostSocket is the tmux server (-L) that hosts the opt-in
// dashboard. A dedicated server keeps the user's own tmux config, prefix and
// sessions out of it, and its socket name is how the hosted dashboard knows
// it is the hosted one (see isDashboardHostChild).
const dashboardHostSocket = "agent-deck-ui"

// dashboardHostedEnv marks the hosted dashboard. $TMUX is dropped at startup
// (see enterDashboardHostChild), so without this marker a self-restart
// (restart hotkey, auto-update), which re-execs with the current
// environment, would no longer know it is the hosted one and would attach
// the host session to itself.
const dashboardHostedEnv = "AGENT_DECK_DASHBOARD_HOSTED"

// dashboardHostPassEnv are re-stated on the hosted dashboard's command line:
// a running host server hands new sessions the environment of the launch
// that started the server, so a later AGENTDECK_PROFILE=work agent-deck
// would otherwise run another profile. Set ones are passed, unset ones are
// removed. Values are names and paths, safe on a command line.
//
// AGENT_DECK_HOME is not in the list: a custom deck hosts its dashboard on
// its own server (dashboardHostSocketName), which only launches of that
// home start, and re-states the home there (dashboardHostEnvArgs). The
// default deck's server and command line stay as they were.
var dashboardHostPassEnv = []string{
	"AGENTDECK_PROFILE", "AGENTDECK_ACCOUNT",
	"CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR",
	"PATH", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
}

// dashboardHostHomeOption and dashboardHostProfileOption are the session
// user options a custom deck's host session records its identity in: the
// home (as agentpaths.HomeOverride reports it) and the resolved profile. An
// existing host session is attached to only when both match this launch.
const (
	dashboardHostHomeOption    = "@agent-deck-home"
	dashboardHostProfileOption = "@agent-deck-profile"
)

// primaryFreshness matches the ElectPrimary timeout used by the guard.
const primaryFreshness = 30 * time.Second

// dashboardHosted is true in the dashboard process that runs inside the
// host server. Set once at startup by enterDashboardHostChild.
var dashboardHosted bool

// dashboardHostSessionName is the host session for a profile. It must not
// start with agentdeck_: that prefix marks a managed session. Profile names
// are free-form, so a name with characters tmux or a shell would trip on is
// sanitized and suffixed with a hash of the real name: "my.team" and
// "my:team" must never share (and attach to) one dashboard.
func dashboardHostSessionName(profile string) string {
	p := strings.TrimSpace(profile)
	if p == "" {
		p = session.DefaultProfile
	}
	var b strings.Builder
	plain := true
	for _, r := range p {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
			plain = false
		}
	}
	if plain {
		return "deck-" + b.String()
	}
	sum := sha256.Sum256([]byte(p))
	return "deck-" + b.String() + "-" + hex.EncodeToString(sum[:4])
}

// dashboardHostName is the host session for a resolved profile. Without
// AGENT_DECK_HOME it is dashboardHostSessionName, as it always was. A custom
// deck's name starts with "home-<64-bit home digest>-": every ordinary name
// starts with "deck-", so no profile of any deck can produce it, and two
// homes would need a 64-bit digest collision to share one. Its host server
// is the home's own as well (dashboardHostSocketName), and attaching checks
// the recorded identity (dashboardHostIdentityOK), so the name is a third
// line of separation, not the only one.
func dashboardHostName(resolved string) string {
	home, ok := agentpaths.HomeOverride()
	if !ok {
		return dashboardHostSessionName(resolved)
	}
	return "home-" + agentpaths.HomeDigest(home) + "-" + dashboardHostSessionName(resolved)
}

// dashboardHostSocketName is the host server's tmux socket (-L):
// agent-deck-ui, or for a custom deck agent-deck-ui-<its session socket
// name> (agentpaths.HomeSocketName, "agent-deck-home-<digest>"). A custom
// deck never shares a host server, and with it the server's global
// environment, with the default deck or with another home.
func dashboardHostSocketName() string {
	if sock, ok := agentpaths.HomeSocketName(); ok {
		return dashboardHostSocket + "-" + sock
	}
	return dashboardHostSocket
}

type hostConditions struct {
	enabled       *bool  // [instances] dashboard_in_tmux
	tmuxEnv       string // $TMUX of the launching shell
	webHeadless   bool
	allowMultiple bool
	hostChild     bool
	// beforeExec runs just before this process becomes the tmux client
	// (stops what this process already started, e.g. runtime health, when
	// it hosts after a takeover). May be nil.
	beforeExec func()
}

// shouldHostDashboard: only on opt-in, only from a plain shell (inside the
// user's own tmux the outer-tmux rules apply), never for headless web, and
// not with allow_multiple (those users want separate dashboards, and an
// attach would hand them the existing one).
func shouldHostDashboard(c hostConditions) bool {
	return c.enabled != nil && *c.enabled &&
		c.tmuxEnv == "" && !c.webHeadless && !c.allowMultiple && !c.hostChild
}

// dashboardHostCreateArgs starts the host server (if needed) with neutral
// options and a detached session running this dashboard. One tmux
// invocation, so the options are in place before the dashboard draws. env
// is the launching environment; the command runs through envBin so the
// dashboard gets this launch's profile and account, not the server's.
func dashboardHostCreateArgs(name, envBin, exe string, args, env []string, width, height int) []string {
	out := []string{"-L", dashboardHostSocketName(), "-f", "/dev/null", "start-server"}
	for _, opt := range [][]string{
		{"-g", "default-terminal", "screen-256color"},
		{"-g", "prefix", "None"},
		{"-g", "prefix2", "None"},
		{"-g", "status", "off"},
		{"-g", "escape-time", "10"},
		{"-g", "set-clipboard", "on"},
		{"-g", "mouse", "on"},
		{"-ga", "terminal-overrides", ",*:Tc"},
	} {
		out = append(out, ";", "set-option")
		out = append(out, opt...)
	}
	out = append(out, ";", "new-session", "-d", "-s", name)
	if width > 0 && height > 0 {
		out = append(out, "-x", strconv.Itoa(width), "-y", strconv.Itoa(height))
	}
	out = append(out, envBin)
	out = append(out, dashboardHostEnvArgs(env)...)
	out = append(out, dashboardHostedEnv+"=1", exe)
	return append(out, args...)
}

// dashboardHostEnvArgs is the env(1) prefix for dashboardHostPassEnv: -u
// for every variable unset in env, then NAME=value for every set one
// (options before assignments, as env(1) requires). With an active
// AGENT_DECK_HOME the home is re-stated last, in its cleaned form, so the
// hosted dashboard is the deck its host server and name belong to.
func dashboardHostEnvArgs(env []string) []string {
	set := map[string]string{}
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			set[kv[:i]] = kv[i+1:]
		}
	}
	var unset, assign []string
	for _, k := range dashboardHostPassEnv {
		if v, ok := set[k]; ok {
			assign = append(assign, k+"="+v)
		} else {
			unset = append(unset, "-u", k)
		}
	}
	if home, ok := agentpaths.HomeOverride(); ok {
		assign = append(assign, agentpaths.HomeEnv+"="+home)
	}
	return append(unset, assign...)
}

// dashboardHostIdentityArgs are the tmux commands, appended to the create
// command line, that record a custom deck's home and resolved profile on
// the new host session. None without AGENT_DECK_HOME. They run only when
// new-session succeeded (tmux stops a command list at the first error), so
// losing a creation race never overwrites the winner's identity.
func dashboardHostIdentityArgs(name, resolved string) []string {
	home, ok := agentpaths.HomeOverride()
	if !ok {
		return nil
	}
	target := dashboardHostOptionTarget(name)
	return []string{
		";", "set-option", "-t", target, dashboardHostHomeOption, home,
		";", "set-option", "-t", target, dashboardHostProfileOption, resolved,
	}
}

// dashboardHostOptionTarget is the exact-match target of the host session
// for set-option and show-options. Their -t is a target pane, where "=name"
// alone would not name a session; "=name:" does.
func dashboardHostOptionTarget(name string) string { return "=" + name + ":" }

// dashboardHostAttachArgs attaches this terminal and detaches any other
// client (-d): the newest terminal gets the dashboard.
func dashboardHostAttachArgs(name string) []string {
	return []string{"-L", dashboardHostSocketName(), "attach-session", "-d", "-t", "=" + name}
}

// isDashboardHostChild reports whether this process is the hosted
// dashboard: $TMUX names the agent-deck-ui socket (or this custom deck's
// host socket, see dashboardHostSocketName), or (after a self-restart,
// $TMUX already dropped) the hosted marker is set, $TMUX is empty and the
// parent is tmux (the host server). The parent check keeps a marker leaked
// into some other process's environment from counting.
func isDashboardHostChild(getenv func(string) string, parentIsTmux func() bool) bool {
	raw := getenv("TMUX")
	if raw == "" {
		return getenv(dashboardHostedEnv) == "1" && parentIsTmux()
	}
	path := raw
	if i := strings.IndexByte(raw, ','); i >= 0 {
		path = raw[:i]
	}
	base := filepath.Base(path)
	return base == dashboardHostSocket || base == dashboardHostSocketName()
}

// enterDashboardHostChild runs first in main. In the hosted dashboard it
// drops $TMUX/$TMUX_PANE so the dashboard behaves exactly as when started
// from a plain shell: its tmux calls reach the user's server, not the host
// server, attaching to a session works, and the nested/outer-tmux guards
// do not fire.
func enterDashboardHostChild() {
	parentIsTmux := func() bool {
		return strings.HasPrefix(filepath.Base(psField(os.Getppid(), "comm=")), "tmux")
	}
	if !isDashboardHostChild(os.Getenv, parentIsTmux) {
		return
	}
	dashboardHosted = true
	_ = os.Setenv(dashboardHostedEnv, "1")
	_ = os.Unsetenv("TMUX")
	_ = os.Unsetenv("TMUX_PANE")
}

// hostDashboardOrContinue attaches to (or starts) the hosted dashboard and
// does not return when it does. It returns, and the caller boots a plain
// dashboard, when hosting does not apply or tmux failed. A live dashboard
// that is not hosted (started before the opt-in) is left to the
// single-instance guard, which offers to take it over.
func hostDashboardOrContinue(profile string, args []string, c hostConditions) {
	if !shouldHostDashboard(c) {
		return
	}
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		return
	}
	resolved := resolvedProfileName(profile)
	name := dashboardHostName(resolved)
	if !dashboardHostReady(tmuxBin, name, resolved, profile, args) {
		return
	}
	execDashboardHostAttach(tmuxBin, name, c.beforeExec)
}

// dashboardHostIdentityOK reports whether an existing host session may be
// attached to by this launch. Without AGENT_DECK_HOME it always may (the
// name is the identity, as before). A custom deck's session must carry this
// home and this resolved profile (dashboardHostIdentityArgs); one that
// records another, or none, is never attached to.
func dashboardHostIdentityOK(tmuxBin, name, resolved string) bool {
	home, ok := agentpaths.HomeOverride()
	if !ok {
		return true
	}
	return dashboardHostOption(tmuxBin, name, dashboardHostHomeOption) == home &&
		dashboardHostOption(tmuxBin, name, dashboardHostProfileOption) == resolved
}

// dashboardHostOption reads a session user option of the host session, ""
// when it is unset or tmux failed.
func dashboardHostOption(tmuxBin, name, option string) string {
	// tmuxBin is exec.LookPath("tmux"); name is dashboardHostName output and
	// option a constant. Separate argv, no shell.
	cmd := exec.Command(tmuxBin, "-L", dashboardHostSocketName(), "show-options", "-qv", "-t", dashboardHostOptionTarget(name), option) //nolint:gosec // G204: tmux from LookPath, constant flags and option, sanitized session name
	cmd.Env = inheritedEnviron()
	var out strings.Builder
	cmd.Stdout = &out
	if runBounded(cmd, 5*time.Second) != nil {
		return ""
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// dashboardHostReady makes sure the host session name exists (creating it
// when needed) and may be attached to. false means: open a plain dashboard.
func dashboardHostReady(tmuxBin, name, resolved, profile string, args []string) bool {
	if !dashboardHostExists(tmuxBin, name) {
		if _, live := primaryOwnerForProfile(profile); live {
			return false
		}
		exe, err := os.Executable()
		if err != nil {
			return false
		}
		// Two terminals racing here both try to create; the loser's create
		// fails as a duplicate and it attaches to the winner's dashboard.
		if err := createDashboardHost(tmuxBin, name, resolved, exe, args); err != nil && !dashboardHostExists(tmuxBin, name) {
			fmt.Fprintf(os.Stderr, "Could not start the dashboard inside tmux (%v); starting it here instead.\n", err)
			return false
		}
	}
	if !dashboardHostIdentityOK(tmuxBin, name, resolved) {
		home, _ := agentpaths.HomeOverride()
		fmt.Fprintf(os.Stderr, "The dashboard in tmux session %s was not started for %s=%s and profile %q; starting it here instead.\n",
			name, agentpaths.HomeEnv, agentpaths.DisplayPath(home), resolved)
		return false
	}
	return true
}

func resolvedProfileName(profile string) string {
	if p, err := session.ResolveProfileForStorageQuiet(profile); err == nil && p != "" {
		return p
	}
	return session.GetEffectiveProfile(profile)
}

func dashboardHostExists(tmuxBin, name string) bool {
	// tmuxBin is exec.LookPath("tmux"); name is dashboardHostSessionName
	// output, limited to [A-Za-z0-9_-]. Separate argv, no shell.
	cmd := exec.Command(tmuxBin, "-L", dashboardHostSocketName(), "has-session", "-t", "="+name) //nolint:gosec // G204: tmux from LookPath, constant flags, sanitized session name
	cmd.Env = inheritedEnviron()
	return runBounded(cmd, 5*time.Second) == nil
}

func createDashboardHost(tmuxBin, name, resolved, exe string, args []string) error {
	envBin, err := exec.LookPath("env")
	if err != nil {
		return err
	}
	w, h, _ := term.GetSize(int(os.Stdout.Fd()))
	// The environment as inherited (the -p flag travels in args, not in
	// AGENTDECK_PROFILE). A new server takes all of it; an existing one gets
	// the profile and account variables through env(1).
	env := inheritedEnviron()
	words := append([]string{name, envBin, exe}, args...)
	words = append(words, dashboardHostEnvArgs(env)...)
	identity := dashboardHostIdentityArgs(name, resolved)
	for _, w := range identity {
		if w != ";" {
			words = append(words, w)
		}
	}
	if err := checkTmuxWords(words); err != nil {
		return err
	}
	argv := append(dashboardHostCreateArgs(name, envBin, exe, args, env, w, h), identity...)
	// Every argument is this user's own: tmux and env from LookPath, this
	// binary (os.Executable), this launch's os.Args, and this user's own
	// environment values; the session name is sanitized. They go to tmux as
	// separate argv (no shell; new-session with several words execs them
	// directly), and checkTmuxWords rules out tmux's own ";" splitting.
	cmd := exec.Command(tmuxBin, argv...) //nolint:gosec // G204: tmux/env from LookPath, own binary, own argv/env, sanitized name; checked by checkTmuxWords
	cmd.Env = env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := runBounded(cmd, 10*time.Second); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return err
	}
	return nil
}

// checkTmuxWords refuses words for a tmux command line that end in ";"
// (a lone ";" included): tmux reads such a word as the end of a command (and
// its "\;" escape is not reliable across tmux's client and server), so an
// argument like "a;" would split new-session and run the rest as tmux
// commands. The caller then opens the dashboard without tmux.
func checkTmuxWords(words []string) error {
	for _, w := range words {
		if strings.HasSuffix(w, ";") {
			return fmt.Errorf("argument %q ends in \";\", which tmux would read as a command separator", w)
		}
	}
	return nil
}

func execDashboardHostAttach(tmuxBin, name string, beforeExec func()) {
	if beforeExec != nil {
		beforeExec()
	}
	argv := append([]string{"tmux"}, dashboardHostAttachArgs(name)...)
	err := syscall.Exec(tmuxBin, argv, inheritedEnviron()) //nolint:forbidigo // the user's own terminal client
	fmt.Fprintf(os.Stderr, "Could not attach to the dashboard in tmux (%v).\n", err)
	fmt.Fprintf(os.Stderr, "Attach by hand: tmux -L %s attach -t %s\n", dashboardHostSocketName(), name)
	exitCLI(1)
}

func runBounded(cmd *exec.Cmd, d time.Duration) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		_ = cmd.Process.Kill()
		<-done
		return fmt.Errorf("tmux timed out after %s", d)
	}
}

// primaryOwnerForProfile reads the profile's live dashboard without
// creating or writing anything (read-only, no schema init).
func primaryOwnerForProfile(profile string) (statedb.PrimaryInfo, bool) {
	p, err := session.ResolveProfileForStorageQuiet(profile)
	if err != nil {
		return statedb.PrimaryInfo{}, false
	}
	dir, err := session.GetProfileDir(p)
	if err != nil {
		return statedb.PrimaryInfo{}, false
	}
	db, err := statedb.OpenReadOnlyLive(filepath.Join(dir, "state.db"))
	if err != nil {
		return statedb.PrimaryInfo{}, false
	}
	defer func() { _ = db.Close() }()
	owner, ok, err := db.PrimaryOwner(primaryFreshness)
	if err != nil {
		return statedb.PrimaryInfo{}, false
	}
	return owner, ok
}

// --- the "already running" exit ---

type takeoverOps struct {
	// isOwner reports whether pid is still the dashboard recorded in the
	// heartbeat row: an agent-deck process that started no later than the
	// row says. A pid reused by a newer process fails the start-time check.
	// Checked before the prompt and again right before every signal.
	isOwner     func(owner statedb.PrimaryInfo) bool
	alive       func(pid int) bool
	signal      func(pid int, sig syscall.Signal) error
	tty         func(pid int) string
	sleep       func(time.Duration)
	waitFor     time.Duration
	waitStep    time.Duration
	hostEnabled bool // dashboard_in_tmux is on
	hostApplies bool // and this launch would host (plain shell, single instance)
}

func realTakeoverOps(hostEnabled, hostApplies bool) takeoverOps {
	return takeoverOps{
		isOwner: func(owner statedb.PrimaryInfo) bool {
			comm := psField(owner.PID, "comm=")
			start, ok := processStart(owner.PID)
			return ownerIdentityOK(comm, start, ok, owner)
		},
		alive: func(pid int) bool {
			p, err := os.FindProcess(pid)
			return err == nil && p.Signal(syscall.Signal(0)) == nil
		},
		signal: func(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) },
		tty: func(pid int) string {
			t := psField(pid, "tty=")
			if t == "?" || t == "??" {
				return ""
			}
			return t
		},
		sleep:       time.Sleep,
		waitFor:     10 * time.Second,
		waitStep:    200 * time.Millisecond,
		hostEnabled: hostEnabled,
		hostApplies: hostApplies,
	}
}

// ownerStartSlack covers only the probe's precision: lstart has one-second
// resolution and is derived from boot time, so it can read a second off.
// The dashboard always starts before it writes its heartbeat row, and a
// process that reuses its pid starts after it exited, i.e. after the row
// was written; any real slack would let such a process pass.
const ownerStartSlack = 2 * time.Second

// ownerIdentityOK decides whether the process now at owner.PID (its ps comm
// and start time) is still the dashboard in the heartbeat row.
func ownerIdentityOK(comm string, start time.Time, startOK bool, owner statedb.PrimaryInfo) bool {
	if !strings.HasPrefix(filepath.Base(comm), "agent-deck") || !startOK {
		return false
	}
	return !start.After(owner.Started.Add(ownerStartSlack))
}

// processStart is when pid started (ps lstart, same format on Linux and
// macOS under the C locale).
func processStart(pid int) (time.Time, bool) {
	v := psField(pid, "lstart=")
	if v == "" {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("Mon Jan _2 15:04:05 2006", strings.Join(strings.Fields(v), " "), time.Local)
	if err != nil {
		t, err = time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(v), " "), time.Local)
	}
	return t, err == nil
}

func psField(pid int, field string) string {
	cmd := exec.Command("ps", "-o", field, "-p", strconv.Itoa(pid))
	cmd.Env = append(childEnvForPS(), "LC_ALL=C")
	var out strings.Builder
	cmd.Stdout = &out
	if runBounded(cmd, 3*time.Second) != nil {
		return ""
	}
	return strings.TrimSpace(out.String())
}

// alreadyRunningText is the "already running" message. It names the
// running dashboard and the way back.
func alreadyRunningText(owner statedb.PrimaryInfo, hostEnabled, hostApplies bool) string {
	return alreadyRunningTextTTY(owner, "", hostEnabled, hostApplies)
}

// hostEnabled: dashboard_in_tmux is on. hostApplies: this launch would host
// (it does not inside the user's own tmux or with allow_multiple), so only
// then is the running one known to be a non-hosted dashboard.
func alreadyRunningTextTTY(owner statedb.PrimaryInfo, tty string, hostEnabled, hostApplies bool) string {
	var b strings.Builder
	if owner.PID <= 0 {
		b.WriteString("Error: agent-deck is already running for this profile\n")
		b.WriteString("Set [instances] allow_multiple = true in config.toml to allow multiple instances\n")
		return b.String()
	}
	where := ""
	if !owner.Started.IsZero() {
		where = ", started " + owner.Started.Format("Mon 2 Jan 15:04")
	}
	if tty != "" {
		where += ", on " + tty
	}
	fmt.Fprintf(&b, "Error: agent-deck is already running for this profile (pid %d%s).\n\n", owner.PID, where)
	b.WriteString("If its terminal is gone (a dropped ssh connection, a closed window),\n")
	b.WriteString("stop it and run agent-deck again:\n\n")
	fmt.Fprintf(&b, "  kill %d\n\n", owner.PID)
	b.WriteString("Sessions keep running in tmux; nothing is lost.\n")
	switch {
	case hostEnabled && hostApplies:
		b.WriteString("That dashboard was started outside tmux, so it cannot be reattached.\n")
		b.WriteString("Once it is stopped, agent-deck starts in tmux and reattaches from then on.\n")
	case hostEnabled:
		// dashboard_in_tmux is on but does not apply to this launch; the
		// tip would only repeat the setting.
	default:
		b.WriteString("To reattach to the running dashboard next time instead, set\n")
		b.WriteString("  [instances] dashboard_in_tmux = true\n")
		b.WriteString("in config.toml.\n")
	}
	b.WriteString("Set [instances] allow_multiple = true in config.toml to allow multiple instances\n")
	return b.String()
}

// offerTakeover prints the "already running" message and, when the owner
// is provably an agent-deck process, asks to stop it. It returns true once
// the old dashboard is gone, so the caller can take the primary role.
func offerTakeover(in io.Reader, out io.Writer, owner statedb.PrimaryInfo, ops takeoverOps) bool {
	tty := ""
	if ops.tty != nil && owner.PID > 0 {
		tty = ops.tty(owner.PID)
	}
	fmt.Fprint(out, alreadyRunningTextTTY(owner, tty, ops.hostEnabled, ops.hostApplies))
	if owner.PID <= 0 || !ops.isOwner(owner) {
		return false
	}
	// stillOwner re-checks identity right before a signal: the user may
	// take a while to answer, and the dashboard may exit and its pid be
	// reused meanwhile.
	stillOwner := func() bool {
		if ops.isOwner(owner) {
			return true
		}
		if !ops.alive(owner.PID) {
			return true // gone already; nothing to signal
		}
		fmt.Fprintf(out, "pid %d is no longer that dashboard; not stopping it.\n", owner.PID)
		return false
	}
	r := bufio.NewReader(in)
	ask := func(q string) bool {
		fmt.Fprintf(out, "\n%s [y/N] ", q)
		line, _ := r.ReadString('\n')
		a := strings.ToLower(strings.TrimSpace(line))
		return a == "y" || a == "yes"
	}
	waitGone := func() bool {
		for waited := time.Duration(0); waited < ops.waitFor; waited += ops.waitStep {
			if !ops.alive(owner.PID) {
				return true
			}
			ops.sleep(ops.waitStep)
		}
		return !ops.alive(owner.PID)
	}
	if !ask("Stop it and open the dashboard here?") {
		fmt.Fprintln(out, "Left it running.")
		return false
	}
	if !ops.alive(owner.PID) {
		fmt.Fprintln(out, "It has already stopped. Opening the dashboard here.")
		return true
	}
	if !stillOwner() {
		return false
	}
	if err := ops.signal(owner.PID, syscall.SIGTERM); err != nil && ops.alive(owner.PID) {
		fmt.Fprintf(out, "Could not stop pid %d: %v\n", owner.PID, err)
		return false
	}
	if waitGone() {
		fmt.Fprintln(out, "Stopped. Opening the dashboard here.")
		return true
	}
	if !ask(fmt.Sprintf("It did not stop within %s (its terminal may be stuck). Force-stop it?", ops.waitFor)) {
		fmt.Fprintln(out, "Left it running.")
		return false
	}
	if !ops.alive(owner.PID) {
		fmt.Fprintln(out, "Stopped. Opening the dashboard here.")
		return true
	}
	if !stillOwner() {
		return false
	}
	if err := ops.signal(owner.PID, syscall.SIGKILL); err != nil && ops.alive(owner.PID) {
		fmt.Fprintf(out, "Could not stop pid %d: %v\n", owner.PID, err)
		return false
	}
	if waitGone() {
		fmt.Fprintln(out, "Stopped. Opening the dashboard here.")
		return true
	}
	fmt.Fprintf(out, "pid %d is still running.\n", owner.PID)
	return false
}

// handlePrimaryTaken runs when ElectPrimary says another dashboard holds
// the profile. It returns only when this process became the primary.
func handlePrimaryTaken(db *statedb.StateDB, profile string, args []string, c hostConditions) {
	hostEnabled := c.enabled != nil && *c.enabled
	owner, ok, _ := db.PrimaryOwner(primaryFreshness)
	if !ok {
		owner = statedb.PrimaryInfo{}
	}
	if ok && term.IsTerminal(int(os.Stdin.Fd())) {
		if offerTakeover(os.Stdin, os.Stdout, owner, realTakeoverOps(hostEnabled, shouldHostDashboard(c))) {
			if isFirst, err := db.ElectPrimary(primaryFreshness); err == nil && isFirst {
				if shouldHostDashboard(c) {
					// Hand the role to the hosted dashboard we are about to start.
					_ = db.ResignPrimary()
					_ = db.UnregisterInstance()
					hostDashboardOrContinue(profile, args, c)
					// Hosting failed: carry on here as the primary.
					if again, err := db.ElectPrimary(primaryFreshness); err == nil && again {
						_ = db.RegisterInstance(true)
						return
					}
				} else {
					return
				}
			}
			fmt.Println("Another dashboard took over first; not starting a second one.")
		}
	} else {
		fmt.Print(alreadyRunningText(owner, hostEnabled, shouldHostDashboard(c)))
	}
	if dashboardHosted {
		// The host pane closes when this exits; keep the message readable.
		fmt.Print("\nPress Enter to close.")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	exitCLI(1)
}

// childEnvForPS is the environment for the ps probes.
func childEnvForPS() []string {
	return os.Environ() //nolint:forbidigo // ps reads no secrets; LC_ALL is pinned by the caller
}
