package update

import (
	"reflect"
	"testing"
)

const plainChangelogFixture = `# Changelog

## [Unreleased]

- not released yet

## [1.16.41] - 2026-11-28

### Highlights

- Kimi Code is a built-in tool (thanks @astepanov83), and the web UI has a read-only Chat view next to Terminal (thanks @ckjeter) (see New features).
- ` + "`agent-deck needs-me`" + ` lists every session **waiting for you**, see [the docs](https://example.com/docs) (#3170).
- Status fixes (#3257, #3251 and #3272 by @3rwww1; #3289).
- Codex sends submit on the first try
  and a failed send says what it left typed (see Fixes; thanks @barjatiyasaurabh).

### New features

- Kimi Code (` + "`kimi`" + `) is a built-in tool (#3156, @astepanov83).

## [1.16.40] - 2026-11-22

### Fixes

- one
- two
  - nested detail
- three
- four
- five
- six
`

func TestChangelogPlainItems_HighlightsStripped(t *testing.T) {
	entries := ParseChangelog(plainChangelogFixture)
	var entry ChangelogEntry
	for _, e := range entries {
		if e.Version == "1.16.41" {
			entry = e
		}
	}
	got := ChangelogPlainItems(entry, 5)
	want := []string{
		"Kimi Code is a built-in tool, and the web UI has a read-only Chat view next to Terminal.",
		"agent-deck needs-me lists every session waiting for you, see the docs.",
		"Status fixes.",
		"Codex sends submit on the first try and a failed send says what it left typed.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ChangelogPlainItems =\n%q\nwant\n%q", got, want)
	}
}

func TestChangelogPlainItems_FallbackFirstFiveBullets(t *testing.T) {
	entries := ParseChangelog(plainChangelogFixture)
	var entry ChangelogEntry
	for _, e := range entries {
		if e.Version == "1.16.40" {
			entry = e
		}
	}
	got := ChangelogPlainItems(entry, 5)
	want := []string{"one", "two", "three", "four", "five"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ChangelogPlainItems fallback = %q, want %q", got, want)
	}
}

func TestStripChangelogMarkdown(t *testing.T) {
	cases := map[string]string{
		"**bold** and `code`":                    "bold and code",
		"[link text](https://x.y/z) here":        "link text here",
		"fixed (#123)":                           "fixed",
		"fixed (@someone)":                       "fixed",
		"fixed (thanks @a and @b).":              "fixed.",
		"done (see Changed, Fixes and Security)": "done",
		"keeps (real words) in parens":           "keeps (real words) in parens",
	}
	for in, want := range cases {
		if got := StripChangelogMarkdown(in); got != want {
			t.Errorf("StripChangelogMarkdown(%q) = %q, want %q", in, got, want)
		}
	}
}
