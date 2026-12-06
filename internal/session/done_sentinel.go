package session

import "strings"

// DoneSentinelMarker is the token a worker prints to assert that it has
// finished its assigned task. Issue #1186: the conductor previously had no
// trustworthy "worker finished" signal because Claude's Stop hook fires at
// the end of every turn and is mapped to the generic "waiting" status.
// Completion is now asserted by the only party that knows — the worker —
// by ending its final turn with a line of the form:
//
//	===AGENTDECK_DONE=== status=<ok|fail> summary=<text to end of line>
const DoneSentinelMarker = "===AGENTDECK_DONE==="

// DoneSignal is the parsed payload of a completion sentinel.
type DoneSignal struct {
	Status  string // "ok" or "fail"
	Summary string // free text to end of line; may be empty
}

// ParseDoneSentinel parses a single line. It returns the signal and true only
// when the line STARTS with the marker (after optional leading whitespace)
// followed by a valid status=<ok|fail>. A summary= field is optional; its
// value runs to the end of the line. Anything that doesn't match — no marker,
// a marker after other text or inside quotes/backticks, missing status, an
// unrecognized status value — is rejected (ok=false) rather than guessed at.
//
// Issue #3338: a session asserts only its OWN done. A coordinator that relays
// its worker's record ("record received: `===AGENTDECK_DONE=== ...`") puts
// the marker after other text or a quote character; that is a quote, not the
// coordinator's own sentinel line.
func ParseDoneSentinel(line string) (DoneSignal, bool) {
	afterMarker, hasMarker := strings.CutPrefix(strings.TrimLeft(line, " \t"), DoneSentinelMarker)
	if !hasMarker {
		return DoneSignal{}, false
	}
	rest := strings.TrimSpace(afterMarker)

	_, afterStatus, hasStatus := strings.Cut(rest, "status=")
	if !hasStatus {
		return DoneSignal{}, false
	}

	// status value is the first whitespace-delimited token after status=.
	status := afterStatus
	if cut := strings.IndexAny(status, " \t"); cut >= 0 {
		status = status[:cut]
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if status != "ok" && status != "fail" {
		return DoneSignal{}, false
	}

	summary := ""
	if _, after, hasSummary := strings.Cut(rest, "summary="); hasSummary {
		summary = strings.TrimSpace(after)
	}

	return DoneSignal{Status: status, Summary: summary}, true
}

// ScanDoneSentinel scans multi-line text and returns the LAST line that parses
// as a valid sentinel. Last-wins so a worker that retried (printing fail then
// ok) reports its final outcome. Lines inside a fenced code block (``` or ~~~)
// are quoted material, not the session's own line, and are skipped (#3338);
// an unclosed fence hides everything after it.
func ScanDoneSentinel(text string) (DoneSignal, bool) {
	var found DoneSignal
	var ok bool
	var open codeFence // zero: not inside a fenced block
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		indent := indentWidth(line[:len(line)-len(trimmed)])
		if open.n > 0 {
			if indent <= open.indent+3 && open.closedBy(trimmed) {
				open = codeFence{}
			}
			continue
		}
		if f, isFence := fenceOpener(trimmed); isFence {
			f.indent = indent
			open = f
			continue
		}
		if sig, valid := ParseDoneSentinel(line); valid {
			found = sig
			ok = true
		}
	}
	return found, ok
}

// codeFence is an open Markdown code fence: its character, run length and
// the indentation (in columns) of its opening line.
type codeFence struct {
	ch     byte
	n      int
	indent int
}

// indentWidth is the width of leading whitespace in columns, a tab counting
// four. Markdown lets a closing fence sit at most three columns deeper than
// its opener; a fence-like line indented further is block content.
func indentWidth(ws string) int {
	w := 0
	for _, r := range ws {
		if r == '\t' {
			w += 4
		} else {
			w++
		}
	}
	return w
}

// fenceOpener reports whether a line (leading whitespace removed) opens a
// fenced code block: a run of at least three backticks or tildes, optionally
// followed by an info string.
func fenceOpener(trimmed string) (codeFence, bool) {
	if trimmed == "" || (trimmed[0] != '`' && trimmed[0] != '~') {
		return codeFence{}, false
	}
	ch := trimmed[0]
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return codeFence{}, false
	}
	// A backtick fence's info string has no backtick; "```x``` ..." is an
	// inline code span at the start of a line, not a fence.
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return codeFence{}, false
	}
	return codeFence{ch: ch, n: n}, true
}

// closedBy reports whether a line closes the fence, by Markdown's rule: a run
// of the same character at least as long as the opener with nothing but
// whitespace after it. "```text" inside a ``` block, a shorter run or the
// other fence character is content, not a closer.
func (f codeFence) closedBy(trimmed string) bool {
	n := 0
	for n < len(trimmed) && trimmed[n] == f.ch {
		n++
	}
	return n >= f.n && strings.TrimSpace(trimmed[n:]) == ""
}
