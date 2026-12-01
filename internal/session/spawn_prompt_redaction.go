package session

import (
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// Spawn diagnostics (the spawn-failure record, the lifecycle log, the
// ownership receipt and the spawn_died_fast log line) are written to disk and
// shown by `session show`. They must never carry the text of a prompt the
// session was started with: the Claude startup query, a replayed DeepSeek
// headless task, or a StartWithMessage prompt.
//
// When a session carries any prompt, the launch command is not kept in any of
// these diagnostics: every sink stores spawnPromptWithheldCommand instead.
// The prompt is re-quoted differently by every wrapper (launch shell, user
// wrapper, bash -c, SSH, sandbox, exit tracking), and a prompt that holds a
// credential value or a word of the command cannot be cut out of it without
// leaving pieces behind. A session with no prompt keeps its command with its
// credential values redacted (redactSpawnFailureDiagnostic).

// spawnPromptWithheldCommand replaces the whole command in spawn diagnostics
// of a session that carries a prompt.
const spawnPromptWithheldCommand = "[command-withheld]"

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
// both. These limits bound it. A text or prompt past them is not checked at
// all: the text is replaced whole with a fixed placeholder, so nothing
// unchecked is ever kept. A pane snapshot or an error
// string of ordinary size is far below them.
const (
	// spawnPromptMaxTextBytes and spawnPromptMaxTextLines bound a text
	// (pane snapshot, error string, log text) before it is folded.
	spawnPromptMaxTextBytes = 256 << 10
	spawnPromptMaxTextLines = 4096
	// spawnPromptMaxPromptBytes bounds each prompt, and so the number of its
	// runs (at most one per letter or digit).
	spawnPromptMaxPromptBytes = 64 << 10
)

// spawnPromptTooLargeText replaces a text (error string, log text) too large
// to check for a prompt.
const spawnPromptTooLargeText = "[text withheld: too large to check]"

// spawnPromptTooLargePaneOutput replaces a pane snapshot too large to check.
const spawnPromptTooLargePaneOutput = "[pane output withheld: too large to check]"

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

// spawnPromptsPresent reports whether any of prompts has text.
func spawnPromptsPresent(prompts []string) bool {
	for _, p := range prompts {
		if strings.TrimSpace(p) != "" {
			return true
		}
	}
	return false
}

// spawnDiagnosticCommand returns the copy of a launch command that spawn
// diagnostics may keep (redactSpawnPromptCommand with this spawn's prompts):
// spawnPromptWithheldCommand when the session carries a prompt, the command
// with its credential values redacted otherwise.
func (i *Instance) spawnDiagnosticCommand(command string, extra ...string) string {
	return redactSpawnPromptCommand(command, i.spawnPromptTexts(extra...))
}

// spawnCommandLogValue is the value a log line that names a launch or
// restart command logs: spawnPromptWithheldCommand when the session carries a
// prompt, the command with its environment values redacted otherwise (as
// these lines always logged it).
func (i *Instance) spawnCommandLogValue(command string) string {
	if spawnPromptsPresent(i.spawnPromptTexts()) {
		return spawnPromptWithheldCommand
	}
	return logging.RedactCommandEnv(command)
}

// armTmuxDiagnosticRedaction makes the tmux layer pass every log line Start and
// RespawnPane write with a path, an error or launcher output through
// redactSpawnPromptLines with this spawn's prompts, and log
// spawnPromptWithheldCommand in place of the respawn command. It runs right
// before each tmux Start and RespawnPane.
func (i *Instance) armTmuxDiagnosticRedaction(extra ...string) {
	if i.tmuxSession == nil {
		return
	}
	prompts := i.spawnPromptTexts(extra...)
	if len(prompts) == 0 {
		i.tmuxSession.DiagnosticRedactor = nil
		i.tmuxSession.DiagnosticCommand = ""
		return
	}
	i.tmuxSession.DiagnosticRedactor = func(text string) string {
		return redactSpawnPromptLines(text, prompts)
	}
	i.tmuxSession.DiagnosticCommand = spawnPromptWithheldCommand
}

// spawnPromptError is err with every line of its text that may carry one of
// this spawn's prompts withheld and its credential values redacted
// (redactSpawnPromptError), for an error a failed spawn returns: callers log
// it, write it to a switch journal or show it, so it is a diagnostic like the
// record. errors.Is answers as it did for err.
func (i *Instance) spawnPromptError(err error, extra ...string) error {
	return redactSpawnPromptError(err, i.spawnPromptTexts(extra...))
}

// spawnPromptErrorText is err's text with every line that may carry one of
// this spawn's prompts withheld, for log lines that report a spawn error.
func (i *Instance) spawnPromptErrorText(err error, extra ...string) string {
	return redactSpawnPromptLines(err.Error(), i.spawnPromptTexts(extra...))
}

// redactSpawnPromptError returns err with every line of its text that may
// carry one of prompts withheld and credential values redacted, for sinks
// that persist error text.
//
// When any of prompts has text, the result is always a
// spawnPromptRedactedError, even when nothing in the chain looks like it
// needs redaction: a typed cause can keep the prompt or a credential in a
// field no text check sees (exec.ExitError keeps the child's stderr), and the
// redacted error hands no error of the original chain out. Without a prompt,
// err itself comes back only when neither its text nor the text of any error
// its chain unwraps to has a credential value to redact.
func redactSpawnPromptError(err error, prompts []string) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	redacted := redactSpawnPromptLines(text, prompts)
	if !spawnPromptsPresent(prompts) && redacted == text && spawnPromptChainClean(err, prompts) {
		return err
	}
	return &spawnPromptRedactedError{text: redacted, err: err}
}

// spawnPromptMaxChainErrors bounds how many errors of a chain
// spawnPromptChainClean and spawnPromptChainIs read. A longer chain, or one
// that loops back on itself, counts as not clean, and an error past the bound
// does not match.
const spawnPromptMaxChainErrors = 64

// spawnPromptChainClean reports whether neither err nor any error its chain
// unwraps to has a text that the line redaction changes: no credential value
// and no line that may carry one of prompts. It follows both unwrap forms
// (Unwrap() error and Unwrap() []error) of every error, each checked on its
// own, so no child of either form goes unread.
func spawnPromptChainClean(err error, prompts []string) bool {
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
		if redactSpawnPromptLines(text, prompts) != text {
			return false
		}
		if u, ok := e.(interface{ Unwrap() error }); ok {
			queue = append(queue, u.Unwrap())
		}
		if u, ok := e.(interface{ Unwrap() []error }); ok {
			children := u.Unwrap()
			if seen+len(queue)+len(children) >= spawnPromptMaxChainErrors {
				return false
			}
			queue = append(queue, children...)
		}
	}
	return true
}

// spawnPromptRedactedError is an error whose text had prompt lines withheld
// or credential values redacted. It has neither Unwrap nor As: the errors it
// stands for carry that text (in their own text or in fields), and a caller
// that printed an unwrapped or As-matched cause would print it. Is asks the
// original chain (spawnPromptChainIs), which answers with a bool and hands no
// error out.
type spawnPromptRedactedError struct {
	text string
	err  error
}

func (e *spawnPromptRedactedError) Error() string { return e.text }

// Is reports whether the original error's chain matches target, reading at
// most spawnPromptMaxChainErrors errors of it.
func (e *spawnPromptRedactedError) Is(target error) bool { return spawnPromptChainIs(e.err, target) }

// spawnPromptChainIs is errors.Is(err, target) bounded: it reads err and the
// errors its chain unwraps to breadth first, following both unwrap forms
// (Unwrap() error and Unwrap() []error), and stops with false after
// spawnPromptMaxChainErrors of them, so a chain that loops back on itself
// cannot hang the caller. Each error matches as in errors.Is: equal to target
// (compared only when target's type is comparable) or its own Is(target)
// method reports true.
func spawnPromptChainIs(err, target error) bool {
	if err == nil || target == nil {
		return err == target
	}
	comparable := reflect.TypeOf(target).Comparable()
	queue := []error{err}
	for visited := 0; len(queue) > 0; {
		e := queue[0]
		queue = queue[1:]
		if e == nil {
			continue
		}
		if visited >= spawnPromptMaxChainErrors {
			return false
		}
		visited++
		if comparable && e == target {
			return true
		}
		if x, ok := e.(interface{ Is(error) bool }); ok && x.Is(target) {
			return true
		}
		if u, ok := e.(interface{ Unwrap() error }); ok {
			queue = append(queue, u.Unwrap())
		}
		if u, ok := e.(interface{ Unwrap() []error }); ok {
			queue = append(queue, u.Unwrap()...)
		}
		// No error past the bound is read: keep the queue no longer than
		// the number of errors still to read.
		if left := spawnPromptMaxChainErrors - visited; len(queue) > left {
			queue = queue[:left]
		}
	}
	return false
}

// redactSpawnPromptCommand is the check every sink that persists or logs a
// command runs, whatever path handed the command over. When any of prompts
// has text, the command is not kept at all: the result is
// spawnPromptWithheldCommand. Otherwise it is the command with its credential
// values redacted (redactSpawnFailureDiagnostic). An empty command stays
// empty.
func redactSpawnPromptCommand(command string, prompts []string) string {
	if command == "" {
		return ""
	}
	if spawnPromptsPresent(prompts) {
		return spawnPromptWithheldCommand
	}
	return redactSpawnFailureDiagnostic(command)
}

// isSpawnPromptWordRune reports whether r is a letter or a digit.
func isSpawnPromptWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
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
// With prompts, a text past the size limits is replaced before anything else
// reads it. Otherwise credential values (redactSpawnFailureDiagnostic) are
// redacted before the line check, so every caller gets them redacted.
func redactSpawnPromptLinesOr(text string, prompts []string, tooLarge string) string {
	if len(prompts) > 0 && spawnPromptTextTooLarge(text, prompts) {
		return tooLarge
	}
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
		if err != nil || v > unicode.MaxRune {
			// Past the last code point the value is not a character: it is
			// not decoded, so it never wraps into a negative rune.
			return 0, false
		}
		return rune(v), true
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
			if k+4 <= len(line) {
				if v, err := strconv.ParseUint(line[k+2:k+4], 16, 8); err == nil && v <= math.MaxUint8 {
					pending = append(pending, byte(v))
					k += 4
					continue
				}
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
			v, err := strconv.ParseUint(line[k+1:end], 8, 8)
			if err != nil {
				// Past \377 an octal escape is not one byte: it is not
				// decoded, and its digits read as text.
				flush()
				b.WriteByte(c)
				k += 2
				continue
			}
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
