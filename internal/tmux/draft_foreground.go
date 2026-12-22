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
// agent process for expectedFamily is in the foreground, with no interactive
// shell, remote proxy (ssh/mosh/et), container proxy (docker/podman/kubectl),
// unreadable command line, or unexpected foreground shell.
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
	}

	var (
		matchedAgents []int
		wrapperShells []procowner.ProcInfo
		observedNames []string
	)
	for _, p := range fgProcs {
		cmd, found := cmds[p.PID]
		if !found || cmd.ArgsUnknown || len(cmd.Args) == 0 {
			return fmt.Errorf("pane foreground process command line is unreadable; cannot verify %s", family)
		}
		if cmd.PPID > 0 {
			ppidByPID[p.PID] = cmd.PPID
		}
		base := normalizedExeBase(cmd.Args[0])
		if base != "" {
			observedNames = append(observedNames, base)
		}

		// Refuse any interactive shell in the foreground process group.
		if shellName, isShell, nonInteractiveWrapper := classifyShellCommand(cmd.Args); isShell {
			if !nonInteractiveWrapper {
				return fmt.Errorf("pane foreground process is interactive shell (%s), not %s", shellName, family)
			}
			wrapperShells = append(wrapperShells, p)
			continue
		}

		// Refuse opaque remote or container proxies whose inner PTY foreground
		// process cannot be verified from this host.
		if proxyKind, proxyName := classifyOpaqueProxy(cmd.Args); proxyKind != "" {
			if proxyKind == "remote" {
				return fmt.Errorf("pane foreground process is %s; cannot verify remote %s", proxyName, family)
			}
			return fmt.Errorf("pane foreground process is %s; cannot verify %s inside container", proxyName, family)
		}

		if isStoppedState(p.State) || p.IsZombie() {
			continue
		}
		if matchesDraftAgentFamily(family, cmd.Args) {
			matchedAgents = append(matchedAgents, p.PID)
		}
	}

	if len(matchedAgents) == 0 {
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

// classifyShellCommand reports whether args invokes a shell and whether it is a
// non-interactive `-c` wrapper (as opposed to an interactive shell).
func classifyShellCommand(args []string) (name string, isShell bool, nonInteractiveWrapper bool) {
	if len(args) == 0 {
		return "", false, false
	}
	base := normalizedExeBase(args[0])
	if !knownShellNames[base] {
		return "", false, false
	}
	hasCommandFlag := false
	hasInteractiveFlag := false
	for _, arg := range args[1:] {
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			if arg == "--interactive" {
				hasInteractiveFlag = true
			}
			continue
		}
		for _, ch := range arg[1:] {
			switch ch {
			case 'c':
				hasCommandFlag = true
			case 'i':
				hasInteractiveFlag = true
			}
		}
	}
	return base, true, hasCommandFlag && !hasInteractiveFlag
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
// "" when the runtime is running inline code (-e/-p/-c/-m) or an interactive
// REPL. This prevents spoofing with e.g. `node -e '...' claude`.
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
			return arg
		}
		if isPython {
			switch arg {
			case "-c", "-m", "-i":
				return ""
			case "-W", "-X", "--check-hash-based-pycs":
				skipNext = true
			}
			continue
		}
		switch arg {
		case "-e", "--eval", "-p", "--print", "-i", "--interactive", "repl", "eval":
			return ""
		case "-r", "--require", "--import", "--loader", "--conditions", "-C", "--env-file":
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
