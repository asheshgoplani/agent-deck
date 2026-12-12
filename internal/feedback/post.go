package feedback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Where feedback goes. Each rating opens its own discussion in the
// Feedback category (General until the owner creates Feedback), so a new
// post notifies only the repository's watchers and maintainers, and a
// reply notifies only that thread's poster. Commenting on the shared
// Feedback Hub (#600) e-mailed every earlier poster on every new comment,
// so Post never comments there.
const (
	RepoOwner = "asheshgoplani"
	RepoName  = "agent-deck"

	// FeedbackCategorySlug is the discussion category new feedback opens
	// threads in. The repository owner creates it (GitHub has no API for
	// that); until then Post uses FallbackCategorySlug.
	FeedbackCategorySlug = "feedback"

	// FallbackCategorySlug is used while the Feedback category does not
	// exist. General is an open-ended category: anyone can start a thread
	// (Announcements is maintainer-only), it has no answer marking (Q&A
	// would show every rating as an unanswered question) and it is not the
	// Ideas category, which holds the hub and feature requests.
	FallbackCategorySlug = "general"

	// FeedbackCategoryURL lists every feedback thread.
	FeedbackCategoryURL = "https://github.com/asheshgoplani/agent-deck/discussions/categories/feedback"

	// HubURL is the Feedback Hub discussion (#600): the old shared thread.
	// Post never writes to it.
	HubURL = "https://github.com/asheshgoplani/agent-deck/discussions/600"

	// ghHost pins every call to github.com, so a GH_HOST pointing at an
	// enterprise host with a same-named repository cannot receive the post.
	ghHost = "github.com"

	// lookupQuery asks for the repository and both categories in one
	// call; a missing category comes back null with a NOT_FOUND error at
	// its alias. The aliases are the slugs.
	lookupQuery = `query($owner:String!,$name:String!){repository(owner:$owner,name:$name){id ` +
		FeedbackCategorySlug + `:discussionCategory(slug:"` + FeedbackCategorySlug + `"){id} ` +
		FallbackCategorySlug + `:discussionCategory(slug:"` + FallbackCategorySlug + `"){id}}}`
	createQuery = `mutation($repo:ID!,$cat:ID!,$title:String!,$body:String!){createDiscussion(input:{repositoryId:$repo,categoryId:$cat,title:$title,body:$body}){discussion{url}}}`

	maxTitlePart = 32
)

// postedURL is the only URL shape shown to the user: a discussion or a
// discussion comment of this repository. Anything else (including control
// or bidi characters a broken gh could return) is dropped.
var postedURL = regexp.MustCompile(`^https://github\.com/asheshgoplani/agent-deck/discussions/[0-9]+(#discussioncomment-[0-9]+)?$`)

// ErrPostUnconfirmed marks a post whose create call was stopped (time cap
// or cancel) while it may already have reached GitHub: the discussion may
// exist, so the caller must not say "not sent".
var ErrPostUnconfirmed = errors.New("the post was stopped while being created and may have been sent")

// errNotStarted marks a gh call that was never started because ctx was
// already done.
var errNotStarted = errors.New("gh not started")

// PostResult says where a feedback post landed.
type PostResult struct {
	// URL of the new discussion. Empty when gh answered with a URL
	// outside this repository's discussions.
	URL string
	// Category is the slug of the category the thread was opened in:
	// FeedbackCategorySlug, or FallbackCategorySlug while Feedback does
	// not exist.
	Category string
}

// Post publishes one feedback rating through gh. It looks up the
// Feedback and General categories in one query, then opens a discussion
// titled by FormatTitle with the FormatComment body in Feedback (General
// while Feedback does not exist). Any failure (gh missing, not logged in,
// network, rate limit, neither category present) returns an error and
// posts nothing, so the caller can keep the user's text. It never
// comments on the shared hub (#600) and never falls back to the clipboard
// or a browser.
func (s *Sender) Post(version string, rating int, goos, goarch, comment string) (PostResult, error) {
	return s.PostContext(context.Background(), version, rating, goos, goarch, comment)
}

// PostContext is Post with a context: no gh call starts once ctx is done,
// and with GhOutputContext (NewSender's runner) a running gh is killed. A
// create call stopped that way returns ErrPostUnconfirmed. A GhOutput set
// by the caller wins over GhOutputContext and is not interrupted.
func (s *Sender) PostContext(ctx context.Context, version string, rating int, goos, goarch, comment string) (PostResult, error) {
	var run func(args ...string) ([]byte, error)
	switch {
	case s.GhOutput != nil:
		run = func(args ...string) ([]byte, error) {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("%w: %w", errNotStarted, err)
			}
			return s.GhOutput(args...)
		}
	case s.GhOutputContext != nil:
		run = func(args ...string) ([]byte, error) {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("%w: %w", errNotStarted, err)
			}
			return s.GhOutputContext(ctx, args...)
		}
	default:
		return PostResult{}, errors.New("gh runner is not set")
	}
	if err := ctx.Err(); err != nil {
		return PostResult{}, err
	}
	body := FormatComment(version, rating, goos, goarch, comment)

	repoID, catID, slug, err := lookupCategory(run)
	if err != nil {
		return PostResult{}, err
	}

	out, err := run("api", "graphql", "--hostname", ghHost,
		"-f", "query="+createQuery,
		"-f", "repo="+repoID,
		"-f", "cat="+catID,
		"-f", "title="+FormatTitle(version, rating, goos),
		"-f", "body="+body,
	)
	if err != nil {
		if ctx.Err() != nil && !errors.Is(err, errNotStarted) {
			return PostResult{}, fmt.Errorf("opening a feedback discussion: %w: %w", ErrPostUnconfirmed, err)
		}
		return PostResult{}, fmt.Errorf("opening a feedback discussion: %w", err)
	}
	var r struct {
		Data struct {
			CreateDiscussion struct {
				Discussion struct{ URL string } `json:"discussion"`
			} `json:"createDiscussion"`
		} `json:"data"`
	}
	_ = json.Unmarshal(out, &r)
	return PostResult{URL: safeURL(r.Data.CreateDiscussion.Discussion.URL), Category: slug}, nil
}

// lookupCategory asks GitHub, in one query, for the repository and the
// Feedback and General categories, and picks Feedback, else General. A
// category counts as missing only when GitHub answered NOT_FOUND for it;
// any other failure, or neither category, is an error.
func lookupCategory(run func(args ...string) ([]byte, error)) (repoID, catID, slug string, err error) {
	out, lookupErr := run("api", "graphql", "--hostname", ghHost,
		"-f", "query="+lookupQuery,
		"-f", "owner="+RepoOwner,
		"-f", "name="+RepoName,
	)
	repoID, catID, slug, err = parseLookup(out, lookupErr != nil)
	if err != nil {
		if lookupErr != nil {
			return "", "", "", fmt.Errorf("finding the feedback discussion category: %w (%v)", lookupErr, err)
		}
		return "", "", "", fmt.Errorf("finding the feedback discussion category: %w", err)
	}
	return repoID, catID, slug, nil
}

// parseLookup reads the category lookup. ghFailed says gh exited non-zero,
// which it does whenever the reply carries GraphQL errors; that is fine
// only when every error is a NOT_FOUND for one of the two categories.
func parseLookup(out []byte, ghFailed bool) (repoID, catID, slug string, err error) {
	type category struct {
		ID string `json:"id"`
	}
	var r struct {
		Data struct {
			Repository *struct {
				ID       string    `json:"id"`
				Feedback *category `json:"feedback"`
				General  *category `json:"general"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type string   `json:"type"`
			Path []string `json:"path"`
		} `json:"errors"`
	}
	if jerr := json.Unmarshal(out, &r); jerr != nil {
		return "", "", "", fmt.Errorf("reading gh output: %w", jerr)
	}
	repo := r.Data.Repository
	if repo == nil || repo.ID == "" {
		return "", "", "", errors.New("repository not found in gh output")
	}
	notFound := map[string]bool{}
	for _, e := range r.Errors {
		if e.Type == "NOT_FOUND" && len(e.Path) == 2 && e.Path[0] == "repository" &&
			(e.Path[1] == FeedbackCategorySlug || e.Path[1] == FallbackCategorySlug) {
			notFound[e.Path[1]] = true
			continue
		}
		typ := e.Type
		if typ == "" {
			typ = "untyped"
		}
		return "", "", "", fmt.Errorf("gh output carries a GraphQL error (%s)", typ)
	}
	if ghFailed && len(notFound) == 0 {
		return "", "", "", errors.New("gh failed without a category answer")
	}
	pick := func(c *category, name string) (string, bool, error) {
		if c != nil && c.ID != "" {
			return c.ID, true, nil
		}
		if notFound[name] {
			return "", false, nil
		}
		return "", false, fmt.Errorf("%s category not in gh output", name)
	}
	id, ok, err := pick(repo.Feedback, FeedbackCategorySlug)
	if err != nil {
		return "", "", "", err
	}
	if ok {
		return repo.ID, id, FeedbackCategorySlug, nil
	}
	id, ok, err = pick(repo.General, FallbackCategorySlug)
	if err != nil {
		return "", "", "", err
	}
	if ok {
		return repo.ID, id, FallbackCategorySlug, nil
	}
	return "", "", "", fmt.Errorf("no %q or %q discussion category in %s/%s", FeedbackCategorySlug, FallbackCategorySlug, RepoOwner, RepoName)
}

// safeURL returns u only when it points into this repository's
// discussions; anything else is dropped rather than shown.
func safeURL(u string) string {
	if postedURL.MatchString(u) {
		return u
	}
	return ""
}

// FormatTitle builds a feedback thread title such as
// "Feedback: v1.16.44 | 4/5 | linux", which reads alone in any category
// list or notification. It never contains the user's comment; the
// version and OS are cut to [A-Za-z0-9.+-] and 32 characters, and the
// rating is clamped to 1..5, so the title cannot carry mentions, links,
// markup or line breaks.
func FormatTitle(version string, rating int, goos string) string {
	if rating < 1 {
		rating = 1
	}
	if rating > 5 {
		rating = 5
	}
	return fmt.Sprintf("Feedback: v%s | %d/5 | %s", titlePart(version), rating, titlePart(goos))
}

func titlePart(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= maxTitlePart {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '+', r == '-':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "?"
	}
	return b.String()
}
