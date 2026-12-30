package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// Descriptions come with the list, so a page stays small enough for the
// answer limit of getJSON.
const (
	summaryPageSize = 50
	maxSummaryPages = 20
)

type mergeRequestSummary struct {
	IID         int    `json:"iid"`
	Title       string `json:"title"`
	Description string `json:"description"`
	WebURL      string `json:"web_url"`
	Draft       bool   `json:"draft"`
	Author      struct {
		Username string `json:"username"`
	} `json:"author"`
	SourceBranch    string `json:"source_branch"`
	TargetBranch    string `json:"target_branch"`
	SHA             string `json:"sha"`
	SourceProjectID int64  `json:"source_project_id"`
	TargetProjectID int64  `json:"target_project_id"`
	UpdatedAt       string `json:"updated_at"`
}

func (m mergeRequestSummary) summary() provider.PullRequestSummary {
	return provider.PullRequestSummary{Number: m.IID, Title: m.Title, Body: m.Description, Author: m.Author.Username, Draft: m.Draft,
		HeadBranch: m.SourceBranch, HeadSHA: m.SHA, BaseBranch: m.TargetBranch, URL: m.WebURL,
		FromFork: m.SourceProjectID != m.TargetProjectID, UpdatedAt: provider.ForgeTimeOrZero(m.UpdatedAt)}
}

// ListOpenPullRequests lists the open merge requests of repo whose source
// branch is in the project itself, from GET
// /projects/:id/merge_requests?state=opened page by page (ADR-0109). A merge
// request from a fork is left out.
func (p *Provider) ListOpenPullRequests(ctx context.Context, repo string) ([]provider.PullRequestSummary, error) {
	if err := validRepo(repo); err != nil {
		return nil, err
	}
	var out []provider.PullRequestSummary
	for page := 1; page <= maxSummaryPages; page++ {
		query := url.Values{"state": {"opened"}, "per_page": {fmt.Sprint(summaryPageSize)}, "page": {fmt.Sprint(page)}}
		var mrs []mergeRequestSummary
		if err := p.getJSON(ctx, p.repositoryURL(repo, "/merge_requests?"+query.Encode()), &mrs); err != nil {
			return nil, fmt.Errorf("gitlab: open merge requests of %s: %w", repo, err)
		}
		for _, mr := range mrs {
			if summary := mr.summary(); !summary.FromFork {
				out = append(out, summary)
			}
		}
		if len(mrs) < summaryPageSize {
			return out, nil
		}
	}
	return nil, fmt.Errorf("gitlab: open merge requests of %s: more than %d", repo, summaryPageSize*maxSummaryPages)
}

// PullRequestSummary reads one merge request with its title and description
// from GET /projects/:id/merge_requests/:iid.
func (p *Provider) PullRequestSummary(ctx context.Context, repo string, mr int) (provider.PullRequestSummary, error) {
	base, err := p.mergeRequestBase(repo, mr)
	if err != nil {
		return provider.PullRequestSummary{}, err
	}
	var read mergeRequestSummary
	if err := p.getJSON(ctx, base, &read); err != nil {
		if errors.Is(err, answeredStatus(http.StatusNotFound)) {
			err = provider.NotFound(err)
		}
		return provider.PullRequestSummary{}, fmt.Errorf("gitlab: read %s!%d: %w", repo, mr, err)
	}
	return read.summary(), nil
}
