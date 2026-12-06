package fleet

import (
	"regexp"
	"unicode/utf8"
)

// NotMetadata replaces a metadata value that does not look like one.
const NotMetadata = "?"

// maxTextBytes caps a path_class or owner_redacted value.
const maxTextBytes = 256

// metadataRe is what a metadata value (an id, enum, slot or profile name,
// signal kind, "owner/repo") may look like: one word of letters, digits
// and ._:@+/=- , at most 128 characters. No spaces, so prose (a prompt
// line someone put in a field) never passes.
var metadataRe = regexp.MustCompile(`^[\p{L}\p{N}_][\p{L}\p{N}._:@+/=-]{0,127}$`)

// collectProblems are the step names CollectRun.Problems may hold.
var collectProblems = map[string]bool{"security": true, "links": true, "retention": true}

// severities are the security severities a Signal may carry.
var severities = map[string]bool{"high": true, "warn": true, "info": true}

// metadata returns s if it looks like a metadata value, "" for "", and
// NotMetadata otherwise.
func metadata(s string) string {
	if s == "" || metadataRe.MatchString(s) {
		return s
	}
	return NotMetadata
}

// boundedText is a path_class or owner_redacted value: scrubbed, without
// control characters, at most maxTextBytes long.
func boundedText(s string) string {
	s = ownerText(s)
	if len(s) <= maxTextBytes {
		return s
	}
	s = s[:maxTextBytes]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// sanitize enforces the privacy classes on every string of s, whoever
// wrote it: metadata fields keep only metadata-shaped values (anything
// else becomes NotMetadata), collect problems only the known step names,
// severities only high, warn or info, path classes and owner_redacted
// text are scrubbed and bounded, and owner_redacted fields are emptied
// unless TitlesIncluded. ParseSnapshot runs it on every imported file and
// FromReport on the local snapshot, so neither --print, snapshot.json nor
// `stats --fleet` (any format) can carry free text in a metadata field.
// The box name is checked, not rewritten, by ParseSnapshot.
func sanitize(s *Snapshot) {
	s.Profile = metadata(s.Profile)
	if c := s.Collect; c != nil {
		kept := c.Problems[:0]
		for _, p := range c.Problems {
			if collectProblems[p] {
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			kept = nil
		}
		c.Problems = kept
	}
	for i := range s.Sessions {
		x := &s.Sessions[i]
		x.ID = metadata(x.ID)
		x.Tool = metadata(x.Tool)
		x.Status = metadata(x.Status)
		x.Substate = metadata(x.Substate)
		x.Account = metadata(x.Account)
		x.Billing = metadata(x.Billing)
		x.Project = boundedText(x.Project)
		for j := range x.Links {
			x.Links[j].Kind = metadata(x.Links[j].Kind)
			x.Links[j].Repo = metadata(x.Links[j].Repo)
		}
		for j := range x.Errors {
			x.Errors[j].Kind = metadata(x.Errors[j].Kind)
		}
		if s.TitlesIncluded {
			x.Title = boundedText(x.Title)
			x.Group = boundedText(x.Group)
			x.Branch = boundedText(x.Branch)
		} else {
			x.Title, x.Group, x.Branch = "", "", ""
		}
	}
	for i := range s.Totals.ByStatus {
		s.Totals.ByStatus[i].Status = metadata(s.Totals.ByStatus[i].Status)
	}
	if sec := s.Security; sec != nil {
		for i := range sec.Unsafe {
			u := &sec.Unsafe[i]
			u.Kind = metadata(u.Kind)
			u.Change = metadata(u.Change)
			if !severities[u.Severity] {
				u.Severity = NotMetadata
			}
		}
	}
}
