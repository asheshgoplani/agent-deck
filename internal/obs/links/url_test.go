package links

import (
	"reflect"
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
