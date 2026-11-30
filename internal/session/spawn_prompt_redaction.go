package session

import (
	"strings"
	"unicode"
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

// spawnPromptMinRun is how many letters and digits of a prompt, in a row,
// withhold the lines of pane output or error text they appear on. A prompt
// shorter than this is matched whole. Shorter runs (single common words) are
// shared with ordinary error lines too often to tell anything apart.
const spawnPromptMinRun = 12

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

// redactSpawnPromptError returns err with every line of its text that may
// carry one of prompts withheld, for sinks that persist error text. The chain
// is kept, so errors.Is and errors.As answer as they did for err. err itself
// comes back when nothing was withheld.
func redactSpawnPromptError(err error, prompts []string) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	redacted := redactSpawnPromptLines(text, prompts)
	if redacted == text {
		return err
	}
	return &spawnPromptRedactedError{text: redacted, err: err}
}

type spawnPromptRedactedError struct {
	text string
	err  error
}

func (e *spawnPromptRedactedError) Error() string { return e.text }
func (e *spawnPromptRedactedError) Unwrap() error { return e.err }

func redactSpawnPromptCommand(command string, prompts []string) string {
	redacted, cut := redactSpawnPromptTail(command, prompts)
	// A command a diagnostic path already cut the prompt from ends with the
	// marker; it is checked the same way as one cut here.
	cut = cut || strings.HasSuffix(redacted, " "+spawnPromptRedactedMarker)
	rest := command
	if cut {
		// What is left around the cut must not hold another copy (an option
		// value carrying the same prompt). A prompt shorter than
		// spawnPromptMinRun letters and digits is not looked for there: it
		// is as likely to be a word of the command itself ("exec").
		rest = strings.TrimSuffix(redacted, spawnPromptRedactedMarker)
	}
	for _, p := range prompts {
		if cut && spawnPromptFoldedLen(p) < spawnPromptMinRun {
			continue
		}
		if carriesSpawnPrompt(rest, p) {
			return spawnPromptWithheldCommand
		}
	}
	return redacted
}

// spawnPromptFoldedLen counts the letters and digits of prompt.
func spawnPromptFoldedLen(prompt string) int {
	n := 0
	for _, r := range prompt {
		if _, ok := spawnPromptFold(r); ok {
			n++
		}
	}
	return n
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
// an error string) that holds part of one of prompts. A tool may echo its
// prompt wrapped across lines (capture-pane does not join them), change its
// case or put punctuation around its words, so the text and each prompt are
// compared as their letters and digits only, lower-cased, with line breaks
// and everything else dropped. Every run of spawnPromptMinRun such characters
// of a prompt (the whole prompt when it is shorter) found in the text
// withholds each line the run touches. A prompt with no letters or digits
// withholds the lines that contain it whole.
func redactSpawnPromptLines(text string, prompts []string) string {
	if text == "" || len(prompts) == 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	withheld := make([]bool, len(lines))

	// The text's letters and digits, each with the line it came from.
	var stream []rune
	var lineOf []int
	for k, line := range lines {
		for _, r := range line {
			if folded, ok := spawnPromptFold(r); ok {
				stream = append(stream, folded)
				lineOf = append(lineOf, k)
			}
		}
	}

	for _, p := range prompts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		var folded []rune
		for _, r := range trimmed {
			if f, ok := spawnPromptFold(r); ok {
				folded = append(folded, f)
			}
		}
		if len(folded) == 0 {
			for k, line := range lines {
				if strings.Contains(line, trimmed) {
					withheld[k] = true
				}
			}
			continue
		}
		run := spawnPromptMinRun
		if len(folded) < run {
			run = len(folded)
		}
		runs := make(map[string]struct{}, len(folded)-run+1)
		for k := 0; k+run <= len(folded); k++ {
			runs[string(folded[k:k+run])] = struct{}{}
		}
		for k := 0; k+run <= len(stream); k++ {
			if _, ok := runs[string(stream[k:k+run])]; ok {
				for l := lineOf[k]; l <= lineOf[k+run-1]; l++ {
					withheld[l] = true
				}
			}
		}
	}

	for k := range lines {
		if withheld[k] {
			lines[k] = spawnPromptWithheldLine
		}
	}
	return strings.Join(lines, "\n")
}

// spawnPromptFold returns r lower-cased when it is a letter or a digit.
func spawnPromptFold(r rune) (rune, bool) {
	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		return unicode.ToLower(r), true
	}
	return 0, false
}
