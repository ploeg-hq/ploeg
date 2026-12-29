package forgejo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

type account struct {
	Login string `json:"login"`
}

type submittedReview struct {
	ID        int64   `json:"id"`
	State     string  `json:"state"`
	CommitID  string  `json:"commit_id"`
	Dismissed bool    `json:"dismissed"`
	Comments  int     `json:"comments_count"`
	User      account `json:"user"`
}

type reviewComment struct {
	ID       int64    `json:"id"`
	Body     string   `json:"body"`
	Path     string   `json:"path"`
	Line     int      `json:"position"`
	OldLine  int      `json:"original_position"`
	User     account  `json:"user"`
	Resolver *account `json:"resolver"`
}

func (c reviewComment) place() *provider.CommentPlace {
	if c.Path == "" {
		return nil
	}
	if c.OldLine > 0 {
		return &provider.CommentPlace{Path: c.Path, FirstLine: c.OldLine, LastLine: c.OldLine, Removed: true}
	}
	return &provider.CommentPlace{Path: c.Path, FirstLine: c.Line, LastLine: c.Line}
}

// lineCommentPrefix keeps the id of a comment on a line apart from the id of a
// review, which Forgejo numbers by itself.
const lineCommentPrefix = "line-"

// ReviewCommentsBy reads the comments one person made on lines of a pull
// request in their reviews of the newest commit they reviewed, without those in
// a resolved thread. Forgejo sends a review without them.
func (p *Provider) ReviewCommentsBy(ctx context.Context, repo string, pr int, login string) ([]provider.ReviewComment, error) {
	base, err := p.repoBase(repo)
	if err != nil {
		return nil, err
	}
	if pr <= 0 {
		return nil, fmt.Errorf("forgejo: pull request number must be positive, got %d", pr)
	}
	reviews, err := p.reviewsBy(ctx, base, pr, login)
	if err != nil {
		return nil, err
	}
	comments := []provider.ReviewComment{}
	for _, review := range reviews {
		if review.Comments == 0 || review.CommitID != reviews[len(reviews)-1].CommitID {
			continue
		}
		var onLines []reviewComment
		target := fmt.Sprintf("%s/pulls/%d/reviews/%d/comments", base, pr, review.ID)
		status, err := p.get(ctx, target, &onLines)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("forgejo: comments of review %d on %s#%d: HTTP %d", review.ID, repo, pr, status)
		}
		slices.SortFunc(onLines, func(a, b reviewComment) int { return int(a.ID - b.ID) })
		for _, c := range onLines {
			if c.Resolver == nil && strings.EqualFold(c.User.Login, login) {
				comments = append(comments, provider.ReviewComment{ID: lineCommentPrefix + strconv.FormatInt(c.ID, 10), Body: c.Body, Place: c.place()})
			}
		}
	}
	return comments, nil
}

func (p *Provider) reviewsBy(ctx context.Context, base string, pr int, login string) ([]submittedReview, error) {
	var own []submittedReview
	for page := 1; page <= reviewPages; page++ {
		var reviews []submittedReview
		status, err := p.get(ctx, fmt.Sprintf("%s/pulls/%d/reviews?page=%d&limit=%d", base, pr, page, activityPageSize), &reviews)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("forgejo: reviews of pull request %d: HTTP %d", pr, status)
		}
		for _, r := range reviews {
			if apiReviewState(r.State) != "" && !r.Dismissed && strings.EqualFold(r.User.Login, login) {
				own = append(own, r)
			}
		}
		if len(reviews) < activityPageSize {
			break
		}
	}
	return own, nil
}

// RequestReview asks people for another review with POST
// /repos/{owner}/{repo}/pulls/{index}/requested_reviewers. Forgejo refuses a
// whole request for one person it cannot ask, such as the author of the pull
// request, so each is asked apart.
func (p *Provider) RequestReview(ctx context.Context, repo string, pr int, reviewers []string) error {
	base, err := p.repoBase(repo)
	if err != nil {
		return err
	}
	if pr <= 0 {
		return fmt.Errorf("forgejo: pull request number must be positive, got %d", pr)
	}
	if len(reviewers) == 0 {
		return fmt.Errorf("forgejo: nobody to ask for a review of %s#%d", repo, pr)
	}
	return provider.EachReviewer(reviewers, func(reviewer string) error {
		return p.requestReviewBy(ctx, fmt.Sprintf("%s/pulls/%d/requested_reviewers", base, pr), reviewer)
	})
}

func (p *Provider) requestReviewBy(ctx context.Context, endpoint, reviewer string) error {
	payload, err := json.Marshal(map[string][]string{"reviewers": {reviewer}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	p.authorize(req)
	resp, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("forgejo: HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(snippet))
	}
	return nil
}
