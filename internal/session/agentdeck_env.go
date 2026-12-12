package session

import (
	"strings"

	"al.essio.dev/pkg/shellescape"
)

// agentDeckSessionEnv returns the AGENTDECK_* NAME=value pairs (raw,
// unquoted) that tell a spawned process which session it runs in. A plain
// shell session gets them at launch (interactiveShellEnv, #2817), and the
// builders using agentDeckEnvAssignments / agentDeckEnvExports put them on
// their command lines (Claude, Pi, omp, Antigravity and fork still format
// AGENTDECK_INSTANCE_ID and AGENTDECK_PROFILE directly).
//
// They must reach the process when it starts. Setting them on the tmux
// session after the pane has started (SetEnvironment, ensureProfileEnv) only
// affects processes started later, so a tool that read them at startup never
// saw them (#3451: a [tools.*] tool had neither the instance id nor the
// profile).
//
// Values are raw: the title reaches the process byte for byte (a command-line
// form quotes it; interactiveShellEnv folds it to one line for tmux).
func (i *Instance) agentDeckSessionEnv() []string {
	return i.agentDeckSessionEnvForTool(i.Tool)
}

// agentDeckSessionEnvForTool is agentDeckSessionEnv with AGENTDECK_TOOL set to
// tool instead of i.Tool. A shell session passing a codex command through
// (buildShellPassthroughCommand) reports the tool it runs, "codex", so hook
// subprocesses keyed on it still find the session.
func (i *Instance) agentDeckSessionEnvForTool(tool string) []string {
	return []string{
		"AGENTDECK_INSTANCE_ID=" + i.ID,
		"AGENTDECK_TITLE=" + i.Title,
		"AGENTDECK_TOOL=" + tool,
		"AGENTDECK_PROFILE=" + sessionProfileEnvValue(),
	}
}

// quotedEnvPairs renders NAME=value pairs as NAME='value' words. Every value
// is shell-quoted: the title is user-editable and the id comes from stored
// state, so either could carry $(...), backticks or quotes. Embedded NUL bytes
// are stripped because POSIX argv and environment strings cannot hold them.
func quotedEnvPairs(pairs []string) string {
	words := make([]string, 0, len(pairs))
	for _, kv := range pairs {
		name, value, _ := strings.Cut(kv, "=")
		value = strings.ReplaceAll(value, "\x00", "")
		words = append(words, name+"="+shellescape.Quote(value))
	}
	return strings.Join(words, " ")
}

// agentDeckEnvAssignments returns the session env as assignment words for one
// simple command ("A=1 B=2 " in front of the binary), with AGENTDECK_TOOL set
// to tool. Use it only where the next thing on the line is the one command
// that must see them; a compound line needs agentDeckEnvExports.
func (i *Instance) agentDeckEnvAssignments(tool string) string {
	return quotedEnvPairs(i.agentDeckSessionEnvForTool(tool)) + " "
}

// agentDeckEnvExports returns the session env as one export statement joined
// to what follows with "&&" ("export A=1 B=2 && "). It holds for every command
// after it on the line, so it is the form for launch lines that run several
// commands: a [tools.*] tool's capture-resume line, or a builder whose line may
// start with a warning. It goes right after buildEnvSourceCommand, whose chain
// ends in "&& ": joining with "&&" too keeps that chain whole, so a failing env
// layer still stops a launch line that is one command after the prelude. (The
// capture-resume line falls through to its fresh start after a failed
// prelude; that predates these exports and is not changed here.)
func (i *Instance) agentDeckEnvExports() string {
	return "export " + quotedEnvPairs(i.agentDeckSessionEnv()) + " && "
}
