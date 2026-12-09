package feedback

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Where feedback goes. Each rating opens its own discussion in the
// Feedback category, so a new post notifies only the repository's
// watchers and maintainers, and a reply notifies only that thread's
// poster. Commenting on the shared Feedback Hub (#600) e-mailed every
// earlier poster on every new comment.
const (
	RepoOwner = "asheshgoplani"
	RepoName  = "agent-deck"

	// FeedbackCategorySlug is the discussion category new feedback opens
	// threads in. The repository owner creates it; until then Post falls
	// back to a comment on the Feedback Hub (#600).
	FeedbackCategorySlug = "feedback"

	// FeedbackCategoryURL lists every feedback thread.
	FeedbackCategoryURL = "https://github.com/asheshgoplani/agent-deck/discussions/categories/feedback"

	// HubURL is the Feedback Hub discussion (#600), the landing page and
	// the fallback target.
	HubURL = "https://github.com/asheshgoplani/agent-deck/discussions/600"

	// ghHost pins every call to github.com, so a GH_HOST pointing at an
	// enterprise host with a same-named repository cannot receive the post.
	ghHost = "github.com"

	lookupQuery  = `query($owner:String!,$name:String!,$slug:String!){repository(owner:$owner,name:$name){id discussionCategory(slug:$slug){id}}}`
	createQuery  = `mutation($repo:ID!,$cat:ID!,$title:String!,$body:String!){createDiscussion(input:{repositoryId:$repo,categoryId:$cat,title:$title,body:$body}){discussion{url}}}`
	commentQuery = `mutation($id:ID!,$body:String!){addDiscussionComment(input:{discussionId:$id,body:$body}){comment{url}}}`

	maxTitlePart = 32
)

// postedURL is the only URL shape shown to the user: a discussion or a
// discussion comment of this repository. Anything else (including control
// or bidi characters a broken gh could return) is dropped.
var postedURL = regexp.MustCompile(`^https://github\.com/asheshgoplani/agent-deck/discussions/[0-9]+(#discussioncomment-[0-9]+)?$`)

// PostResult says where a feedback post landed.
type PostResult struct {
	// URL of the new discussion (or the #600 comment). Empty when gh
	// answered with a URL outside this repository's discussions.
	URL string
	// OwnThread is true when the post opened its own discussion, false
	// when it fell back to a comment on the Feedback Hub (#600).
	OwnThread bool
}

// Post publishes one feedback rating through gh. It looks up the
// Feedback category, then opens a discussion titled by FormatTitle with
// the FormatComment body. When the category does not exist it comments on
// #600 instead. Any other failure (gh missing, not logged in, network,
// rate limit) returns an error and posts nothing, so the caller can keep
// the user's text. It never falls back to the clipboard or a browser.
func (s *Sender) Post(version string, rating int, goos, goarch, comment string) (PostResult, error) {
	run := s.GhOutput
	if run == nil {
		return PostResult{}, errors.New("gh runner is not set")
	}
	body := FormatComment(version, rating, goos, goarch, comment)

	out, lookupErr := run("api", "graphql", "--hostname", ghHost,
		"-f", "query="+lookupQuery,
		"-f", "owner="+RepoOwner,
		"-f", "name="+RepoName,
		"-f", "slug="+FeedbackCategorySlug,
	)
	repoID, catID, missing, err := parseLookup(out)
	if err != nil {
		if lookupErr != nil {
			return PostResult{}, fmt.Errorf("finding the feedback category: %w (%v)", lookupErr, err)
		}
		return PostResult{}, fmt.Errorf("finding the feedback category: %w", err)
	}
	if lookupErr != nil && !missing {
		return PostResult{}, fmt.Errorf("finding the feedback category: %w", lookupErr)
	}

	if missing {
		out, err := run("api", "graphql", "--hostname", ghHost,
			"-f", "query="+commentQuery,
			"-f", "id="+DiscussionNodeID,
			"-f", "body="+body,
		)
		if err != nil {
			return PostResult{}, fmt.Errorf("posting to the feedback hub: %w", err)
		}
		var r struct {
			Data struct {
				AddDiscussionComment struct {
					Comment struct{ URL string } `json:"comment"`
				} `json:"addDiscussionComment"`
			} `json:"data"`
		}
		_ = json.Unmarshal(out, &r)
		return PostResult{URL: safeURL(r.Data.AddDiscussionComment.Comment.URL)}, nil
	}

	out, err = run("api", "graphql", "--hostname", ghHost,
		"-f", "query="+createQuery,
		"-f", "repo="+repoID,
		"-f", "cat="+catID,
		"-f", "title="+FormatTitle(version, rating, goos),
		"-f", "body="+body,
	)
	if err != nil {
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
	return PostResult{URL: safeURL(r.Data.CreateDiscussion.Discussion.URL), OwnThread: true}, nil
}

// parseLookup reads the category lookup. missing is true only when the
// repository resolved and GitHub said the category slug does not exist.
func parseLookup(out []byte) (repoID, catID string, missing bool, err error) {
	var r struct {
		Data struct {
			Repository *struct {
				ID                 string `json:"id"`
				DiscussionCategory *struct {
					ID string `json:"id"`
				} `json:"discussionCategory"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type string   `json:"type"`
			Path []string `json:"path"`
		} `json:"errors"`
	}
	if jerr := json.Unmarshal(out, &r); jerr != nil {
		return "", "", false, fmt.Errorf("reading gh output: %w", jerr)
	}
	repo := r.Data.Repository
	if repo == nil || repo.ID == "" {
		return "", "", false, errors.New("repository not found in gh output")
	}
	if repo.DiscussionCategory != nil && repo.DiscussionCategory.ID != "" {
		return repo.ID, repo.DiscussionCategory.ID, false, nil
	}
	for _, e := range r.Errors {
		if e.Type == "NOT_FOUND" && len(e.Path) == 2 && e.Path[1] == "discussionCategory" {
			return repo.ID, "", true, nil
		}
	}
	return "", "", false, errors.New("feedback category not in gh output")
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
// "v1.16.44 | 4/5 | linux". It never contains the user's comment; the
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
	return fmt.Sprintf("v%s | %d/5 | %s", titlePart(version), rating, titlePart(goos))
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
