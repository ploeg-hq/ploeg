package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// appLoginSuffix ends the login of a GitHub App. A review by one that gives no
// verdict is a report, not a person's request.
const appLoginSuffix = "[bot]"

func submittedByAPerson(actor string, state provider.ForgeReviewState) bool {
	return state == provider.ForgeReviewCommented && !strings.HasSuffix(actor, appLoginSuffix)
}

type reviewComment struct {
	ID                int64  `json:"id"`
	InReplyTo         int64  `json:"in_reply_to_id"`
	Body              string `json:"body"`
	Path              string `json:"path"`
	OriginalCommitID  string `json:"original_commit_id"`
	SubjectType       string `json:"subject_type"`
	Side              string `json:"side"`
	Line              int    `json:"line"`
	StartLine         int    `json:"start_line"`
	OriginalLine      int    `json:"original_line"`
	OriginalStartLine int    `json:"original_start_line"`
	User              struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (c reviewComment) place() *provider.CommentPlace {
	if c.Path == "" {
		return nil
	}
	place := &provider.CommentPlace{Path: c.Path}
	if c.SubjectType == "file" {
		return place
	}
	place.FirstLine, place.LastLine, place.Removed = c.StartLine, c.Line, c.Side == "LEFT"
	if c.Line == 0 {
		place.FirstLine, place.LastLine = c.OriginalStartLine, c.OriginalLine
	}
	if place.FirstLine == 0 {
		place.FirstLine = place.LastLine
	}
	return place
}

// lineCommentPrefix keeps the id of a comment on a line apart from the id of a
// review, which GitHub numbers by itself.
const lineCommentPrefix = "line-"

const reviewCommentPages = provider.MaxActivityEvents / perPage

// ReviewCommentsBy reads the comments one person made on lines of a pull
// request, on the newest commit they commented on. GitHub sends a review
// without them. Its REST API does not say which of them stand in a resolved
// thread, so a comment a person resolved is still among them.
func (p *Provider) ReviewCommentsBy(ctx context.Context, repo string, pr int, login string) ([]provider.ReviewComment, error) {
	base, owner, name, err := p.repoBase(repo)
	if err != nil {
		return nil, err
	}
	if err := validNumber(pr); err != nil {
		return nil, err
	}
	var newestFirst []reviewComment
	read := 0
	err = p.pages(ctx, fmt.Sprintf("%s/pulls/%d/comments?sort=created&direction=desc&per_page=%d", base, pr, perPage), owner, name, reviewCommentPages,
		func(raw json.RawMessage) (bool, error) {
			read++
			var page []reviewComment
			if err := json.Unmarshal(raw, &page); err != nil {
				return false, err
			}
			for _, c := range page {
				if !strings.EqualFold(c.User.Login, login) {
					continue
				}
				if len(newestFirst) > 0 && newestFirst[0].OriginalCommitID != c.OriginalCommitID {
					return false, nil
				}
				newestFirst = append(newestFirst, c)
			}
			return read < reviewCommentPages, nil
		})
	if err != nil {
		return nil, fmt.Errorf("github: review comments of %s#%d: %w", repo, pr, err)
	}
	comments := make([]provider.ReviewComment, 0, len(newestFirst))
	for _, c := range newestFirst {
		comments = append(comments, provider.ReviewComment{ID: lineCommentPrefix + strconv.FormatInt(c.ID, 10), Body: c.Body, Place: c.place(), Reply: c.InReplyTo > 0})
	}
	slices.Reverse(comments)
	return comments, nil
}

// RequestReview asks people for another review. GitHub refuses a whole request
// for one person it cannot ask, such as the author of the pull request, so each
// is asked apart.
func (p *Provider) RequestReview(ctx context.Context, repo string, pr int, reviewers []string) error {
	base, owner, name, err := p.repoBase(repo)
	if err != nil {
		return err
	}
	if err := validNumber(pr); err != nil {
		return err
	}
	if len(reviewers) == 0 {
		return fmt.Errorf("github: nobody to ask for a review of %s#%d", repo, pr)
	}
	return provider.EachReviewer(reviewers, func(reviewer string) error {
		return p.call(ctx, http.MethodPost, fmt.Sprintf("%s/pulls/%d/requested_reviewers", base, pr), owner, name,
			map[string][]string{"reviewers": {reviewer}}, nil)
	})
}
