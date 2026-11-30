package session

import (
	"strings"
	"unicode/utf8"
)

// Spawn diagnostics (the spawn-failure record, the lifecycle log, the
// ownership receipt and the spawn_died_fast log line) are written to disk and
// shown by `session show`. They must never carry the text of a prompt the
// session was started with: the Claude startup query, a replayed DeepSeek
// headless task, or a StartWithMessage prompt.
//
// The prompt is redacted where its form is known: the last argument of the
// bare launch command, before any wrapper (launch shell, user wrapper, bash
// -c, SSH, sandbox, exit tracking) re-quotes it. Every later layer may quote
// it differently, so the diagnostic copy is taken from the bare command and
// never from a wrapped one.

// spawnPromptRedactedMarker stands in for a prompt in spawn diagnostics.
const spawnPromptRedactedMarker = "'[prompt redacted]'"

// spawnPromptWithheldCommand replaces a whole command that still carries a
// prompt somewhere it could not be cut out of.
const spawnPromptWithheldCommand = "[command withheld: it carries the session prompt]"

// spawnPromptWithheldLine replaces a line of pane output or error text that
// may carry a prompt.
const spawnPromptWithheldLine = "[line withheld: it may carry the session prompt]"

// spawnPromptMinWord is the shortest prompt word that withholds a line of
// pane output on its own. Shorter words are too common to tell anything apart.
const spawnPromptMinWord = 4

// spawnPromptTexts returns the prompt texts this spawn may carry: the startup
// query, the DeepSeek headless task and any extra prompt (StartWithMessage).
func (i *Instance) spawnPromptTexts(extra ...string) []string {
	var prompts []string
	for _, p := range append([]string{i.StartupQuery, i.DeepSeekTask}, extra...) {
		if strings.TrimSpace(p) != "" {
			prompts = append(prompts, p)
		}
	}
	return prompts
}

// spawnDiagnosticCommand returns the copy of a launch command that spawn
// diagnostics may keep. bare is the agent command before prepareCommand,
// launched the command actually handed to tmux. When bare ends with a prompt
// the session carries, the diagnostic is bare with that argument replaced by
// the marker: the wrapper layers are left out because each of them re-quotes
// the prompt in its own way. Otherwise it is launched, still passed through
// the sink check (redactSpawnPromptText).
func (i *Instance) spawnDiagnosticCommand(bare, launched string, extra ...string) string {
	prompts := i.spawnPromptTexts(extra...)
	if redacted, ok := redactSpawnPromptTail(bare, prompts); ok {
		return redacted
	}
	return redactSpawnPromptCommand(launched, prompts)
}

// redactSpawnPromptText is the check every diagnostic sink runs on the
// command it persists, whatever path handed it over. A prompt standing as the
// last argument is replaced by the marker; a command that still carries a
// prompt anywhere else, in any quoting, is withheld whole.
func (i *Instance) redactSpawnPromptText(command string) string {
	return redactSpawnPromptCommand(command, i.spawnPromptTexts())
}

func redactSpawnPromptCommand(command string, prompts []string) string {
	if redacted, ok := redactSpawnPromptTail(command, prompts); ok {
		command = redacted
	}
	if strings.HasSuffix(command, " "+spawnPromptRedactedMarker) {
		// The prompt was cut out as the last argument; what is left is the
		// command around it, where a short prompt word may also appear.
		return command
	}
	for _, p := range prompts {
		if carriesSpawnPrompt(command, p) {
			return spawnPromptWithheldCommand
		}
	}
	return command
}

// redactSpawnPromptTail replaces the last shell word of command with the
// marker when its unquoted value is one of prompts (spaces around it ignored,
// so a prompt quoted with a leading space to keep it from reading as an
// option still matches).
func redactSpawnPromptTail(command string, prompts []string) (string, bool) {
	start, value, ok := lastShellWord(command)
	if !ok {
		return command, false
	}
	for _, p := range prompts {
		if strings.TrimSpace(value) == strings.TrimSpace(p) {
			return command[:start] + spawnPromptRedactedMarker, true
		}
	}
	return command, false
}

// lastShellWord parses command with POSIX shell quoting and returns where its
// last word starts and that word's unquoted value. ok is false when the
// command ends in whitespace or an open quote, or has a single word.
func lastShellWord(command string) (start int, value string, ok bool) {
	var b strings.Builder
	var quote byte
	inWord := false
	for k := 0; k < len(command); k++ {
		c := command[k]
		switch quote {
		case '\'':
			if c == '\'' {
				quote = 0
			} else {
				b.WriteByte(c)
			}
			continue
		case '"':
			switch {
			case c == '"':
				quote = 0
			case c == '\\' && k+1 < len(command) && strings.IndexByte("$`\"\\\n", command[k+1]) >= 0:
				k++
				b.WriteByte(command[k])
			default:
				b.WriteByte(c)
			}
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' {
			inWord = false
			continue
		}
		if !inWord {
			inWord = true
			start = k
			b.Reset()
		}
		switch c {
		case '\'', '"':
			quote = c
		case '\\':
			if k+1 < len(command) {
				k++
				b.WriteByte(command[k])
			}
		default:
			b.WriteByte(c)
		}
	}
	if quote != 0 || !inWord || start == 0 {
		return 0, "", false
	}
	return start, b.String(), true
}

// carriesSpawnPrompt reports whether command still holds prompt in some
// quoting. Shell escapers only rewrite quote characters, '$', '`' and '\', so
// the text between them survives every layer verbatim and in order.
// A prompt with fewer than three such characters is not checked.
func carriesSpawnPrompt(command, prompt string) bool {
	fragments := strings.FieldsFunc(prompt, func(r rune) bool {
		return strings.ContainsRune("'\"$`\\", r)
	})
	total := 0
	for _, f := range fragments {
		total += utf8.RuneCountInString(strings.TrimSpace(f))
	}
	if total < 3 {
		return false
	}
	from := 0
	for _, f := range fragments {
		if strings.TrimSpace(f) == "" {
			continue
		}
		idx := strings.Index(command[from:], f)
		if idx < 0 {
			return false
		}
		from += idx + len(f)
	}
	return true
}

// redactSpawnPromptLines withholds every line of text (captured pane output,
// an error string) that contains one of prompts, or one of its words of
// spawnPromptMinWord characters or more. A tool may echo its prompt, wrap it
// across lines or quote it, so a line is judged by the words it shares with
// the prompt rather than by the whole prompt.
func redactSpawnPromptLines(text string, prompts []string) string {
	if text == "" || len(prompts) == 0 {
		return text
	}
	var needles []string
	for _, p := range prompts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			needles = append(needles, trimmed)
		}
		for _, word := range strings.Fields(p) {
			if utf8.RuneCountInString(word) >= spawnPromptMinWord {
				needles = append(needles, word)
			}
		}
	}
	lines := strings.Split(text, "\n")
	for k, line := range lines {
		for _, needle := range needles {
			if strings.Contains(line, needle) {
				lines[k] = spawnPromptWithheldLine
				break
			}
		}
	}
	return strings.Join(lines, "\n")
}
