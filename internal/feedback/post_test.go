package feedback_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/feedback"
	"github.com/stretchr/testify/require"
)

// fakeGh scripts `gh api graphql` replies by the GraphQL operation the
// call carries and records every call.
type fakeGh struct {
	calls [][]string
	// lookupOut/lookupErr answer the category lookup query for the
	// feedback slug; lookups for any other slug get generalOut/generalErr.
	lookupOut  string
	lookupErr  error
	generalOut string
	generalErr error
	// createOut/createErr answer createDiscussion.
	createOut string
	createErr error
	// commentOut/commentErr answer addDiscussionComment, which Post must
	// never send (it was the #600 hub path).
	commentOut string
	commentErr error
}

func (f *fakeGh) run(args ...string) ([]byte, error) {
	f.calls = append(f.calls, args)
	q := strings.Join(args, " ")
	switch {
	case strings.Contains(q, "createDiscussion"):
		return []byte(f.createOut), f.createErr
	case strings.Contains(q, "addDiscussionComment"):
		return []byte(f.commentOut), f.commentErr
	case strings.Contains(q, "discussionCategory"):
		if slug, _ := argValue(args, "slug"); slug != feedback.FeedbackCategorySlug {
			return []byte(f.generalOut), f.generalErr
		}
		return []byte(f.lookupOut), f.lookupErr
	}
	return nil, errors.New("unexpected gh call: " + q)
}

func (f *fakeGh) sender() *feedback.Sender {
	s := feedback.NewSender()
	s.GhOutput = f.run
	s.GhCmd = func(args ...string) error { _, err := f.run(args...); return err }
	return s
}

func argValue(args []string, key string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if (args[i] == "-f" || args[i] == "-F") && strings.HasPrefix(args[i+1], key+"=") {
			return strings.TrimPrefix(args[i+1], key+"="), true
		}
	}
	return "", false
}

const (
	lookupFound    = `{"data":{"repository":{"id":"R_kgDOQh82-g","discussionCategory":{"id":"DIC_feedback123"}}}}`
	lookupMissing  = `{"data":{"repository":{"id":"R_kgDOQh82-g","discussionCategory":null}},"errors":[{"type":"NOT_FOUND","path":["repository","discussionCategory"],"message":"Could not resolve to a DiscussionCategory with the slug feedback."}]}`
	generalFound   = `{"data":{"repository":{"id":"R_kgDOQh82-g","discussionCategory":{"id":"DIC_general456"}}}}`
	generalMissing = `{"data":{"repository":{"id":"R_kgDOQh82-g","discussionCategory":null}},"errors":[{"type":"NOT_FOUND","path":["repository","discussionCategory"],"message":"Could not resolve to a DiscussionCategory with the slug general."}]}`
	createOK       = `{"data":{"createDiscussion":{"discussion":{"url":"https://github.com/asheshgoplani/agent-deck/discussions/3601"}}}}`
	commentOK      = `{"data":{"addDiscussionComment":{"comment":{"url":"https://github.com/asheshgoplani/agent-deck/discussions/600#discussioncomment-1"}}}}`
)

// The core fix: a post opens its own discussion in the Feedback category
// instead of commenting on the shared #600 thread.
func TestPost_CreatesOwnDiscussionInFeedbackCategory(t *testing.T) {
	f := &fakeGh{lookupOut: lookupFound, createOut: createOK}
	res, err := f.sender().Post("1.16.44", 4, "linux", "amd64", "line one\nline two")
	require.NoError(t, err)
	require.Equal(t, feedback.FeedbackCategorySlug, res.Category, "post must open its own thread in Feedback")
	require.Equal(t, "https://github.com/asheshgoplani/agent-deck/discussions/3601", res.URL)

	require.Len(t, f.calls, 2, "one lookup, one create")
	create := f.calls[1]
	q, _ := argValue(create, "query")
	require.Contains(t, q, "createDiscussion")
	require.NotContains(t, q, "addDiscussionComment")
	for _, a := range create {
		require.NotContains(t, a, feedback.DiscussionNodeID, "must not touch #600")
	}
	repo, _ := argValue(create, "repo")
	cat, _ := argValue(create, "cat")
	title, _ := argValue(create, "title")
	body, _ := argValue(create, "body")
	require.Equal(t, "R_kgDOQh82-g", repo)
	require.Equal(t, "DIC_feedback123", cat)
	require.Equal(t, "Feedback: v1.16.44 | 4/5 | linux", title)
	require.Equal(t, feedback.FormatComment("1.16.44", 4, "linux", "amd64", "line one\nline two"), body)

	// The lookup asks for the feedback slug in the agent-deck repo.
	lookup := f.calls[0]
	slug, _ := argValue(lookup, "slug")
	owner, _ := argValue(lookup, "owner")
	name, _ := argValue(lookup, "name")
	require.Equal(t, feedback.FeedbackCategorySlug, slug)
	require.Equal(t, "asheshgoplani", owner)
	require.Equal(t, "agent-deck", name)
}

// Until the owner creates the Feedback category, a post opens its own
// thread in General instead. It never comments on the shared hub (#600):
// every comment there e-mailed everyone who ever posted feedback.
func TestPost_FallsBackToGeneralWhenFeedbackCategoryMissing(t *testing.T) {
	f := &fakeGh{lookupOut: lookupMissing, lookupErr: errors.New("exit status 1"), generalOut: generalFound, createOut: createOK}
	res, err := f.sender().Post("1.16.44", 5, "darwin", "arm64", "")
	require.NoError(t, err)
	require.Equal(t, feedback.FallbackCategorySlug, res.Category)
	require.Equal(t, "general", feedback.FallbackCategorySlug)
	require.Equal(t, "https://github.com/asheshgoplani/agent-deck/discussions/3601", res.URL)
	require.Len(t, f.calls, 3, "feedback lookup, general lookup, create")
	slug, _ := argValue(f.calls[1], "slug")
	require.Equal(t, "general", slug)
	q, _ := argValue(f.calls[2], "query")
	require.Contains(t, q, "createDiscussion")
	cat, _ := argValue(f.calls[2], "cat")
	require.Equal(t, "DIC_general456", cat)
	title, _ := argValue(f.calls[2], "title")
	require.Equal(t, "Feedback: v1.16.44 | 5/5 | darwin", title)
	assertNeverTouchesHub(t, f.calls)
}

// With neither category the post fails and nothing is posted (the caller
// keeps the text); it must not fall back to #600.
func TestPost_NoCategoryFailsWithoutPosting(t *testing.T) {
	f := &fakeGh{lookupOut: lookupMissing, lookupErr: errors.New("exit status 1"), generalOut: generalMissing, generalErr: errors.New("exit status 1"), commentOut: commentOK}
	_, err := f.sender().Post("1.16.44", 5, "darwin", "arm64", "keep me")
	require.Error(t, err)
	require.Len(t, f.calls, 2, "two lookups, no post")
	assertNeverTouchesHub(t, f.calls)
}

// A failure on the General lookup (auth, network) posts nothing either.
func TestPost_GeneralLookupFailureDoesNotPost(t *testing.T) {
	f := &fakeGh{lookupOut: lookupMissing, lookupErr: errors.New("exit status 1"), generalOut: "", generalErr: errors.New("exit status 4")}
	_, err := f.sender().Post("1.16.44", 5, "darwin", "arm64", "keep me")
	require.Error(t, err)
	require.Len(t, f.calls, 2)
	assertNeverTouchesHub(t, f.calls)
}

func assertNeverTouchesHub(t *testing.T, calls [][]string) {
	t.Helper()
	for _, c := range calls {
		for _, a := range c {
			require.NotContains(t, a, feedback.DiscussionNodeID, "must never touch #600")
			require.NotContains(t, a, "addDiscussionComment", "must never comment on a shared thread")
		}
	}
}

// Auth, network or rate-limit errors on the lookup must not post anywhere
// and must surface as an error, so the caller keeps the user's text.
func TestPost_LookupFailureDoesNotPost(t *testing.T) {
	for name, f := range map[string]*fakeGh{
		"auth":      {lookupOut: "", lookupErr: errors.New("exit status 4")},
		"ratelimit": {lookupOut: `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, lookupErr: errors.New("exit status 1")},
		"garbage":   {lookupOut: "not json", lookupErr: nil},
		"no-repo":   {lookupOut: `{"data":{"repository":null}}`, lookupErr: nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.sender().Post("1.16.44", 3, "linux", "amd64", "keep me")
			require.Error(t, err)
			require.Len(t, f.calls, 1, "nothing may be posted after a failed lookup")
			assertNeverTouchesHub(t, f.calls)
		})
	}
}

func TestPost_CreateFailureIsAnError(t *testing.T) {
	f := &fakeGh{lookupOut: lookupFound, createErr: errors.New("exit status 1")}
	_, err := f.sender().Post("1.16.44", 3, "linux", "amd64", "keep me")
	require.Error(t, err)
	require.Len(t, f.calls, 2, "no fallback post after a failed create")
	assertNeverTouchesHub(t, f.calls)
}

// A URL from the response that is not on the repo's discussions page is
// not shown to the user; the post still counts as sent.
func TestPost_IgnoresForeignURL(t *testing.T) {
	f := &fakeGh{lookupOut: lookupFound, createOut: `{"data":{"createDiscussion":{"discussion":{"url":"https://evil.example/x"}}}}`}
	res, err := f.sender().Post("1.16.44", 3, "linux", "amd64", "")
	require.NoError(t, err)
	require.Equal(t, "", res.URL)
}

// Only a plain discussion or discussion-comment URL of this repository is
// shown; control, C1 and bidi characters from a broken gh are dropped.
func TestPost_URLMustBeStrict(t *testing.T) {
	for _, u := range []string{
		"https://github.com/asheshgoplani/agent-deck/discussions/3601\a",
		"https://github.com/asheshgoplani/agent-deck/discussions/3601\u009b2J",
		"https://github.com/asheshgoplani/agent-deck/discussions/36\u202e01",
		"https://github.com/asheshgoplani/agent-deck/discussions/x",
		"https://github.com/asheshgoplani/agent-deck/discussions/3601?x=1",
	} {
		f := &fakeGh{lookupOut: lookupFound, createOut: `{"data":{"createDiscussion":{"discussion":{"url":` + strconv.Quote(u) + `}}}}`}
		res, err := f.sender().Post("1.16.44", 3, "linux", "amd64", "")
		require.NoError(t, err)
		require.Equal(t, "", res.URL, "url %q must not be shown", u)
	}
}

// Every gh call is pinned to github.com, so GH_HOST cannot send the post
// to a same-named repository on another host.
func TestPost_PinsGitHubHost(t *testing.T) {
	f := &fakeGh{lookupOut: lookupFound, createOut: createOK}
	_, err := f.sender().Post("1.16.44", 3, "linux", "amd64", "")
	require.NoError(t, err)
	for _, c := range f.calls {
		require.Contains(t, strings.Join(c, " "), "--hostname github.com")
	}
}

// The title is built only from the version, rating and OS: never from the
// user's comment, and stripped to a safe character set.
func TestFormatTitle(t *testing.T) {
	require.Equal(t, "Feedback: v1.16.44 | 4/5 | linux", feedback.FormatTitle("1.16.44", 4, "linux"))
	require.Equal(t, "Feedback: v1.17.0-rc1+dirty | 1/5 | darwin", feedback.FormatTitle("1.17.0-rc1+dirty", 1, "darwin"))
	got := feedback.FormatTitle("1.0\n@everyone <b>x</b> [link](http://e)", 9, "lin ux\r\n#600")
	require.NotContains(t, got, "\n")
	require.NotContains(t, got, "@")
	require.NotContains(t, got, "<")
	require.NotContains(t, got, "#")
	require.NotContains(t, got, "](")
	require.Contains(t, got, "| 5/5 |", "rating is clamped to 1..5")
	require.LessOrEqual(t, len(feedback.FormatTitle(strings.Repeat("9", 500), 3, strings.Repeat("x", 500))), 90)
	require.Equal(t, "Feedback: v? | 1/5 | ?", feedback.FormatTitle("", 0, ""))
}
