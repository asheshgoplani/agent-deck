package links

import (
	"reflect"
	"strconv"
	"testing"
)

func TestExtractLinks(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []parsedLink
	}{
		{
			name: "pull request",
			in:   "see https://github.com/acme/widgets/pull/42 now",
			want: []parsedLink{{Kind: KindPR, Owner: "acme", Repo: "widgets", Number: 42, URL: "https://github.com/acme/widgets/pull/42"}},
		},
		{
			name: "issue",
			in:   "https://github.com/acme/widgets/issues/7",
			want: []parsedLink{{Kind: KindIssue, Owner: "acme", Repo: "widgets", Number: 7, URL: "https://github.com/acme/widgets/issues/7"}},
		},
		{
			name: "review keeps only the review id fragment",
			in:   "https://github.com/acme/widgets/pull/42#pullrequestreview-123456",
			want: []parsedLink{{Kind: KindReview, Owner: "acme", Repo: "widgets", Number: 42, URL: "https://github.com/acme/widgets/pull/42#pullrequestreview-123456"}},
		},
		{
			name: "query string and other fragments are dropped",
			in:   "https://github.com/acme/widgets/pull/42?token=SECRET#discussion_r1",
			want: []parsedLink{{Kind: KindPR, Owner: "acme", Repo: "widgets", Number: 42, URL: "https://github.com/acme/widgets/pull/42"}},
		},
		{
			name: "issue comment fragment is dropped",
			in:   "https://github.com/acme/widgets/issues/7#issuecomment-99",
			want: []parsedLink{{Kind: KindIssue, Owner: "acme", Repo: "widgets", Number: 7, URL: "https://github.com/acme/widgets/issues/7"}},
		},
		{
			name: "sub page of a pull request",
			in:   "https://github.com/acme/widgets/pull/42/files",
			want: []parsedLink{{Kind: KindPR, Owner: "acme", Repo: "widgets", Number: 42, URL: "https://github.com/acme/widgets/pull/42"}},
		},
		{
			name: "owner and repo are lowercased, http and www normalised",
			in:   "http://www.github.com/Acme/Widgets.Go/pull/1",
			want: []parsedLink{{Kind: KindPR, Owner: "acme", Repo: "widgets.go", Number: 1, URL: "https://github.com/acme/widgets.go/pull/1"}},
		},
		{
			name: "json escaped newline after the number",
			in:   `"https://github.com/acme/widgets/pull/42\n"`,
			want: []parsedLink{{Kind: KindPR, Owner: "acme", Repo: "widgets", Number: 42, URL: "https://github.com/acme/widgets/pull/42"}},
		},
		{
			name: "markdown link",
			in:   "[#3](https://github.com/acme/tools/issues/3)",
			want: []parsedLink{{Kind: KindIssue, Owner: "acme", Repo: "tools", Number: 3, URL: "https://github.com/acme/tools/issues/3"}},
		},
		{
			name: "host is case-insensitive",
			in:   "https://GitHub.com/Acme/Widgets/pull/5 and https://WWW.GitHub.COM/acme/widgets/issues/6",
			want: []parsedLink{
				{Kind: KindPR, Owner: "acme", Repo: "widgets", Number: 5, URL: "https://github.com/acme/widgets/pull/5"},
				{Kind: KindIssue, Owner: "acme", Repo: "widgets", Number: 6, URL: "https://github.com/acme/widgets/issues/6"},
			},
		},
		{
			name: "mixed-case host and upper-case scheme",
			in:   "HTTPS://GitHub.Com/acme/widgets/pull/7 Http://Www.Github.coM/acme/widgets/issues/8",
			want: []parsedLink{
				{Kind: KindPR, Owner: "acme", Repo: "widgets", Number: 7, URL: "https://github.com/acme/widgets/pull/7"},
				{Kind: KindIssue, Owner: "acme", Repo: "widgets", Number: 8, URL: "https://github.com/acme/widgets/issues/8"},
			},
		},
		{name: "other host", in: "https://gitlab.com/acme/widgets/-/merge_requests/3"},
		{name: "look-alike host", in: "https://github.com.evil.example/acme/widgets/pull/1"},
		{name: "github path on another host", in: "https://evil.example/github.com/acme/widgets/pull/1"},
		{name: "pull list", in: "https://github.com/acme/widgets/pulls"},
		{name: "number zero", in: "https://github.com/acme/widgets/pull/0"},
		{name: "number too long", in: "https://github.com/acme/widgets/pull/12345678901234"},
		{name: "letters after the number", in: "https://github.com/acme/widgets/pull/12abc"},
		{name: "dot repo", in: "https://github.com/acme/../pull/1"},
		{name: "owner starting with a dash", in: "https://github.com/-acme/widgets/pull/1"},
		{name: "no scheme", in: "github.com/acme/widgets/pull/1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractLinks([]byte(tt.in))
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("extractLinks(%q)\n got  %+v\n want %+v", tt.in, got, tt.want)
			}
		})
	}
}

func TestExtractLinksSeveralInOneLine(t *testing.T) {
	in := "https://github.com/a/b/pull/1 and https://github.com/a/b/issues/2 and https://github.com/a/b/pull/1"
	got := extractLinks([]byte(in))
	if len(got) != 3 {
		t.Fatalf("got %d links, want 3 (duplicates are deduplicated by the store, not here): %+v", len(got), got)
	}
}

// TestExtractLinksHostileURLs covers CodeQL go/regex/missing-regexp-anchor:
// a GitHub URL embedded inside another host's URL, a look-alike host, a
// port or userinfo must never yield a link.
func TestExtractLinksHostileURLs(t *testing.T) {
	hostile := []string{
		"https://evil.com/github.com/o/r/pull/1",
		"https://github.com.evil.com/o/r/pull/1",
		"https://evil/?u=https://github.com/o/r/pull/1",
		"https://evil.com/redirect#https://github.com/o/r/pull/1",
		"http://user@evil.com/https://github.com/o/r/pull/2",
		"xhttps://github.com/o/r/pull/3",
		"https://github.com:8443/o/r/pull/4",
		"https://github.com:443/o/r/pull/4",
		"https://x@github.com/o/r/pull/5",
		"https://x:y@github.com/o/r/pull/5",
		"https://evil.com/?next=https%3A%2F%2Fgithub.com%2Fo%2Fr%2Fpull%2F6 https://evil.com/github.com/o/r/pull/6",
		"see https://evil.com/x=https://github.com/o/r/pull/7 now",
		"[x](https://evil.com/https://github.com/o/r/pull/8)",
		`"https://evil.com/https://github.com/o/r/pull/9"`,
		"https://github.com/o/r%2Fx/pull/10",
		"https://github.com/o/r/pull/11/commits/abc/def",
		"https://github.com/o/r/pull/12/../../x/y/pull/13",
		"https://github.com./o/r/pull/14",
		"https://api.github.com/o/r/pull/15",
		// A bracket inside another URL does not start a new candidate.
		"https://evil.example/?next=(https://github.com/o/r/pull/16)",
		"https://evil.example/x[https://github.com/o/r/pull/17]",
		"https://evil.example/x<https://github.com/o/r/pull/18>",
		"https://evil.example/x{https://github.com/o/r/pull/19}",
		"https://evil.example/a|https://github.com/o/r/pull/20",
		"https://evil.example/a*https://github.com/o/r/pull/21",
		"https://evil.example/a>https://github.com/o/r/pull/22",
		`"see https://evil.example/?q=(https://github.com/o/r/pull/23)"`,
		// Nor does a quote inside another URL, raw or JSON-escaped.
		`https://evil.example/?q="https://github.com/o/r/pull/24`,
		`https://evil.example/?q='https://github.com/o/r/pull/25`,
		"https://evil.example/?q=`https://github.com/o/r/pull/26",
		`{"text":"https://evil.example/?q=\"https://github.com/o/r/pull/27\""}`,
		`{"text":"https://evil.example/?a=\"x\"(https://github.com/o/r/pull/28)"}`,
	}
	for _, in := range hostile {
		if got := extractLinks([]byte(in)); len(got) != 0 {
			t.Errorf("extractLinks(%q) = %+v, want no link", in, got)
		}
	}
}

func TestExtractLinksContexts(t *testing.T) {
	pr := func(n int64) parsedLink {
		return parsedLink{Kind: KindPR, Owner: "o", Repo: "r", Number: n, URL: "https://github.com/o/r/pull/" + strconv.FormatInt(n, 10)}
	}
	tests := []struct {
		in   string
		want []parsedLink
	}{
		{"opened https://github.com/o/r/pull/1 for review", []parsedLink{pr(1)}},
		{"https://github.com/o/r/pull/1", []parsedLink{pr(1)}},
		{"(https://github.com/o/r/pull/1)", []parsedLink{pr(1)}},
		{"[https://github.com/o/r/pull/1]", []parsedLink{pr(1)}},
		{"[PR](https://github.com/o/r/pull/1).", []parsedLink{pr(1)}},
		{"<https://github.com/o/r/pull/1>", []parsedLink{pr(1)}},
		{`"https://github.com/o/r/pull/1"`, []parsedLink{pr(1)}},
		{"'https://github.com/o/r/pull/1'", []parsedLink{pr(1)}},
		{"`https://github.com/o/r/pull/1`", []parsedLink{pr(1)}},
		{`{"text":"PR: \"https://github.com/o/r/pull/1\" done"}`, []parsedLink{pr(1)}},
		{`{"text":"done\nhttps://github.com/o/r/pull/1\n"}`, []parsedLink{pr(1)}},
		{`{"text":"done\thttps://github.com/o/r/pull/1"}`, []parsedLink{pr(1)}},
		// A JSON string boundary (an unescaped quote) ends the previous word.
		{`{"ci":"https://ci.example/1","pr":"https://github.com/o/r/pull/1"}`, []parsedLink{pr(1)}},
		{`["https://ci.example/1","https://github.com/o/r/pull/1"]`, []parsedLink{pr(1)}},
		// Compact JSON printed by a tool (gh --json, gh api, MCP) inside a
		// JSON string: escaped quotes after ':' ',' '[' '{' are its structure.
		{`{"content":"[{\"url\":\"https://github.com/o/r/pull/1\"},{\"url\":\"https://github.com/o/r/pull/2\"}]"}`, []parsedLink{pr(1), pr(2)}},
		{`{"content":"{\"url\":\"https://api.github.com/repos/o/r/pulls/3\",\"html_url\":\"https://github.com/o/r/pull/3\"}"}`, []parsedLink{pr(3)}},
		{`{"content":"[\"https://ci.example/1\",\"https://github.com/o/r/pull/4\"]"}`, []parsedLink{pr(4)}},
		// A newline escape after an escaped backslash still ends the word.
		{`{"text":"C:\\\nhttps://ci.example/x(https://github.com/o/r/pull/5)"}`, nil},
		{`{"text":"x\\\nhttps://github.com/o/r/pull/6"}`, []parsedLink{pr(6)}},
		{"see https://github.com/o/r/pull/1.", []parsedLink{pr(1)}},
		{"see https://github.com/o/r/pull/1, then", []parsedLink{pr(1)}},
		{"is it https://github.com/o/r/pull/1?", []parsedLink{pr(1)}},
		{"done: https://github.com/o/r/pull/1!", []parsedLink{pr(1)}},
		{"**https://github.com/o/r/pull/1**", []parsedLink{pr(1)}},
		{">https://github.com/o/r/pull/1", []parsedLink{pr(1)}},
		{"|https://github.com/o/r/pull/1|", []parsedLink{pr(1)}},
		{"x>https://github.com/o/r/pull/1 a|https://github.com/o/r/pull/2", []parsedLink{pr(1), pr(2)}},
		{"https://github.com/o/r/pull/1/", []parsedLink{pr(1)}},
		{"https://github.com/o/r/pull/1/files#diff-abc", []parsedLink{pr(1)}},
		{"https://github.com/o/r/pull/1?x=SECRET", []parsedLink{pr(1)}},
		{"https://github.com/o/r/pull/1 https://evil/?u=https://github.com/o/r/pull/2 https://github.com/o/r/pull/3", []parsedLink{pr(1), pr(3)}},
		{"review https://github.com/o/r/pull/2#pullrequestreview-77.", []parsedLink{{Kind: KindReview, Owner: "o", Repo: "r", Number: 2, URL: "https://github.com/o/r/pull/2#pullrequestreview-77"}}},
		{"https://github.com/o/r/pull/2#pullrequestreview-77x", []parsedLink{pr(2)}},
		{"https://github.com/o/r/issues/2#pullrequestreview-77", []parsedLink{{Kind: KindIssue, Owner: "o", Repo: "r", Number: 2, URL: "https://github.com/o/r/issues/2"}}},
	}
	for _, tt := range tests {
		got := extractLinks([]byte(tt.in))
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("extractLinks(%q)\n got  %+v\n want %+v", tt.in, got, tt.want)
		}
	}
}
