package session

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/shellwords"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// ShellFallback names the program a custom tool's command line runs before
// it falls back to an interactive shell (`agent; exec bash -i`), or "".
//
// A command that is itself a shell, also after setup steps (`cd x && zsh`,
// `. env; bash`), is a shell on purpose and gives "", as does anything the
// text does not show: a script that ends in a shell, for one. The input gate
// checks a custom tool only when this names a program (tmux.ForegroundShell).
func ShellFallback(command string) string {
	return shellFallback(command, 0)
}

// shellVariable is $SHELL in the spellings a command line uses for it.
var shellVariable = regexp.MustCompile(`"?(\$SHELL\b|\$\{SHELL(:?-[^}]*)?\})"?`)

func shellFallback(command string, depth int) string {
	if depth > 4 {
		return ""
	}
	command = shellVariable.ReplaceAllString(command, "sh")
	spans, ok := shellwords.CommandSpans(command)
	if !ok {
		return ""
	}
	type step struct {
		words []string
		start int
		end   int
	}
	var steps []step
	for _, span := range spans {
		words, ok := shellwords.Split(span.Text)
		if !ok {
			return ""
		}
		if words = shellwords.CommandWords(dropShellKeywords(words)); len(words) > 0 {
			steps = append(steps, step{words, span.Start, span.End})
		}
	}
	program := ""
	for i, s := range steps {
		if payload := shellPayload(s.words); payload != "" {
			if p := shellFallback(payload, depth+1); p != "" {
				return p
			}
			if endsInShell(payload, depth+1) {
				// bash -c 'zsh': the shell on purpose, one level down.
				s.words = []string{"sh"}
			}
		}
		if tmux.PromptShell(s.words) != "" {
			// After && the shell needs the step before it to have succeeded:
			// a setup step, not an agent that ended. A pipe feeds it.
			if program != "" && i > 0 {
				between := command[steps[i-1].end:s.start]
				if !strings.Contains(between, "&&") && strings.Trim(between, " \t") != "|" {
					return program
				}
			}
			return ""
		}
		if !setupCommands[filepath.Base(s.words[0])] {
			program = stepProgram(s.words)
		}
	}
	return ""
}

// endsInShell reports whether command ends up as an interactive shell
// without running a program first.
func endsInShell(command string, depth int) bool {
	if depth > 4 {
		return false
	}
	commands, ok := shellwords.Commands(shellVariable.ReplaceAllString(command, "sh"))
	if !ok || len(commands) == 0 {
		return false
	}
	words, ok := shellwords.Split(commands[len(commands)-1])
	if !ok {
		return false
	}
	words = shellwords.CommandWords(words)
	if payload := shellPayload(words); payload != "" {
		return endsInShell(payload, depth+1)
	}
	return tmux.PromptShell(words) != ""
}

// setupCommands prepare an environment; a shell after them is the tool.
var setupCommands = map[string]bool{
	"cd": true, "pushd": true, "export": true, "unset": true, "set": true, "shopt": true, "setopt": true,
	"source": true, ".": true, "eval": true, "alias": true, "umask": true, "ulimit": true, "stty": true,
	"trap": true, "true": true, ":": true, "test": true, "[": true, "[[": true, "read": true, "sleep": true,
	"echo": true, "printf": true, "cat": true, "clear": true, "tput": true, "mkdir": true, "touch": true,
	"nvm": true, "fnm": true, "pyenv": true, "rbenv": true, "conda": true, "module": true, "direnv": true,
	"mise": true, "asdf": true, "exit": true, "wait": true,
}

func dropShellKeywords(words []string) []string {
	for len(words) > 0 {
		switch words[0] {
		case "if", "then", "else", "elif", "while", "until", "do", "{", "}", "(", ")", "!", "fi", "done", "time":
			words = words[1:]
		default:
			return words
		}
	}
	return nil
}

// shellPayload is the command string of `bash -c '...'`, or "".
func shellPayload(words []string) string {
	if len(words) < 3 || tmux.PromptShell(words[:1]) == "" {
		return ""
	}
	for i, word := range words[1 : len(words)-1] {
		if !strings.HasPrefix(word, "-") {
			return ""
		}
		if !strings.HasPrefix(word, "--") && strings.HasSuffix(word, "c") {
			return words[i+2]
		}
	}
	return ""
}

// stepProgram is the base name of the program, or of the script an
// interpreter runs.
func stepProgram(words []string) string {
	name := filepath.Base(words[0])
	if payload := shellPayload(words); payload != "" {
		if commands, ok := shellwords.Commands(payload); ok {
			for _, c := range commands {
				if inner, ok := shellwords.Split(c); ok {
					if inner = shellwords.CommandWords(dropShellKeywords(inner)); len(inner) > 0 && !setupCommands[filepath.Base(inner[0])] {
						return filepath.Base(inner[0])
					}
				}
			}
		}
	}
	switch {
	case name == "node", name == "bun", name == "deno", strings.HasPrefix(name, "python"), tmux.PromptShell(words[:1]) != "":
		for _, word := range words[1:] {
			if !strings.HasPrefix(word, "-") && word != "run" {
				return filepath.Base(word)
			}
		}
	}
	return name
}

// shellFallbackProgram is ShellFallback of the command this session runs.
// Only a tool without a known composer needs it: any other agent is
// recognized by its family's name. A built-in one (hermes, crush) is launched
// by its own name, and only exit_to_shell leaves a shell behind it.
func (i *Instance) shellFallbackProgram() string {
	def := GetToolDef(i.Tool)
	if def == nil && i.Tool != "" && i.Tool != "shell" {
		return i.Tool
	}
	if def == nil || i.IsSSH() || i.IsSandboxed() {
		return ""
	}
	command := i.Command
	if command == "" || command == i.Tool {
		command = def.Command
	}
	wrapped, err := i.applyWrapper(command)
	if err != nil {
		return ""
	}
	return ShellFallback(wrapped)
}

// hostPrograms start other programs, so their name says nothing about which.
var hostPrograms = map[string]bool{
	"node": true, "nodejs": true, "bun": true, "deno": true, "python": true, "python3": true, "npx": true, "npm": true,
	"uv": true, "uvx": true, "docker": true, "podman": true, "kubectl": true, "ssh": true, "mosh": true, "script": true,
	"tmux": true, "nvim": true, "vim": true, "make": true, "nix": true, "nix-shell": true, "time": true, "timeout": true,
}

// agentPrograms are the names this session's agent runs under besides its
// family's: a custom tool's own name and the program in the configured
// command. They let an agent with another name be recognized once a shell
// stands behind it (tmux.Session.SetAgentPrograms).
func (i *Instance) agentPrograms() []string {
	if i.Tool == "" || i.Tool == "shell" {
		return nil
	}
	commands := []string{i.Command}
	names := []string{i.Tool}
	if def := GetToolDef(i.Tool); def != nil {
		commands = append(commands, def.Command)
	} else {
		commands = append(commands, GetToolCommand(i.Tool))
	}
	for _, command := range commands {
		names = append(names, commandProgram(command, 0))
	}
	var programs []string
	for _, name := range names {
		if name != "" && !hostPrograms[name] && !slices.Contains(programs, name) && tmux.PromptShell([]string{name}) == "" {
			programs = append(programs, name)
		}
	}
	return programs
}

// commandProgram is the last program a command line runs, a leftover shell
// aside. The ones before it set the agent up (`git status; claude`): seen in
// front of a shell later, they are not the agent.
func commandProgram(command string, depth int) string {
	commands, ok := shellwords.Commands(shellVariable.ReplaceAllString(command, "sh"))
	if !ok || depth > 4 {
		return ""
	}
	program := ""
	for _, c := range commands {
		words, ok := shellwords.Split(c)
		if !ok {
			continue
		}
		words = shellwords.CommandWords(dropShellKeywords(words))
		if len(words) == 0 || setupCommands[filepath.Base(words[0])] {
			continue
		}
		if payload := shellPayload(words); payload != "" {
			if inner := commandProgram(payload, depth+1); inner != "" {
				program = inner
			}
		} else if tmux.PromptShell(words) == "" {
			program = stepProgram(words)
		}
	}
	return program
}

// exitToShellOverSSH: exit_to_shell is on, but an ssh session gets no
// leftover shell, because this host could not tell it from the agent.
func (i *Instance) exitToShellOverSSH() bool {
	return i.IsSSH() && !i.IsSandboxed() && i.exitToShellEnabled() && isBuiltinAgentTool(i.Tool)
}

// SpawnWarning is what a successful start or restart should tell the user.
func (i *Instance) SpawnWarning() string {
	i.mu.RLock()
	warning := strings.TrimSpace(i.conductorRecoveryWarning + "\n" + i.firstMessageWarning)
	i.mu.RUnlock()
	if i.exitToShellOverSSH() {
		warning = strings.TrimSpace(warning + "\n" + "exit_to_shell does not apply over ssh: when the agent ends, this session ends")
	}
	return warning
}
