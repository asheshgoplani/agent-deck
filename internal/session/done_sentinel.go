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
	fence := ""
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if f := fenceOpener(trimmed); f != "" {
			fence = f
			continue
		}
		if sig, valid := ParseDoneSentinel(line); valid {
			found = sig
			ok = true
		}
	}
	return found, ok
}

// fenceOpener returns the fence token ("```" or "~~~") a line opens, or "".
func fenceOpener(trimmed string) string {
	for _, f := range []string{"```", "~~~"} {
		if strings.HasPrefix(trimmed, f) {
			return f
		}
	}
	return ""
}
