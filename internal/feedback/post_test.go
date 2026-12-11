package feedback_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/feedback"
	"github.com/stretchr/testify/require"
)

// fakeGh scripts `gh api graphql` replies by the GraphQL operation the
// call carries and records every call.
type fakeGh struct {
	calls [][]string
	// lookupOut/lookupErr answer the one category lookup query, which
	// asks for the feedback and the general category at once.
	lookupOut string
	lookupErr error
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

// Lookup replies in the shape GitHub sends for the aliased query (generalOnly
// and neither were captured from the real API on 2026-12-11: gh exits 1 and
// prints the data with one NOT_FOUND error per missing category).
const (
	lookupBoth    = `{"data":{"repository":{"id":"R_kgDOQh82-g","feedback":{"id":"DIC_feedback123"},"general":{"id":"DIC_general456"}}}}`
	lookupFbOnly  = `{"data":{"repository":{"id":"R_kgDOQh82-g","feedback":{"id":"DIC_feedback123"},"general":null}},"errors":[{"type":"NOT_FOUND","path":["repository","general"],"message":"Could not resolve to a DiscussionCategory with the slug general."}]}`
	lookupGenOnly = `{"data":{"repository":{"id":"R_kgDOQh82-g","feedback":null,"general":{"id":"DIC_general456"}}},"errors":[{"type":"NOT_FOUND","path":["repository","feedback"],"locations":[{"line":1,"column":76}],"message":"Could not resolve to a DiscussionCategory with the slug feedback."}]}`
	lookupNeither = `{"data":{"repository":{"id":"R_kgDOQh82-g","feedback":null,"general":null}},"errors":[{"type":"NOT_FOUND","path":["repository","feedback"],"message":"Could not resolve to a DiscussionCategory with the slug feedback."},{"type":"NOT_FOUND","path":["repository","general"],"message":"Could not resolve to a DiscussionCategory with the slug general."}]}`
	createOK      = `{"data":{"createDiscussion":{"discussion":{"url":"https://github.com/asheshgoplani/agent-deck/discussions/3601"}}}}`
	commentOK     = `{"data":{"addDiscussionComment":{"comment":{"url":"https://github.com/asheshgoplani/agent-deck/discussions/600#discussioncomment-1"}}}}`
)

// lookupFound is the reply once the owner has created the Feedback category.
const lookupFound = lookupBoth

// The core fix: a post opens its own discussion in the Feedback category
// instead of commenting on the shared #600 thread.
func TestPost_CreatesOwnDiscussionInFeedbackCategory(t *testing.T) {
	for name, out := range map[string]string{"both": lookupBoth, "feedback only": lookupFbOnly} {
		t.Run(name, func(t *testing.T) {
			f := &fakeGh{lookupOut: out, createOut: createOK}
			if out == lookupFbOnly {
				f.lookupErr = errors.New("exit status 1")
			}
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

			// The one lookup asks for both categories in the agent-deck repo.
			lookup := f.calls[0]
			lq, _ := argValue(lookup, "query")
			owner, _ := argValue(lookup, "owner")
			name, _ := argValue(lookup, "name")
			require.Contains(t, lq, `discussionCategory(slug:"feedback")`)
			require.Contains(t, lq, `discussionCategory(slug:"general")`)
			require.Equal(t, "asheshgoplani", owner)
			require.Equal(t, "agent-deck", name)
		})
	}
}

// Until the owner creates the Feedback category, a post opens its own
// thread in General instead, with ONE lookup (the E2E run showed three
// sequential gh calls outlasting the TUI's 2s dialog). It never comments on
// the shared hub (#600): every comment there e-mailed everyone who ever
// posted feedback.
func TestPost_FallsBackToGeneralWhenFeedbackCategoryMissing(t *testing.T) {
	f := &fakeGh{lookupOut: lookupGenOnly, lookupErr: errors.New("exit status 1"), createOut: createOK}
	res, err := f.sender().Post("1.16.44", 5, "darwin", "arm64", "")
	require.NoError(t, err)
	require.Equal(t, feedback.FallbackCategorySlug, res.Category)
	require.Equal(t, "general", feedback.FallbackCategorySlug)
	require.Equal(t, "https://github.com/asheshgoplani/agent-deck/discussions/3601", res.URL)
	require.Len(t, f.calls, 2, "one lookup, one create")
	q, _ := argValue(f.calls[1], "query")
	require.Contains(t, q, "createDiscussion")
	cat, _ := argValue(f.calls[1], "cat")
	require.Equal(t, "DIC_general456", cat)
	title, _ := argValue(f.calls[1], "title")
	require.Equal(t, "Feedback: v1.16.44 | 5/5 | darwin", title)
	assertNeverTouchesHub(t, f.calls)
}

// With neither category the post fails and nothing is posted (the caller
// keeps the text); it must not fall back to #600.
func TestPost_NoCategoryFailsWithoutPosting(t *testing.T) {
	f := &fakeGh{lookupOut: lookupNeither, lookupErr: errors.New("exit status 1"), commentOut: commentOK}
	_, err := f.sender().Post("1.16.44", 5, "darwin", "arm64", "keep me")
	require.Error(t, err)
	require.Len(t, f.calls, 1, "one lookup, no post")
	assertNeverTouchesHub(t, f.calls)
}

// A missing Feedback category with a General that is null for any reason
// other than NOT_FOUND (a partial failure) posts nothing either.
func TestPost_GeneralLookupFailureDoesNotPost(t *testing.T) {
	out := `{"data":{"repository":{"id":"R_kgDOQh82-g","feedback":null,"general":null}},"errors":[{"type":"NOT_FOUND","path":["repository","feedback"]},{"type":"FORBIDDEN","path":["repository","general"]}]}`
	f := &fakeGh{lookupOut: out, lookupErr: errors.New("exit status 1")}
	_, err := f.sender().Post("1.16.44", 5, "darwin", "arm64", "keep me")
	require.Error(t, err)
	require.Len(t, f.calls, 1)
	assertNeverTouchesHub(t, f.calls)
}

// A Feedback category that is null without a NOT_FOUND for it is not a
// missing category: post nothing rather than guess General.
func TestPost_FeedbackNullWithoutNotFoundDoesNotPost(t *testing.T) {
	out := `{"data":{"repository":{"id":"R_kgDOQh82-g","feedback":null,"general":{"id":"DIC_general456"}}},"errors":[{"type":"FORBIDDEN","path":["repository","feedback"]}]}`
	f := &fakeGh{lookupOut: out, lookupErr: errors.New("exit status 1")}
	_, err := f.sender().Post("1.16.44", 5, "darwin", "arm64", "keep me")
	require.Error(t, err)
	require.Len(t, f.calls, 1)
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
		"auth":               {lookupOut: "", lookupErr: errors.New("exit status 4")},
		"ratelimit":          {lookupOut: `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, lookupErr: errors.New("exit status 1")},
		"garbage":            {lookupOut: "not json", lookupErr: nil},
		"no-repo":            {lookupOut: `{"data":{"repository":null}}`, lookupErr: nil},
		"both-but-gh-failed": {lookupOut: lookupBoth, lookupErr: errors.New("exit status 1")},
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

// PostContext hands its context to every gh call, so the TUI's deadline
// stops a hanging gh, and once the context is done no further call starts.
func TestPostContext_StopsAtDeadline(t *testing.T) {
	var calls int
	s := feedback.NewSender()
	s.GhOutputContext = func(ctx context.Context, args ...string) ([]byte, error) {
		calls++
		<-ctx.Done() // a hanging gh, killed at the deadline
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := s.PostContext(ctx, "1.16.44", 3, "linux", "amd64", "keep me")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, 1, calls, "no create after the lookup hit the deadline")

	// A context that is already done starts no gh at all, even through the
	// plain GhOutput runner that cannot take a context.
	f := &fakeGh{lookupOut: lookupFound, createOut: createOK}
	done, stop := context.WithCancel(context.Background())
	stop()
	_, err = f.sender().PostContext(done, "1.16.44", 3, "linux", "amd64", "")
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, f.calls)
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

// A GhOutput a caller sets on NewSender() is the runner Post uses: the
// default context runner must never bypass it (review F1 on bd860209: tests
// that mocked GhOutput on NewSender() ran the real gh).
func TestPost_CallerGhOutputWinsOverDefaultRunner(t *testing.T) {
	s := feedback.NewSender()
	require.Nil(t, s.GhOutput, "NewSender must leave GhOutput for callers")
	require.NotNil(t, s.GhOutputContext)
	var calls int
	s.GhOutputContext = func(ctx context.Context, args ...string) ([]byte, error) {
		t.Fatal("the default runner ran although GhOutput was set")
		return nil, nil
	}
	f := &fakeGh{lookupOut: lookupFound, createOut: createOK}
	s.GhOutput = func(args ...string) ([]byte, error) { calls++; return f.run(args...) }
	_, err := s.Post("1.16.44", 3, "linux", "amd64", "")
	require.NoError(t, err)
	require.Equal(t, 2, calls)
}

// A create call stopped by the deadline may already have reached GitHub:
// PostContext says so (ErrPostUnconfirmed) instead of a plain failure. A
// lookup stopped by the deadline posted nothing and is not unconfirmed.
func TestPostContext_StoppedCreateIsUnconfirmed(t *testing.T) {
	run := func(blockOn string) error {
		s := feedback.NewSender()
		s.GhOutputContext = func(ctx context.Context, args ...string) ([]byte, error) {
			if strings.Contains(strings.Join(args, " "), blockOn) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return []byte(lookupBoth), nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := s.PostContext(ctx, "1.16.44", 3, "linux", "amd64", "x")
		return err
	}
	err := run("createDiscussion")
	require.ErrorIs(t, err, feedback.ErrPostUnconfirmed)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	err = run("discussionCategory")
	require.Error(t, err)
	require.NotErrorIs(t, err, feedback.ErrPostUnconfirmed)
}
