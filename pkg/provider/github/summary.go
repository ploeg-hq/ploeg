package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/githubapi"
	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func (pr pullRequest) summary(repo string) provider.PullRequestSummary {
	return provider.PullRequestSummary{Number: pr.Number, Title: pr.Title, Body: pr.Body, Author: pr.User.name(),
		Draft: pr.Draft != nil && *pr.Draft, HeadBranch: pr.Head.Ref, HeadSHA: pr.Head.SHA, BaseBranch: pr.Base.Ref, URL: pr.HTMLURL,
		FromFork:  pr.Head.Repo == nil || !strings.EqualFold(pr.Head.Repo.FullName, repo),
		UpdatedAt: provider.ForgeTimeOrZero(pr.UpdatedAt)}
}

// ListOpenPullRequests lists the open pull requests of repo whose head is a
// branch of repo itself, from GET /repos/{owner}/{repo}/pulls?state=open page
// by page (ADR-0109). A pull request from a fork, and one whose fork was
// deleted, is left out.
func (p *Provider) ListOpenPullRequests(ctx context.Context, repo string) ([]provider.PullRequestSummary, error) {
	base, owner, name, err := p.repoBase(repo)
	if err != nil {
		return nil, err
	}
	query := url.Values{"state": {"open"}, "per_page": {fmt.Sprint(perPage)}}
	var out []provider.PullRequestSummary
	err = p.pages(ctx, base+"/pulls?"+query.Encode(), owner, name, maxOpenPullRequestPages, func(raw json.RawMessage) (bool, error) {
		var pulls []pullRequest
		if err := json.Unmarshal(raw, &pulls); err != nil {
			return false, err
		}
		for _, pr := range pulls {
			if summary := pr.summary(repo); !summary.FromFork {
				out = append(out, summary)
			}
		}
		return true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("github: open pull requests of %s: %w", repo, err)
	}
	return out, nil
}

// PullRequestSummary reads one pull request with its title and description
// from GET /repos/{owner}/{repo}/pulls/{number}.
func (p *Provider) PullRequestSummary(ctx context.Context, repo string, number int) (provider.PullRequestSummary, error) {
	pr, err := p.pull(ctx, repo, number)
	if githubapi.StatusOf(err) == http.StatusNotFound {
		err = provider.NotFound(err)
	}
	if err != nil {
		return provider.PullRequestSummary{}, err
	}
	return pr.summary(repo), nil
}
