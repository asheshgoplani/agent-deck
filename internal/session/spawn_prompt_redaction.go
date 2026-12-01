package session

import (
	"errors"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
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
//
// The markers that go inside a command (this one and spawnPromptCutMarker)
// have no spaces or shell delimiters, so a marker standing inside a word is
// still part of that word to anything that reads the command as shell words.
// The placeholders below that replace a whole command, line or text are never
// put inside one.
const spawnPromptRedactedMarker = "'[prompt-redacted]'"

// spawnPromptCutMarker stands in for a prompt cut out of the middle of a
// command, inside whatever quoting it had there.
const spawnPromptCutMarker = "[prompt-redacted]"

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

// The prompt check reads every line of a text in several forms and turns each
// prompt into every run of its letters, so its work grows with the size of
// both. These limits bound it. A text, command or prompt past them is not
// checked at all: the text or command is replaced whole with a fixed
// placeholder, so nothing unchecked is ever kept. A pane snapshot or an error
// string of ordinary size is far below them.
const (
	// spawnPromptMaxTextBytes and spawnPromptMaxTextLines bound a text
	// (pane snapshot, error string, log text) before it is folded.
	spawnPromptMaxTextBytes = 256 << 10
	spawnPromptMaxTextLines = 4096
	// spawnPromptMaxCommandBytes bounds a command before it is parsed and cut.
	// It is larger than a prompt may be, since a command carries its prompt.
	spawnPromptMaxCommandBytes = 512 << 10
	// spawnPromptMaxPromptBytes bounds each prompt, and so the number of its
	// runs (at most one per letter or digit).
	spawnPromptMaxPromptBytes = 64 << 10
	// spawnPromptMaxCutWork bounds the bytes compared while cutting prompts
	// out of one command (every place a prompt may start costs its length).
	spawnPromptMaxCutWork = 64 << 20
)

// spawnPromptTooLargeText replaces a text (error string, log text) too large
// to check for a prompt.
const spawnPromptTooLargeText = "[text withheld: too large to check]"

// spawnPromptTooLargePaneOutput replaces a pane snapshot too large to check.
const spawnPromptTooLargePaneOutput = "[pane output withheld: too large to check]"

// spawnPromptTooLargeCommand replaces a command too large to check.
const spawnPromptTooLargeCommand = "[command withheld: too large to check]"

// spawnPromptsTooLarge reports whether any of prompts is past the size the
// check can afford to compare text against.
func spawnPromptsTooLarge(prompts []string) bool {
	for _, p := range prompts {
		if len(p) > spawnPromptMaxPromptBytes {
			return true
		}
	}
	return false
}

// spawnPromptTextTooLarge reports whether text, or any of prompts, is past
// the size the line check can afford.
func spawnPromptTextTooLarge(text string, prompts []string) bool {
	if len(text) > spawnPromptMaxTextBytes || spawnPromptsTooLarge(prompts) {
		return true
	}
	return strings.Count(text, "\n") >= spawnPromptMaxTextLines
}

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
// the prompt in its own way. Otherwise it is launched. Either way the result
// is passed through redactSpawnPromptCommand, the check every sink that
// persists a command runs.
func (i *Instance) spawnDiagnosticCommand(bare, launched string, extra ...string) string {
	prompts := i.spawnPromptTexts(extra...)
	if _, ok := redactSpawnPromptTail(bare, prompts); ok {
		return redactSpawnPromptCommand(bare, prompts)
	}
	return redactSpawnPromptCommand(launched, prompts)
}

// armTmuxDiagnosticRedaction makes the tmux layer pass every log line Start and
// RespawnPane write with a path, an error, launcher output or the respawn
// command through redactSpawnPromptLines with this spawn's prompts. It runs
// right before each tmux Start and RespawnPane.
func (i *Instance) armTmuxDiagnosticRedaction(extra ...string) {
	if i.tmuxSession == nil {
		return
	}
	prompts := i.spawnPromptTexts(extra...)
	if len(prompts) == 0 {
		i.tmuxSession.DiagnosticRedactor = nil
		return
	}
	i.tmuxSession.DiagnosticRedactor = func(text string) string {
		return redactSpawnPromptLines(text, prompts)
	}
}

// spawnPromptError is err with every line of its text that may carry one of
// this spawn's prompts withheld (redactSpawnPromptError), for an error a
// failed spawn returns: callers log it, write it to a switch journal or show
// it, so it is a diagnostic like the record. errors.Is answers as it did for
// err.
func (i *Instance) spawnPromptError(err error, extra ...string) error {
	return redactSpawnPromptError(err, i.spawnPromptTexts(extra...))
}

// spawnPromptErrorText is err's text with every line that may carry one of
// this spawn's prompts withheld, for log lines that report a spawn error.
func (i *Instance) spawnPromptErrorText(err error, extra ...string) string {
	return redactSpawnPromptLines(err.Error(), i.spawnPromptTexts(extra...))
}

// redactSpawnPromptError returns err with every line of its text that may
// carry one of prompts withheld (and credential values redacted), for sinks
// that persist error text. errors.Is answers as it did for err, and errors.As
// reaches the typed causes that carry no prompt (spawnPromptRedactedError).
// err itself comes back only when nothing was changed and no error its chain
// unwraps to carries a prompt either.
func redactSpawnPromptError(err error, prompts []string) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	redacted := redactSpawnPromptLines(text, prompts)
	if redacted == text && spawnPromptChainClean(err, prompts) {
		return err
	}
	return &spawnPromptRedactedError{text: redacted, err: err, prompts: prompts}
}

// spawnPromptMaxChainErrors bounds how many errors of a chain
// spawnPromptChainClean reads. A longer chain counts as carrying a prompt.
const spawnPromptMaxChainErrors = 64

// spawnPromptChainClean reports whether neither err nor any error its chain
// unwraps to (Unwrap() error and Unwrap() []error) has a text that carries
// one of prompts, as the line check reads it.
func spawnPromptChainClean(err error, prompts []string) bool {
	if len(prompts) == 0 {
		return true
	}
	queue := []error{err}
	for seen := 0; len(queue) > 0; seen++ {
		if seen >= spawnPromptMaxChainErrors {
			return false
		}
		e := queue[0]
		queue = queue[1:]
		if e == nil {
			continue
		}
		text := e.Error()
		if withholdSpawnPromptLines(text, prompts, spawnPromptTooLargeText) != text {
			return false
		}
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			queue = append(queue, u.Unwrap())
		case interface{ Unwrap() []error }:
			queue = append(queue, u.Unwrap()...)
		}
	}
	return true
}

// spawnPromptRedactedError is an error whose text had prompt lines withheld.
// It has no Unwrap: the error it stands for quotes the prompt, and a caller
// that prints an unwrapped cause would print it. Is asks the original chain
// instead, which answers with a bool and hands no error text out.
//
// As asks the original chain too, but hands the typed cause it finds out only
// when that cause's text, and the text of every error it unwraps to, carries
// none of the prompts (spawnPromptChainClean); otherwise it reports false and
// leaves target zeroed. What As cannot see is a field of the cause that is in
// neither its text nor its chain (a struct field the caller reads directly):
// such a field is outside this check.
type spawnPromptRedactedError struct {
	text    string
	err     error
	prompts []string
}

func (e *spawnPromptRedactedError) Error() string { return e.text }

// Is reports whether the original error's chain matches target.
func (e *spawnPromptRedactedError) Is(target error) bool { return errors.Is(e.err, target) }

// As finds the first error in the original chain that matches target, as
// errors.As does, and sets target to it only when it carries no prompt.
func (e *spawnPromptRedactedError) As(target any) bool {
	if !errors.As(e.err, target) {
		return false
	}
	v := reflect.ValueOf(target).Elem()
	if found, ok := v.Interface().(error); ok && spawnPromptChainClean(found, e.prompts) {
		return true
	}
	v.Set(reflect.Zero(v.Type()))
	return false
}

// redactSpawnPromptCommand is the check every sink that persists a command
// runs, whatever path handed the command over. A prompt standing as the last
// argument is replaced by the marker, and every other place a prompt stands,
// in any shell quoting, is cut out where it is (cutSpawnPromptOccurrences).
// A command that still carries a long prompt in order after that (spread in
// a way the cut does not recognise) is withheld whole.
//
// A command or prompt past the size limits, or a cut that runs out of its
// work budget, gives spawnPromptTooLargeCommand instead.
//
// Credential values (redactSpawnFailureDiagnostic) are redacted first, before
// the size limit and the prompt cut, so every caller gets them redacted whole.
func redactSpawnPromptCommand(command string, prompts []string) string {
	// Credential values go first, while each value is still whole: a prompt
	// can be a word inside one ("test" in sk_test_...), and cutting it out
	// first would split the value where the credential redaction reads it.
	command = redactSpawnFailureDiagnostic(command)
	if command == "" || len(prompts) == 0 {
		return command
	}
	prompts = spawnPromptCredentialForms(prompts)
	if len(command) > spawnPromptMaxCommandBytes || spawnPromptsTooLarge(prompts) {
		return spawnPromptTooLargeCommand
	}
	redacted, _ := redactSpawnPromptTail(command, prompts)
	redacted, ok := cutSpawnPromptOccurrences(redacted, prompts)
	if !ok {
		return spawnPromptTooLargeCommand
	}
	for _, p := range prompts {
		// A prompt shorter than spawnPromptMinRun letters and digits is not
		// looked for this way: its pieces turn up in order in most commands
		// ("exec"), and the cut above already found it wherever it stands.
		if spawnPromptFoldedLen(p) < spawnPromptMinRun {
			continue
		}
		if carriesSpawnPrompt(redacted, p) {
			return spawnPromptWithheldCommand
		}
	}
	return redacted
}

// cutSpawnPromptOccurrences replaces every place one of prompts stands in
// command with spawnPromptCutMarker. Shell quoting only adds or rewrites
// quote characters, '$', '`' and '\' (and spells line breaks as \n), so the
// command and each prompt are compared with those taken out
// (spawnPromptShellSkeleton). A prompt that starts or ends with a letter or
// digit must not continue a longer word there, so a short prompt ("ok") is
// not cut out of the words that contain it ("token"). Markers already in the
// command are left alone. ok is false when the places a prompt may start cost
// more than spawnPromptMaxCutWork bytes to compare: the cut stopped there.
func cutSpawnPromptOccurrences(command string, prompts []string) (string, bool) {
	skel, starts, ends := spawnPromptShellSkeleton(command)
	type span struct{ from, to int }
	var protected []span
	for from := 0; ; {
		k := strings.Index(command[from:], spawnPromptCutMarker)
		if k < 0 {
			break
		}
		protected = append(protected, span{from + k, from + k + len(spawnPromptCutMarker)})
		from += k + len(spawnPromptCutMarker)
	}
	var cuts []span
	work := 0
	for _, p := range prompts {
		needle, _, _ := spawnPromptShellSkeleton(p)
		needle = strings.TrimSpace(needle)
		if needle == "" {
			continue
		}
		first, _ := utf8.DecodeRuneInString(needle)
		last, _ := utf8.DecodeLastRuneInString(needle)
		for from := 0; from < len(skel); {
			k := strings.Index(skel[from:], needle)
			if k < 0 {
				break
			}
			k += from
			end := k + len(needle)
			from = k + 1
			if work += len(needle); work > spawnPromptMaxCutWork {
				return command, false
			}
			if isSpawnPromptWordRune(first) && k > 0 {
				if before, _ := utf8.DecodeLastRuneInString(skel[:k]); isSpawnPromptWordRune(before) {
					continue
				}
			}
			if isSpawnPromptWordRune(last) && end < len(skel) {
				if after, _ := utf8.DecodeRuneInString(skel[end:]); isSpawnPromptWordRune(after) {
					continue
				}
			}
			cut := span{starts[k], ends[end-1]}
			overlaps := false
			for _, pr := range protected {
				if cut.from < pr.to && pr.from < cut.to {
					overlaps = true
					break
				}
			}
			if !overlaps {
				cuts = append(cuts, cut)
			}
		}
	}
	if len(cuts) == 0 {
		return command, true
	}
	sort.Slice(cuts, func(a, b int) bool { return cuts[a].from < cuts[b].from })
	var b strings.Builder
	at := 0
	for _, c := range cuts {
		if c.to <= at {
			continue
		}
		if c.from < at {
			c.from = at
		} else {
			b.WriteString(command[at:c.from])
			b.WriteString(spawnPromptCutMarker)
		}
		at = c.to
	}
	b.WriteString(command[at:])
	return b.String(), true
}

// spawnPromptShellSkeleton returns s without the characters shell quoting
// adds or rewrites (quote characters, '$', '`', '\'), with line breaks and
// tabs, raw or spelled \n, \t, \r, read as spaces and runs of spaces read as
// one. starts and ends give, for each byte of the skeleton, the span of s it
// came from.
func spawnPromptShellSkeleton(s string) (skel string, starts, ends []int) {
	var b []byte
	emit := func(c byte, from, to int) {
		if c == ' ' && len(b) > 0 && b[len(b)-1] == ' ' {
			ends[len(ends)-1] = to
			return
		}
		b = append(b, c)
		starts = append(starts, from)
		ends = append(ends, to)
	}
	for k := 0; k < len(s); k++ {
		switch c := s[k]; c {
		case '\'', '"', '`', '$':
		case '\\':
			if k+1 < len(s) && strings.IndexByte("ntr", s[k+1]) >= 0 {
				emit(' ', k, k+2)
				k++
			}
		case '\n', '\t', '\r', ' ':
			emit(' ', k, k+1)
		default:
			emit(c, k, k+1)
		}
	}
	return string(b), starts, ends
}

// isSpawnPromptWordRune reports whether r is a letter or a digit.
func isSpawnPromptWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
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
// case, put punctuation around its words, number or letter each row, decompose
// its accents, or print it escaped (\n, \uXXXX, %XX). So each line is read in
// several forms (spawnPromptLineViews), and in each the text and every prompt
// are compared as their letters and digits only, NFKD-normalised and
// lower-cased, with line breaks and everything else dropped (terminal escape
// sequences too, see stripSpawnPromptTerminalEscapes). Every run of
// spawnPromptMinRun such characters of a prompt found in the text withholds
// each line the run touches. A shorter prompt is matched whole, and only where
// it starts and ends a word, so a one-word prompt ("ok") does not withhold the
// lines of the words that contain it ("token"). A prompt with no letters or
// digits withholds the lines that contain it whole.
//
// A text or prompt past the size limits is not read at all: the whole text
// comes back as spawnPromptTooLargeText.
func redactSpawnPromptLines(text string, prompts []string) string {
	return redactSpawnPromptLinesOr(text, prompts, spawnPromptTooLargeText)
}

// redactSpawnPromptPaneOutput is redactSpawnPromptLines for a pane snapshot:
// one too large to check comes back as spawnPromptTooLargePaneOutput.
func redactSpawnPromptPaneOutput(snapshot string, prompts []string) string {
	return redactSpawnPromptLinesOr(snapshot, prompts, spawnPromptTooLargePaneOutput)
}

// redactSpawnPromptLinesOr is redactSpawnPromptLines with tooLarge as what a
// text past the size limits is replaced with.
//
// Credential values (redactSpawnFailureDiagnostic) are redacted first, before
// the size limit and the line check, so every caller gets them redacted.
func redactSpawnPromptLinesOr(text string, prompts []string, tooLarge string) string {
	text = redactSpawnFailureDiagnostic(text)
	if text == "" || len(prompts) == 0 {
		return text
	}
	return withholdSpawnPromptLines(text, spawnPromptCredentialForms(prompts), tooLarge)
}

// spawnPromptCredentialForms returns prompts, each followed by its form with
// credential values redacted when that differs. A text that had its
// credential values redacted carries a prompt holding one only in that form.
func spawnPromptCredentialForms(prompts []string) []string {
	forms := make([]string, 0, len(prompts))
	for _, p := range prompts {
		forms = append(forms, p)
		if r := redactSpawnFailureDiagnostic(p); r != p && strings.TrimSpace(r) != "" {
			forms = append(forms, r)
		}
	}
	return forms
}

// withholdSpawnPromptLines is the line check of redactSpawnPromptLinesOr on
// text as it is, with no credential redaction.
func withholdSpawnPromptLines(text string, prompts []string, tooLarge string) string {
	if text == "" || len(prompts) == 0 {
		return text
	}
	if spawnPromptTextTooLarge(text, prompts) {
		return tooLarge
	}
	lines := strings.Split(text, "\n")
	withheld := make([]bool, len(lines))

	type matcher struct {
		run   int
		whole bool
		runs  map[string]struct{}
	}
	var matchers []matcher
	for _, p := range prompts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		var folded []rune
		for _, r := range norm.NFKD.String(trimmed) {
			if f, ok := spawnPromptFold(r); ok {
				folded = append(folded, f)
			}
		}
		if len(folded) == 0 {
			for k, line := range lines {
				if strings.Contains(line, trimmed) || strings.Contains(stripSpawnPromptTerminalEscapes(line), trimmed) {
					withheld[k] = true
				}
			}
			continue
		}
		m := matcher{run: spawnPromptMinRun, runs: make(map[string]struct{})}
		if len(folded) < m.run {
			m.run = len(folded)
			m.whole = true
		}
		for k := 0; k+m.run <= len(folded); k++ {
			m.runs[string(folded[k:k+m.run])] = struct{}{}
		}
		matchers = append(matchers, m)
	}

	// Each view is read twice: as it is, and with terminal escape sequences
	// and control characters taken out before and after it, so colour codes
	// or links between the words of an echo (capture-pane -e keeps them) do
	// not split the prompt. The first reading still sees the text inside an
	// escape sequence (a window title, a link target).
	var views []func(string) string
	for _, view := range spawnPromptLineViews {
		view := view
		views = append(views, view, func(line string) string {
			return stripSpawnPromptTerminalEscapes(view(stripSpawnPromptTerminalEscapes(line)))
		})
	}
	for _, view := range views {
		st := foldSpawnPromptLines(lines, view)
		for _, m := range matchers {
			for k := 0; k+m.run <= len(st.runes); k++ {
				if m.whole && (!st.wordStart[k] || !st.wordEnd[k+m.run-1]) {
					continue
				}
				if _, ok := m.runs[string(st.runes[k:k+m.run])]; ok {
					for l := st.lineOf[k]; l <= st.lineOf[k+m.run-1]; l++ {
						withheld[l] = true
					}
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

// spawnPromptLineViews are the forms each line of pane output or error text
// is read in: as printed, with backslash escapes decoded, with percent
// escapes decoded, and the first two again without a short leading gutter
// (a row number or letter a tool puts in front of each wrapped row).
var spawnPromptLineViews = []func(string) string{
	func(line string) string { return line },
	unescapeSpawnPromptBackslashes,
	unescapeSpawnPromptPercents,
	stripSpawnPromptGutter,
	func(line string) string { return stripSpawnPromptGutter(unescapeSpawnPromptBackslashes(line)) },
}

// spawnPromptFoldedLines is the letters and digits of a text, folded, each
// with the line it came from and whether it starts or ends a word.
type spawnPromptFoldedLines struct {
	runes     []rune
	lineOf    []int
	wordStart []bool
	wordEnd   []bool
}

func foldSpawnPromptLines(lines []string, view func(string) string) spawnPromptFoldedLines {
	var st spawnPromptFoldedLines
	for k, line := range lines {
		inWord := false
		for _, r := range norm.NFKD.String(view(line)) {
			if unicode.Is(unicode.M, r) {
				// A combining mark belongs to the letter before it.
				continue
			}
			folded, ok := spawnPromptFold(r)
			if !ok {
				if inWord {
					st.wordEnd[len(st.wordEnd)-1] = true
				}
				inWord = false
				continue
			}
			st.runes = append(st.runes, folded)
			st.lineOf = append(st.lineOf, k)
			st.wordStart = append(st.wordStart, !inWord)
			st.wordEnd = append(st.wordEnd, false)
			inWord = true
		}
		if inWord {
			st.wordEnd[len(st.wordEnd)-1] = true
		}
	}
	return st
}

// stripSpawnPromptTerminalEscapes returns line as a terminal shows it: CSI
// sequences (colours, cursor moves; ESC [ or 8-bit CSI), OSC, DCS, SOS, PM and
// APC strings (to BEL, ST or the end of the line), other two-byte ESC
// sequences are taken out, and every other C0 or C1 control character except
// tab reads as a space. A sequence cut off by the end of the line is taken out
// to that end.
func stripSpawnPromptTerminalEscapes(line string) string {
	isString := func(r rune) bool {
		// OSC, DCS, SOS, PM, APC: their 7-bit final after ESC.
		return r == ']' || r == 'P' || r == 'X' || r == '^' || r == '_'
	}
	if !strings.ContainsFunc(line, func(r rune) bool {
		return (r < 0x20 && r != '\t') || (r >= 0x7f && r <= 0x9f)
	}) {
		return line
	}
	rs := []rune(line)
	var b strings.Builder
	skipCSI := func(k int) int {
		for k < len(rs) && rs[k] >= 0x20 && rs[k] <= 0x3f {
			k++
		}
		if k < len(rs) && rs[k] >= 0x40 && rs[k] <= 0x7e {
			k++
		}
		return k
	}
	skipString := func(k int) int {
		for k < len(rs) {
			switch {
			case rs[k] == 0x07 || rs[k] == 0x9c:
				return k + 1
			case rs[k] == 0x1b && k+1 < len(rs) && rs[k+1] == '\\':
				return k + 2
			case rs[k] == 0x1b:
				return k
			}
			k++
		}
		return k
	}
	for k := 0; k < len(rs); {
		r := rs[k]
		switch {
		case r == 0x1b:
			k++
			switch {
			case k >= len(rs):
			case rs[k] == '[':
				k = skipCSI(k + 1)
			case isString(rs[k]):
				k = skipString(k + 1)
			default:
				for k < len(rs) && rs[k] >= 0x20 && rs[k] <= 0x2f {
					k++
				}
				if k < len(rs) && rs[k] >= 0x30 && rs[k] <= 0x7e {
					k++
				}
			}
		case r == 0x9b:
			k = skipCSI(k + 1)
		case r == 0x90 || r == 0x98 || r == 0x9d || r == 0x9e || r == 0x9f:
			k = skipString(k + 1)
		case (r < 0x20 && r != '\t') || (r >= 0x7f && r <= 0x9f):
			// A lone control (CR, BS, SO...) reads as a word break.
			b.WriteByte(' ')
			k++
		default:
			b.WriteRune(r)
			k++
		}
	}
	return b.String()
}

// stripSpawnPromptGutter takes a leading gutter off line: up to 6 letters or
// digits followed by something else ("12 ", "a) ", " 9 | ").
func stripSpawnPromptGutter(line string) string {
	rest := strings.TrimLeft(line, " \t")
	n := 0
	k := 0
	for k < len(rest) {
		r, size := utf8.DecodeRuneInString(rest[k:])
		if !isSpawnPromptWordRune(r) {
			break
		}
		n++
		k += size
	}
	if n == 0 || n > 6 || k == len(rest) {
		return line
	}
	return rest[k:]
}

// unescapeSpawnPromptBackslashes decodes the backslash escapes of Go, JSON,
// Python and C string literals in line: \n, \t and the like read as a space,
// \uXXXX (with UTF-16 surrogate pairs), \UXXXXXXXX, \xHH and octal bytes
// (UTF-8 when they form it), and any other escaped character as itself.
func unescapeSpawnPromptBackslashes(line string) string {
	if !strings.Contains(line, `\`) {
		return line
	}
	var b strings.Builder
	var pending []byte
	flush := func() {
		if len(pending) == 0 {
			return
		}
		if utf8.Valid(pending) {
			b.Write(pending)
		} else {
			for _, c := range pending {
				b.WriteRune(rune(c))
			}
		}
		pending = pending[:0]
	}
	hexAt := func(k, n int) (rune, bool) {
		if k+n > len(line) {
			return 0, false
		}
		v, err := strconv.ParseUint(line[k:k+n], 16, 32)
		return rune(v), err == nil
	}
	for k := 0; k < len(line); {
		if line[k] != '\\' || k+1 >= len(line) {
			flush()
			b.WriteByte(line[k])
			k++
			continue
		}
		c := line[k+1]
		switch {
		case strings.IndexByte("abfnrtv", c) >= 0:
			flush()
			b.WriteByte(' ')
			k += 2
		case c == 'x':
			if v, ok := hexAt(k+2, 2); ok {
				pending = append(pending, byte(v))
				k += 4
				continue
			}
			flush()
			b.WriteByte(c)
			k += 2
		case c == 'u' || c == 'U':
			n := 4
			if c == 'U' {
				n = 8
			}
			v, ok := hexAt(k+2, n)
			if !ok {
				flush()
				b.WriteByte(c)
				k += 2
				continue
			}
			k += 2 + n
			if utf16.IsSurrogate(v) && k+6 <= len(line) && line[k] == '\\' && line[k+1] == 'u' {
				if lo, ok := hexAt(k+2, 4); ok {
					if pair := utf16.DecodeRune(v, lo); pair != utf8.RuneError {
						v = pair
						k += 6
					}
				}
			}
			flush()
			b.WriteRune(v)
		case c >= '0' && c <= '7':
			end := k + 1
			for end < len(line) && end < k+4 && line[end] >= '0' && line[end] <= '7' {
				end++
			}
			v, _ := strconv.ParseUint(line[k+1:end], 8, 16)
			pending = append(pending, byte(v))
			k = end
		default:
			flush()
			b.WriteByte(c)
			k += 2
		}
	}
	flush()
	return b.String()
}

// unescapeSpawnPromptPercents decodes the percent escapes of URL encoding in
// line, with '+' read as a space. Malformed escapes are kept as they are.
func unescapeSpawnPromptPercents(line string) string {
	if !strings.ContainsAny(line, "%+") {
		return line
	}
	var b []byte
	for k := 0; k < len(line); k++ {
		switch c := line[k]; {
		case c == '+':
			b = append(b, ' ')
		case c == '%' && k+2 < len(line):
			if v, err := strconv.ParseUint(line[k+1:k+3], 16, 8); err == nil {
				b = append(b, byte(v))
				k += 2
				continue
			}
			b = append(b, c)
		default:
			b = append(b, c)
		}
	}
	return string(b)
}

// spawnPromptFold returns r lower-cased when it is a letter or a digit.
func spawnPromptFold(r rune) (rune, bool) {
	if isSpawnPromptWordRune(r) {
		return unicode.ToLower(r), true
	}
	return 0, false
}
