package github

import (
	"context"
	"fmt"
	"net/http"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

type pullRequestAddress struct {
	HTMLURL string `json:"html_url"`
}

// PullRequestURL reads the address people open the pull request at from GET
// /repos/{owner}/{repo}/pulls/{number}.
func (p *Provider) PullRequestURL(ctx context.Context, repo string, pr int) (string, error) {
	if err := validNumber(pr); err != nil {
		return "", err
	}
	return p.pullRequestAddress(ctx, http.MethodGet, repo, fmt.Sprintf("/pulls/%d", pr), nil)
}

// OpenPullRequest opens a pull request with POST /repos/{owner}/{repo}/pulls.
func (p *Provider) OpenPullRequest(ctx context.Context, repo string, pr provider.NewPullRequest) (string, error) {
	return p.pullRequestAddress(ctx, http.MethodPost, repo, "/pulls",
		map[string]string{"head": pr.Branch, "base": pr.Base, "title": pr.Title, "body": pr.Body})
}

func (p *Provider) pullRequestAddress(ctx context.Context, method, repo, path string, body any) (string, error) {
	base, owner, name, err := p.repoBase(repo)
	if err != nil {
		return "", err
	}
	var out pullRequestAddress
	if err := p.call(ctx, method, base+path, owner, name, body, &out); err != nil {
		return "", fmt.Errorf("github: %s %s%s: %w", method, repo, path, err)
	}
	return out.HTMLURL, nil
}
