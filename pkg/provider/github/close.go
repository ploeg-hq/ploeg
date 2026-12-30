package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const maxOpenPullRequestPages = 10

// OpenPullRequests lists the open pull requests of repo whose head is branch
// in repo itself, asking GitHub with head=owner:branch.
func (p *Provider) OpenPullRequests(ctx context.Context, repo, branch string) ([]int, error) {
	base, owner, name, err := p.repoBase(repo)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		return nil, fmt.Errorf("github: open pull requests of %s: branch is empty", repo)
	}
	query := url.Values{"state": {"open"}, "head": {owner + ":" + branch}, "per_page": {fmt.Sprint(perPage)}}
	var out []int
	err = p.pages(ctx, base+"/pulls?"+query.Encode(), owner, name, maxOpenPullRequestPages, func(raw json.RawMessage) (bool, error) {
		var pulls []struct {
			Number int `json:"number"`
			Head   ref `json:"head"`
		}
		if err := json.Unmarshal(raw, &pulls); err != nil {
			return false, err
		}
		for _, pr := range pulls {
			if pr.Head.Ref == branch && pr.Head.Repo != nil && strings.EqualFold(pr.Head.Repo.FullName, repo) {
				out = append(out, pr.Number)
			}
		}
		return true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("github: open pull requests of %s: %w", repo, err)
	}
	return out, nil
}

// ClosePullRequest closes a pull request with PATCH /repos/{owner}/{repo}/pulls/{number}.
// Its branch stays.
func (p *Provider) ClosePullRequest(ctx context.Context, repo string, pr int) error {
	return p.setPullRequestState(ctx, repo, pr, "close", "closed")
}

// ReopenPullRequest opens a closed pull request again with PATCH
// /repos/{owner}/{repo}/pulls/{number}. GitHub refuses one whose branch is
// gone or was pushed over since.
func (p *Provider) ReopenPullRequest(ctx context.Context, repo string, pr int) error {
	return p.setPullRequestState(ctx, repo, pr, "reopen", "open")
}

func (p *Provider) setPullRequestState(ctx context.Context, repo string, pr int, does, state string) error {
	base, owner, name, err := p.repoBase(repo)
	if err != nil {
		return err
	}
	if err := validNumber(pr); err != nil {
		return err
	}
	if err := p.call(ctx, http.MethodPatch, fmt.Sprintf("%s/pulls/%d", base, pr), owner, name,
		map[string]string{"state": state}, nil); err != nil {
		return fmt.Errorf("github: %s %s#%d: %w", does, repo, pr, err)
	}
	return nil
}

const markReadyMutation = `mutation($id: ID!) { markPullRequestReadyForReview(input: {pullRequestId: $id}) { pullRequest { isDraft } } }`

// MarkPullRequestReady takes the draft mark off a pull request. GitHub has
// no REST call for that, so it asks GraphQL's markPullRequestReadyForReview.
func (p *Provider) MarkPullRequestReady(ctx context.Context, repo string, pr int) error {
	_, owner, name, err := p.repoBase(repo)
	if err != nil {
		return err
	}
	pull, err := p.pull(ctx, repo, pr)
	if err != nil {
		return err
	}
	if pull.Draft == nil || !*pull.Draft {
		return nil
	}
	var answer struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := p.call(ctx, http.MethodPost, p.graphQL(), owner, name,
		map[string]any{"query": markReadyMutation, "variables": map[string]string{"id": pull.NodeID}}, &answer); err != nil {
		return fmt.Errorf("github: mark %s#%d ready: %w", repo, pr, err)
	}
	if len(answer.Errors) > 0 {
		return fmt.Errorf("github: mark %s#%d ready: %s", repo, pr, answer.Errors[0].Message)
	}
	return nil
}

// graphQL is the GraphQL endpoint beside the REST API: GitHub Enterprise
// Server answers REST on /api/v3 and GraphQL on /api/graphql.
func (p *Provider) graphQL() string {
	return strings.TrimSuffix(p.api(), "/v3") + "/graphql"
}
