package tmux

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
)

// VerifyDraftForegroundAgent proves that the pinned pane's live foreground
// process group is running an agent matching expectedFamily (and not an
// interactive shell, remote proxy, or container proxy). Any ambiguity or probe
// failure refuses fail-closed with a plain reason so zero bytes are typed.
func (p *PinnedPane) VerifyDraftForegroundAgent(expectedFamily string) error {
	return p.s.verifyDraftForegroundAgent(p.id, expectedFamily)
}

func (s *Session) verifyDraftForegroundAgent(target, expectedFamily string) error {
	family := strings.ToLower(strings.TrimSpace(expectedFamily))
	if family == "" || family == "shell" || family == "custom" {
		return fmt.Errorf("tool %q has no verifiable agent foreground process", expectedFamily)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := commandOutput(s.tmuxCmdContext(ctx, "display-message", "-t", target, "-p",
		"#{pane_dead}\t#{pane_in_mode}\t#{pane_pid}\t#{pane_tty}\t#{pane_current_command}"))
	if err != nil {
		return fmt.Errorf("cannot verify pane foreground process (%v)", err)
	}
	parts := strings.Split(strings.TrimRight(string(out), "\r\n"), "\t")
	if len(parts) != 5 {
		return fmt.Errorf("cannot verify pane foreground process (unexpected pane metadata)")
	}
	paneDead, paneInMode, panePIDStr, paneTTY := parts[0], parts[1], parts[2], parts[3]
	if paneDead == "1" {
		return fmt.Errorf("pane is dead; cannot verify live %s foreground process", family)
	}
	if paneInMode == "1" {
		return fmt.Errorf("pane is in tmux special mode; cannot verify live %s foreground process", family)
	}
	panePID, err := strconv.Atoi(strings.TrimSpace(panePIDStr))
	if err != nil || panePID <= 1 {
		return fmt.Errorf("cannot verify pane foreground process (invalid pane pid %q)", panePIDStr)
	}
	paneTTY = strings.TrimSpace(paneTTY)
	if paneTTY == "" {
		return fmt.Errorf("cannot verify pane foreground process (pane has no tty)")
	}

	fgPGID, err := paneForegroundPGID(panePID)
	if err != nil {
		return fmt.Errorf("cannot read pane foreground process group (%v)", err)
	}
	if fgPGID <= 0 {
		return fmt.Errorf("cannot verify pane foreground process (no foreground process group)")
	}

	prober := procowner.NewProber()
	root, err := prober.Inspect(panePID)
	if err != nil {
		return fmt.Errorf("cannot inspect pane process %d (%v)", panePID, err)
	}
	desc, err := prober.Descendants(root)
	if err != nil {
		return fmt.Errorf("cannot inspect pane process tree (%v)", err)
	}
	cmdReader, ok := prober.(procowner.CommandReader)
	if !ok {
		return fmt.Errorf("cannot read foreground process command lines on this platform")
	}
	cmds, err := cmdReader.Commands()
	if err != nil {
		return fmt.Errorf("cannot read foreground process command lines (%v)", err)
	}

	allProcs := make([]procowner.ProcInfo, 0, 1+len(desc))
	if !root.IsZombie() {
		allProcs = append(allProcs, root)
	}
	for _, d := range desc {
		if !d.IsZombie() {
			allProcs = append(allProcs, d)
		}
	}
	var fgProcs []procowner.ProcInfo
	for _, p := range allProcs {
		if p.PGID == fgPGID {
			fgProcs = append(fgProcs, p)
		}
	}
	return verifyForegroundGroup(family, fgProcs, cmds)
}

// verifyForegroundGroup checks that fgProcs (all live descendants of pane_pid
// currently in the pane tty's kernel foreground process group) proves a live
// agent process for expectedFamily is in the foreground. Once a live agent is
// identified, its own helper descendants (MCP servers, npx chains, hooks,
// status lines) are ignored except for an interactive shell without a script
// or -c. Ancestors and siblings keep the strict shell and proxy rules.
func verifyForegroundGroup(expectedFamily string, fgProcs []procowner.ProcInfo, cmds map[int]procowner.ProcCommand) error {
	family := strings.ToLower(strings.TrimSpace(expectedFamily))
	if family == "" || family == "shell" || family == "custom" {
		return fmt.Errorf("tool %q has no verifiable agent foreground process", expectedFamily)
	}
	if len(fgProcs) == 0 {
		return fmt.Errorf("no live foreground process in pane; cannot verify %s", family)
	}

	ppidByPID := make(map[int]int, len(fgProcs))
	for _, p := range fgProcs {
		ppidByPID[p.PID] = p.PPID
		if cmd, found := cmds[p.PID]; found && cmd.PPID > 0 {
			ppidByPID[p.PID] = cmd.PPID
		}
	}

	// Pass 1: find any live matching agent in the foreground group before
	// classifying helper descendants.
	var (
		matchedAgents []int
		stoppedAgent  bool
	)
	for _, p := range fgProcs {
		cmd, found := cmds[p.PID]
		if !found || cmd.ArgsUnknown || len(cmd.Args) == 0 {
			continue
		}
		if matchesDraftAgentFamily(family, cmd.Args) {
			if isStoppedState(p.State) {
				stoppedAgent = true
			} else if !p.IsZombie() {
				matchedAgents = append(matchedAgents, p.PID)
			}
		}
	}

	// Pass 2: enforce shell/proxy/readability rules on non-descendants, and
	// still refuse an interactive shell child spawned by the agent.
	var (
		wrapperShells []procowner.ProcInfo
		observedNames []string
	)
	for _, p := range fgProcs {
		cmd, found := cmds[p.PID]
		if len(matchedAgents) > 0 && isDescendantOfAny(p.PID, matchedAgents, ppidByPID, cmds) {
			if found && !cmd.ArgsUnknown && len(cmd.Args) > 0 {
				if shellName, kind := classifyShellCommand(cmd.Args); kind == fgShellInteractive {
					return fmt.Errorf("pane foreground process is interactive shell (%s), not %s", shellName, family)
				}
			}
			continue
		}

		if !found || cmd.ArgsUnknown || len(cmd.Args) == 0 {
			return fmt.Errorf("pane foreground process command line is unreadable; cannot verify %s", family)
		}
		base := normalizedExeBase(cmd.Args[0])
		if base != "" {
			observedNames = append(observedNames, base)
		}

		if shellName, kind := classifyShellCommand(cmd.Args); kind != fgShellNone {
			switch kind {
			case fgShellInteractive:
				return fmt.Errorf("pane foreground process is interactive shell (%s), not %s", shellName, family)
			case fgShellScript:
				return fmt.Errorf("pane foreground process is shell script (%s), not %s", shellName, family)
			case fgShellCommandWrapper:
				wrapperShells = append(wrapperShells, p)
				continue
			}
		}

		// Refuse opaque remote or container proxies whose inner PTY foreground
		// process cannot be verified from this host.
		if proxyKind, proxyName := classifyOpaqueProxy(cmd.Args); proxyKind != "" {
			if proxyKind == "remote" {
				return fmt.Errorf("pane foreground process is %s; cannot verify remote %s (copy and paste it yourself)", proxyName, family)
			}
			return fmt.Errorf("pane foreground process is %s; cannot verify %s inside container (copy and paste it yourself)", proxyName, family)
		}
	}

	if len(matchedAgents) == 0 {
		if stoppedAgent {
			return fmt.Errorf("pane foreground %s process is stopped (suspended); resume it before pasting", family)
		}
		actual := summarizeObservedNames(observedNames)
		if actual != "" {
			return fmt.Errorf("pane foreground process is %s, not %s", actual, family)
		}
		return fmt.Errorf("pane foreground process does not match %s", family)
	}

	// A non-interactive wrapper shell (such as `bash -c 'export X=1; claude; exec "$SHELL" -i'`)
	// shares the foreground process group while the agent runs; allow it only
	// when it is an ancestor of a proven live agent in the foreground group.
	for _, sh := range wrapperShells {
		if !isAncestorOfAny(sh.PID, matchedAgents, ppidByPID, cmds) {
			name := normalizedExeBase(cmds[sh.PID].Args[0])
			if name == "" {
				name = "shell"
			}
			return fmt.Errorf("pane foreground process includes unexpected shell (%s); cannot verify %s", name, family)
		}
	}
	return nil
}

func isStoppedState(state string) bool {
	return strings.HasPrefix(state, "T") || strings.HasPrefix(state, "t")
}

func isDescendantOfAny(pid int, ancestors []int, ppidByPID map[int]int, cmds map[int]procowner.ProcCommand) bool {
	if len(ancestors) == 0 {
		return false
	}
	ancestorSet := make(map[int]bool, len(ancestors))
	for _, a := range ancestors {
		ancestorSet[a] = true
	}
	cur := pid
	for hops := 0; hops < 64 && cur > 1; hops++ {
		ppid, ok := ppidByPID[cur]
		if !ok {
			if c, found := cmds[cur]; found {
				ppid = c.PPID
			} else {
				break
			}
		}
		if ancestorSet[ppid] {
			return true
		}
		if ppid <= 1 || ppid == cur {
			break
		}
		cur = ppid
	}
	return false
}

func isAncestorOfAny(ancestorPID int, targets []int, ppidByPID map[int]int, cmds map[int]procowner.ProcCommand) bool {
	for _, target := range targets {
		pid := target
		for hops := 0; hops < 64 && pid > 1; hops++ {
			ppid, ok := ppidByPID[pid]
			if !ok {
				if c, found := cmds[pid]; found {
					ppid = c.PPID
				} else {
					break
				}
			}
			if ppid == ancestorPID {
				return true
			}
			if ppid <= 1 || ppid == pid {
				break
			}
			pid = ppid
		}
	}
	return false
}

func normalizedExeBase(arg0 string) string {
	base := filepath.Base(strings.TrimSpace(arg0))
	base = strings.TrimPrefix(base, "-")
	return strings.ToLower(base)
}

func summarizeObservedNames(names []string) string {
	seen := make(map[string]bool, len(names))
	var uniq []string
	for _, n := range names {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		uniq = append(uniq, n)
		if len(uniq) == 3 {
			break
		}
	}
	return strings.Join(uniq, ", ")
}

var knownShellNames = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ash": true,
	"ksh": true, "mksh": true, "fish": true, "csh": true, "tcsh": true,
	"nu": true, "nushell": true, "pwsh": true, "elvish": true, "xonsh": true,
}

type fgShellKind int

const (
	fgShellNone fgShellKind = iota
	fgShellInteractive
	fgShellScript
	fgShellCommandWrapper
)

// classifyShellCommand reports whether args invokes a shell and distinguishes
// interactive shells (no script and no -c, or explicit -i/--interactive),
// non-interactive script execution (`bash server.sh`), and non-interactive
// `-c` wrappers (`bash -c '...'`).
func classifyShellCommand(args []string) (name string, kind fgShellKind) {
	if len(args) == 0 {
		return "", fgShellNone
	}
	base := normalizedExeBase(args[0])
	if !knownShellNames[base] {
		return "", fgShellNone
	}
	hasCommandFlag := false
	hasInteractiveFlag := false
	hasScriptArg := false
	skipNext := false
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if skipNext {
			skipNext = false
			continue
		}
		if arg == "--" {
			if i+1 < len(args) && args[i+1] != "" && args[i+1] != "-" {
				hasScriptArg = true
			}
			break
		}
		if arg == "-" || arg == "+" {
			break
		}
		if !strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "+") {
			hasScriptArg = true
			break
		}
		if strings.HasPrefix(arg, "--") {
			switch arg {
			case "--interactive":
				hasInteractiveFlag = true
			case "--rcfile", "--init-file":
				skipNext = true
			}
			continue
		}
		if arg == "-o" || arg == "+o" {
			skipNext = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			for _, ch := range arg[1:] {
				switch ch {
				case 'c':
					hasCommandFlag = true
				case 'i':
					hasInteractiveFlag = true
				}
			}
		}
	}
	switch {
	case hasInteractiveFlag:
		return base, fgShellInteractive
	case hasCommandFlag:
		return base, fgShellCommandWrapper
	case hasScriptArg:
		return base, fgShellScript
	default:
		return base, fgShellInteractive
	}
}

func classifyOpaqueProxy(args []string) (kind, name string) {
	if len(args) == 0 {
		return "", ""
	}
	base := normalizedExeBase(args[0])
	switch base {
	case "ssh", "mosh", "mosh-client", "et":
		return "remote", base
	case "docker", "podman", "nerdctl", "kubectl":
		return "container", base
	}
	return "", ""
}

// matchesDraftAgentFamily reports whether args is a direct or runtime-hosted
// process for expectedFamily (one of session.SupportsDraftComposer's families).
func matchesDraftAgentFamily(family string, args []string) bool {
	if len(args) == 0 {
		return false
	}
	arg0 := strings.TrimSpace(args[0])
	base := normalizedExeBase(arg0)

	if directBinaryMatchesFamily(family, arg0, base) {
		return true
	}

	// JS/TS/Python runtimes executing the agent's CLI script.
	switch base {
	case "node", "nodejs", "bun", "deno":
		script := runtimeScriptArg(args[1:], false)
		return script != "" && scriptMatchesFamily(family, script)
	case "python", "python3":
		script := runtimeScriptArg(args[1:], true)
		return script != "" && scriptMatchesFamily(family, script)
	default:
		// Versioned python binaries (python3.11, python3.12, etc.).
		if strings.HasPrefix(base, "python3.") {
			script := runtimeScriptArg(args[1:], true)
			return script != "" && scriptMatchesFamily(family, script)
		}
	}
	return false
}

func directBinaryMatchesFamily(family, arg0, base string) bool {
	lowerPath := strings.ToLower(filepath.ToSlash(arg0))
	switch family {
	case "claude":
		if base == "claude" || base == "claude-code" {
			return true
		}
		// Linux native Claude Code binaries install as .../claude/versions/<semver>
		// so argv[0] basename is a version number like "2.1.92".
		if strings.Contains(lowerPath, "/claude/") && len(base) > 0 && base[0] >= '0' && base[0] <= '9' {
			return true
		}
	case "codex":
		return base == "codex" || base == "codex-cli"
	case "gemini":
		return base == "gemini" || base == "gemini-cli"
	case "pi":
		return base == "pi" || base == "pi-coding-agent"
	case "omp":
		return base == "omp" || base == "oh-my-pi"
	case "opencode", "opencode2":
		return base == "opencode"
	case "antigravity":
		return base == "agy" || base == "antigravity"
	case "devin":
		return base == "devin"
	case "cursor":
		if base == "cursor-agent" || base == "cursor" {
			return true
		}
		if base == "agent" && strings.Contains(lowerPath, "cursor") {
			return true
		}
	}
	return false
}

// runtimeScriptArg returns the script path passed to node/bun/deno/python, or
// "" when the runtime is running inline code (-e/--eval/-p/-c/-m, including
// attached forms like --eval=... or -c<code>) or an interactive REPL. This
// prevents spoofing with e.g. `node -e '...' claude` or `python3 -c<code> claude`.
func runtimeScriptArg(args []string, isPython bool) string {
	skipNext := false
	for _, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if arg == "--" {
			return ""
		}
		if arg == "" || arg == "-" {
			return ""
		}
		if !strings.HasPrefix(arg, "-") {
			if !isPython && (arg == "repl" || arg == "eval") {
				return ""
			}
			return arg
		}
		if isPython {
			if !strings.HasPrefix(arg, "--") {
				for _, ch := range arg[1:] {
					if ch == 'c' || ch == 'm' || ch == 'i' {
						return ""
					}
				}
			}
			switch arg {
			case "-W", "-X", "--check-hash-based-pycs":
				skipNext = true
			}
			continue
		}
		if strings.HasPrefix(arg, "--eval=") || strings.HasPrefix(arg, "--print=") {
			return ""
		}
		if !strings.HasPrefix(arg, "--") && len(arg) > 1 && (arg[1] == 'e' || arg[1] == 'p' || arg[1] == 'i') {
			return ""
		}
		switch arg {
		case "-e", "--eval", "-p", "--print", "-i", "--interactive":
			return ""
		case "-r", "--require", "--import", "--loader", "--experimental-loader",
			"--conditions", "-C", "--env-file", "--env-file-if-exists",
			"--max-old-space-size", "--max-semi-space-size", "--v8-pool-size",
			"--stack-size", "--inspect", "--inspect-brk", "--inspect-port",
			"--title", "--redirect-warnings", "--diagnostic-dir",
			"--heapsnapshot-signal", "--input-type", "--dns-result-order",
			"--openssl-config", "--icu-data-dir", "--heapsnapshot-near-heap-limit":
			skipNext = true
		}
	}
	return ""
}

func scriptMatchesFamily(family, script string) bool {
	lowerPath := strings.ToLower(filepath.ToSlash(strings.TrimSpace(script)))
	base := normalizedExeBase(script)
	if directBinaryMatchesFamily(family, script, base) {
		return true
	}
	switch family {
	case "claude":
		return strings.Contains(lowerPath, "/claude-code/") || strings.Contains(lowerPath, "/@anthropic-ai/claude-code/")
	case "codex":
		return strings.Contains(lowerPath, "/@openai/codex") || strings.Contains(lowerPath, "/codex-cli/")
	case "gemini":
		return strings.Contains(lowerPath, "/@google/gemini-cli") || strings.Contains(lowerPath, "/gemini-cli/")
	case "pi":
		return strings.Contains(lowerPath, "/pi-coding-agent") || strings.Contains(lowerPath, "/@mariozechner/pi")
	case "omp":
		return strings.Contains(lowerPath, "/oh-my-pi")
	case "opencode", "opencode2":
		return strings.Contains(lowerPath, "/opencode")
	case "antigravity":
		return strings.Contains(lowerPath, "/antigravity") || strings.Contains(lowerPath, "/agy")
	case "devin":
		return strings.Contains(lowerPath, "/devin")
	case "cursor":
		return strings.Contains(lowerPath, "/cursor-agent") || strings.Contains(lowerPath, "/cursor/")
	}
	return false
}
