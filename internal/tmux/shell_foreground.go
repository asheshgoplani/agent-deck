package tmux

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
)

// PinPrimaryPane pins the pane of the session's first window, where
// agent-deck runs the agent, whichever window the operator has focused.
func (s *Session) PinPrimaryPane() (*PinnedPane, error) {
	return s.pinPaneAt(s.primaryWindowTarget())
}

// PinWindowPane pins the active pane of one window.
func (s *Session) PinWindowPane(windowIndex int) (*PinnedPane, error) {
	return s.pinPaneAt(s.windowTarget(windowIndex))
}

func (s *Session) pinPaneAt(target string) (*PinnedPane, error) {
	id, err := s.resolvePaneID(target)
	if err != nil {
		return nil, fmt.Errorf("resolve pane: %w", err)
	}
	if !strings.HasPrefix(id, "%") {
		return nil, fmt.Errorf("resolve pane: unexpected pane id %q", id)
	}
	return &PinnedPane{s: s, id: id}, nil
}

// A process can come or go between two reads of the process table, so an
// unreadable pane is read again before it counts as one.
const (
	shellForegroundTries = 4
	shellForegroundPause = 40 * time.Millisecond
)

// ErrRemoteLeftoverShell: the pane is an ssh client whose remote command
// falls back to an interactive shell when the agent ends. From this host the
// agent and that shell look the same.
var ErrRemoteLeftoverShell = errors.New("the session was started over ssh with exit_to_shell, so a remote shell may have replaced the agent")

// SetShellFallbackAgent names the program of a custom tool whose configured
// command starts an interactive shell once that program ends. Without it a
// custom tool's pane is not checked.
func (s *Session) SetShellFallbackAgent(program string) { s.shellFallbackAgent.Store(&program) }

// SetAgentPrograms adds names the session's agent also runs under, from the
// user's config: its command's program, and the custom tool's own name.
func (s *Session) SetAgentPrograms(names []string) { s.agentPrograms.Store(&names) }

// customFamily is send.GateCustom, which this package cannot import.
const customFamily = "custom"

// ForegroundShell reports the interactive shell the pinned pane fell back to
// once family's agent ended, or "" when the agent runs or no such shell is
// in sight. An error means that could not be told.
//
// The kernel names the process group the terminal belongs to. What decides
// is not that group alone but what started it: with an interactive shell
// between it and the pane, the agent is gone, whatever runs in front (an
// editor, a sleep), because the shell reads what is typed as soon as that
// program ends. Only the agent itself in that group counts as running, for
// example started again by hand. A pane without such a shell passes, also
// when this host cannot look inside: a container, ssh, a launcher script, a
// `bash -c` wrapper.
func (p *PinnedPane) ForegroundShell(family string) (shell string, err error) {
	var configured []string
	if names := p.s.agentPrograms.Load(); names != nil {
		configured = *names
	}
	isAgent := func(args []string) bool { return RunsAgent(family, configured, args) }
	if family == customFamily {
		program := p.s.shellFallbackAgent.Load()
		if program == nil || *program == "" {
			return "", nil
		}
		known := isAgent
		isAgent = func(args []string) bool {
			return known(args) || runsProgram(*program, args) || namesAgent(*program, args)
		}
	}
	for try := 0; try < shellForegroundTries; try++ {
		if try > 0 {
			time.Sleep(shellForegroundPause)
		}
		shell, err = p.foregroundShell(isAgent, family == customFamily)
		if err == nil || errors.Is(err, ErrRemoteLeftoverShell) {
			return shell, err
		}
	}
	return "", err
}

// RunsAgent reports whether args runs family's agent, by the family's name
// or by one of the configured program names.
func RunsAgent(family string, configured, args []string) bool {
	return namesAgent(family, args) || slices.ContainsFunc(configured, func(name string) bool { return runsProgram(name, args) })
}

func (p *PinnedPane) foregroundShell(isAgent func([]string) bool, custom bool) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := commandOutput(p.s.tmuxCmdContext(ctx, "display-message", "-t", p.id, "-p", "#{pane_pid} #{pane_tty}"))
	if err != nil {
		return "", fmt.Errorf("read pane pid: %w", err)
	}
	pid, tty, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	panePID, err := strconv.Atoi(pid)
	if err != nil || panePID <= 1 {
		return "", errors.New("tmux reported no pane pid")
	}
	leader, err := terminalForegroundGroup(panePID)
	if errors.Is(err, fs.ErrNotExist) {
		return "", p.foregroundOutOfSight(ctx, panePID, isAgent, err)
	}
	if err != nil {
		return "", err
	}
	if leader <= 1 {
		return "", errors.New("the pane has no foreground process group")
	}
	front := []foregroundProcess{{pid: leader}}
	var members []foregroundProcess
	if front[0].args, err = processArgv(leader); err != nil {
		// The leader has exited and left its group behind (`setup | agent`).
		if members, err = foregroundMembers(panePID, leader); err != nil {
			return "", err
		}
		if len(members) == 0 {
			return "", errors.New("the foreground process is unreadable")
		}
		front = members
	}
	shell := ""
	for _, f := range front {
		if remoteLeftoverShell(f.args) {
			return "", ErrRemoteLeftoverShell
		}
		if isAgent(f.args) {
			return "", nil
		}
		if shell == "" {
			if shell, err = shellAbove(f.pid, panePID, isAgent, custom); err != nil {
				return "", err
			}
		}
	}
	if shell == "" {
		return "", nil
	}
	// The agent need not lead the group: a launcher script may, or a shell
	// without job control (pwsh, `set +m`, a startup file). If the group
	// cannot be read, the shell is still what was seen.
	if members == nil {
		members, _ = foregroundMembers(panePID, leader)
	}
	inFront := membersInFront(front, members, tty, isAgent)
	startupFile := len(front) == 1 && hasStartupFile(front[0].args)
	for _, m := range inFront {
		// A program that runs from the startup file its shell was given
		// (`bash --rcfile launch.sh -i`) is a way to launch an agent,
		// whatever its name. A shell reads that file before it has job
		// control, so the program shares its group; one started at the
		// prompt gets its own, and the shell an agent leaves behind is
		// given no such file.
		if isAgent(m.args) || (startupFile && m.pid != front[0].pid && !shellProgram(m.args)) {
			return "", nil
		}
	}
	if len(front) == 1 && hostsAgent(front[0], isAgent) {
		return "", nil
	}
	return shell, nil
}

// foregroundOutOfSight judges a pane whose first process this process cannot
// see: cause is the failed read of it. When the tmux server is not in this
// process table either, the caller runs in another PID namespace (a sandbox,
// a container) and no read here can tell who has the pane's terminal. The
// server can: pane_current_command is the program that leads the terminal's
// foreground process group. Only the agent itself there counts as running,
// as in foregroundShell. Anything else may be a launcher in front of the
// agent or a shell that took over, which cannot be told apart from here, so
// it stays an error and nothing is typed.
func (p *PinnedPane) foregroundOutOfSight(ctx context.Context, panePID int, isAgent func([]string) bool, cause error) error {
	out, err := commandOutput(p.s.tmuxCmdContext(ctx, "display-message", "-t", p.id, "-p", "#{pid} #{pane_pid} #{pane_dead} #{pane_current_command}"))
	if err != nil {
		return cause
	}
	fields := strings.Fields(string(out))
	if len(fields) != 4 || fields[1] != strconv.Itoa(panePID) || fields[2] != "0" {
		return cause // the pane ended or started anew: the next read tells
	}
	serverPID, err := strconv.Atoi(fields[0])
	if err != nil || serverPID <= 1 {
		return cause
	}
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", serverPID)); err == nil {
		return cause // same process table: the pane's process has ended
	}
	if isAgent([]string{fields[3]}) {
		return nil
	}
	return fmt.Errorf("the pane's processes are not visible from here (another PID namespace, such as a sandbox or a container) and tmux reports %s, not the agent, in front of the pane", fields[3])
}

// membersInFront keeps the programs of the foreground group that have the
// terminal. A shell without job control starts `helper &` in its own group,
// and the helper may outlive the agent. With a shell leading the group, what
// that shell waits for decides, where the system tells (Linux). Otherwise a
// helper is known by the signals it ignores, or by not having the terminal
// open for input. Where that cannot be read (another user's process), the
// agent's name in this group is enough.
func membersInFront(front, members []foregroundProcess, tty string, isAgent func([]string) bool) []foregroundProcess {
	atPrompt, known := false, false
	if len(front) == 1 && promptShell(front[0].args) != "" {
		if atPrompt, known = shellAtPrompt(front[0].pid); known && atPrompt {
			return nil
		}
	}
	var inFront []foregroundProcess
	for _, m := range members {
		if len(front) == 1 && m.pid != front[0].pid && backgroundJob(m.pid) {
			continue
		}
		reads, readable := readsTerminal(m.pid, tty)
		if known || reads || (!readable && isAgent(m.args)) {
			inFront = append(inFront, m)
		}
	}
	return inFront
}

// hostsAgent reports whether the program in front shows the agent on a
// terminal of its own (`script -c claude`, `sudo claude`), or runs it in a
// container or on another host (`docker exec -it box claude`).
func hostsAgent(front foregroundProcess, isAgent func([]string) bool) bool {
	if promptShell(front.args) != "" {
		return false // at its prompt; what runs below it is not in front
	}
	if command := remoteCommand(front.args); len(command) > 0 && isAgent(command) {
		return true
	}
	prober := procowner.NewProber()
	root, err := prober.Inspect(front.pid)
	if err != nil {
		return false
	}
	desc, err := prober.Descendants(root)
	if err != nil {
		return false
	}
	for _, p := range desc {
		if p.IsZombie() || strings.HasPrefix(strings.ToUpper(p.State), "T") {
			continue
		}
		args, err := processArgv(p.PID)
		if err != nil || !isAgent(args) || backgroundJob(p.PID) {
			continue
		}
		if files, err := processFiles(p.PID); err != nil || isTerminal(files[0]) {
			return true
		}
	}
	return false
}

func isTerminal(file string) bool {
	return file == "/dev/tty" || strings.HasPrefix(file, "/dev/pts/") || strings.HasPrefix(file, "/dev/ttys")
}

// backgroundJob: a shell without job control starts `helper &` with both
// SIGINT and SIGQUIT ignored. One of them alone may be the user's own trap.
func backgroundJob(pid int) bool {
	ignored, err := processIgnores(pid)
	const both = 1<<(2-1) | 1<<(3-1)
	return err == nil && ignored&both == both
}

// processFiles is openFiles; tests replace it.
var processFiles = openFiles

// readsTerminal reports whether pid has the pane's terminal open for input:
// as its standard input, or, when that is a pipe or a file, opened anew. Its
// output alone (descriptors 1 and 2) says nothing. readable is false when the
// system does not show the descriptors.
func readsTerminal(pid int, tty string) (reads, readable bool) {
	files, err := processFiles(pid)
	if err != nil {
		return false, false
	}
	for fd, file := range files {
		if fd != 1 && fd != 2 && (file == "/dev/tty" || (tty != "" && file == tty)) {
			return true, true
		}
	}
	return false, true
}

func hasStartupFile(args []string) bool {
	if promptShell(args) == "" {
		return false
	}
	for _, arg := range args[1:] {
		word, _, _ := strings.Cut(arg, "=")
		if word == "--rcfile" || word == "--init-file" || word == "--init-command" {
			return true
		}
	}
	return false
}

// shellAbove walks from pid up to the pane's first process and returns the
// first interactive shell on the way, unless the agent comes before it.
//
// For a custom tool, whose agent is known only by its configured command,
// any other program above that shell counts as the agent: it runs, and
// opened the shell itself.
func shellAbove(pid, panePID int, isAgent func([]string) bool, custom bool) (string, error) {
	prober := procowner.NewProber()
	shell := ""
	for depth := 0; depth < 64 && pid > 1; depth++ {
		if args, err := processArgv(pid); err == nil {
			switch {
			case shell == "" && isAgent(args), custom && shell != "" && (isAgent(args) || !shellProgram(args)):
				return "", nil
			case shell == "":
				shell = promptShell(args)
			}
			if shell != "" && !custom {
				return shell, nil
			}
		}
		if pid == panePID {
			return shell, nil
		}
		info, err := prober.Inspect(pid)
		if err != nil {
			break
		}
		pid = info.PPID
	}
	// A parent on the way has exited: judge the pane's first process alone.
	args, err := processArgv(panePID)
	if err != nil {
		return "", err
	}
	if shell == "" {
		shell = promptShell(args)
	}
	return shell, nil
}

// remoteLeftoverShell reports agent-deck's own ssh launch (session
// wrapForSSH) carrying the exit_to_shell suffix. New launches have none. It
// goes by the options, as the ssh on PATH may be a script that adds its own.
func remoteLeftoverShell(args []string) bool {
	line := strings.Join(args, " ")
	return strings.Contains(line, " -t -o ControlMaster=auto -o ControlPath=") && strings.Contains(line, `exec "$SHELL" -i`)
}

type foregroundProcess struct {
	pid  int
	args []string
}

// foregroundMembers is every live, readable process of group pgid in the
// pane's process tree.
func foregroundMembers(panePID, pgid int) ([]foregroundProcess, error) {
	prober := procowner.NewProber()
	root, err := prober.Inspect(panePID)
	if err != nil {
		return nil, err
	}
	desc, err := prober.Descendants(root)
	if err != nil {
		return nil, err
	}
	var members []foregroundProcess
	for _, p := range append(desc, root) {
		if p.PGID != pgid || p.IsZombie() || strings.HasPrefix(strings.ToUpper(p.State), "T") {
			continue
		}
		if args, err := processArgv(p.PID); err == nil {
			members = append(members, foregroundProcess{pid: p.PID, args: args})
		}
	}
	return members, nil
}

func programName(arg0 string) string {
	return strings.ToLower(strings.TrimPrefix(filepath.Base(strings.TrimSpace(arg0)), "-"))
}

var promptShells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ash": true, "rbash": true,
	"ksh": true, "mksh": true, "fish": true, "csh": true, "tcsh": true,
	"nu": true, "nushell": true, "pwsh": true, "elvish": true, "xonsh": true,
}

// shellProgram reports a shell in any role (prompt, -c, script) or a program
// that only starts one as another user.
func shellProgram(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch name := programName(args[0]); name {
	case "busybox", "toybox", "sudo", "doas", "su", "login":
		return true
	default:
		return promptShells[name]
	}
}

// PromptShell is promptShell for a command line that is not running yet.
func PromptShell(args []string) string { return promptShell(args) }

// promptShell is the shell's name when args is a shell that reads its
// commands from the terminal: no -c and no script, or -s. `zsh -il -c
// '<agent>'` (launch_shell) is a launcher, not a prompt. `sudo -i`, `sudo
// bash` and `su -` are prompts of another user. An invocation it does not
// know is not a prompt.
func promptShell(args []string) string {
	if len(args) == 0 {
		return ""
	}
	name := programName(args[0])
	switch name {
	case "busybox", "toybox":
		return promptShell(args[1:])
	case "sudo", "doas":
		return sudoShell(name, args[1:])
	case "su":
		return suShell(args[1:])
	}
	if !promptShells[name] {
		return ""
	}
	if name == "pwsh" {
		// Its flags are words (-NoLogo), not letter clusters.
		for _, arg := range args[1:] {
			switch strings.ToLower(arg) {
			case "-nologo", "-noprofile", "-login", "-interactive", "-noexit", "-nop", "-l", "-i":
			default:
				return ""
			}
		}
		return name
	}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-" || arg == "--":
			// Ends the options; anything after it is a script.
			if i+1 < len(args) {
				return ""
			}
		case strings.HasPrefix(arg, "--"):
			word, _, attached := strings.Cut(arg, "=")
			switch word {
			case "--command", "--commands":
				return ""
			case "--rcfile", "--init-file", "--init-command", "--config", "--env-config":
				if !attached {
					i++
				}
			}
		case strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "+"):
			letters := arg[1:]
			if arg[0] == '-' && strings.ContainsRune(letters, 'c') {
				return ""
			}
			if arg[0] == '-' && strings.ContainsRune(letters, 's') {
				// -s: commands come from stdin, later words are its $1, $2.
				return name
			}
			if strings.HasSuffix(letters, "o") || strings.HasSuffix(letters, "O") ||
				(name == "fish" && strings.HasSuffix(letters, "C")) {
				i++
			}
		default:
			return ""
		}
	}
	return name
}

// sudoShell: sudo -i or -s with no command, or a command that is a prompt.
func sudoShell(name string, args []string) string {
	shell := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			if i+1 < len(args) {
				return promptShell(args[i+1:])
			}
		case arg == "--login" || arg == "--shell":
			shell = true
		case strings.HasPrefix(arg, "--"):
			switch arg {
			case "--user", "--group", "--host", "--prompt", "--chdir", "--chroot", "--role", "--type",
				"--other-user", "--close-from", "--command-timeout":
				i++
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			for j := 1; j < len(arg); j++ {
				if arg[j] == 'i' || arg[j] == 's' {
					shell = true
				}
				if strings.IndexByte("ughpCDRrtTU", arg[j]) >= 0 {
					if j == len(arg)-1 {
						i++
					}
					break
				}
			}
		case strings.Contains(arg, "=") && !strings.Contains(arg, "/"):
			// VAR=value before the command.
		default:
			return promptShell(args[i:])
		}
	}
	if shell {
		return name
	}
	return ""
}

// suShell: su with no command and at most a user name.
func suShell(args []string) string {
	words := 0
	for _, arg := range args {
		if arg == "-" || arg == "-l" || arg == "--login" || arg == "-m" || arg == "-p" {
			continue
		}
		if words++; words > 1 || strings.HasPrefix(arg, "-") {
			return ""
		}
	}
	return "su"
}

// agentAliases are program names that do not contain their family's name.
var agentAliases = map[string][]string{
	"antigravity": {"agy"},
	"cursor":      {"agent"},
	"deepseek":    {"dsh"},
	"omp":         {"oh-my-pi"},
	"opencode2":   {"opencode"},
}

// agentNameParts may follow or precede the family in an agent's program name
// ("claude-code", "codex-x86_64-unknown-linux-musl", ".gemini-wrapped").
var agentNameParts = map[string]bool{
	"code": true, "cli": true, "agent": true, "ai": true, "tui": true, "main": true, "bin": true, "exe": true,
	"wrapped": true, "unwrapped": true, "node": true,
	"linux": true, "darwin": true, "apple": true, "unknown": true, "gnu": true, "musl": true,
	"x64": true, "x86": true, "64": true, "amd64": true, "arm64": true, "aarch64": true,
}

// isAgentName: name is family's agent and not merely contains its letters
// ("pip" is not pi) or its word ("claude-usage" is another program).
func isAgentName(family, name string) bool {
	for _, alias := range agentAliases[family] {
		if name == alias {
			return true
		}
	}
	found := false
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune("-_. ", r) }) {
		if part == family {
			found = true
		} else if !agentNameParts[part] {
			return false
		}
	}
	return found
}

var scriptExtensions = []string{".js", ".mjs", ".cjs", ".ts", ".py"}

// namesAgent reports whether args clearly runs family's agent: the program,
// or the script a runtime runs, is named after it.
func namesAgent(family string, args []string) bool {
	family = strings.ToLower(strings.TrimSpace(family))
	if family == "" || len(args) == 0 || remoteRunner(args) {
		return false
	}
	name := programName(args[0])
	if promptShells[name] {
		return false
	}
	if isAgentName(family, name) {
		return true
	}
	// Native Claude Code runs as .../claude/versions/<semver>.
	if name != "" && name[0] >= '0' && name[0] <= '9' && strings.Contains(strings.ToLower(args[0]), "/"+family+"/versions/") {
		return true
	}
	script := strings.ToLower(runtimeScript(args))
	if script == "" {
		return false
	}
	base := filepath.Base(script)
	for _, ext := range scriptExtensions {
		base = strings.TrimSuffix(base, ext)
	}
	if isAgentName(family, base) {
		return true
	}
	// An entry file with a common name takes its package's.
	switch base {
	case "cli", "index", "main", "__main__", "bundle", "start":
		for _, dir := range strings.Split(filepath.Dir(script), "/") {
			if isAgentName(family, dir) {
				return true
			}
		}
	}
	return false
}

// runtimeScript is the script (or -m module) args hands to an interpreter.
func runtimeScript(args []string) string {
	name := programName(args[0])
	if name != "node" && name != "nodejs" && name != "bun" && name != "deno" && !strings.HasPrefix(name, "python") {
		return ""
	}
	for _, arg := range args[1:] {
		if !strings.HasPrefix(arg, "-") && !(arg == "run" && (name == "bun" || name == "deno")) {
			return arg
		}
	}
	return ""
}

// runsProgram reports whether args runs program directly, as the script of
// an interpreter or as a shell script.
func runsProgram(program string, args []string) bool {
	if len(args) == 0 || remoteRunner(args) {
		return false
	}
	if filepath.Base(args[0]) == program {
		return true
	}
	script := runtimeScript(args)
	if script == "" && promptShells[programName(args[0])] && len(args) > 1 {
		script = args[1]
	}
	return script != "" && filepath.Base(script) == program
}
