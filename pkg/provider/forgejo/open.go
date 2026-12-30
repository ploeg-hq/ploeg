package forgejo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// PullRequestURL reads the address people open the pull request at from GET
// /repos/{owner}/{repo}/pulls/{index}.
func (p *Provider) PullRequestURL(ctx context.Context, repo string, pr int) (string, error) {
	if pr <= 0 {
		return "", fmt.Errorf("forgejo: pull request number must be positive, got %d", pr)
	}
	return p.pullRequestAddress(ctx, http.MethodGet, repo, fmt.Sprintf("/pulls/%d", pr), nil)
}

// OpenPullRequest opens a pull request with POST /repos/{owner}/{repo}/pulls.
func (p *Provider) OpenPullRequest(ctx context.Context, repo string, pr provider.NewPullRequest) (string, error) {
	return p.pullRequestAddress(ctx, http.MethodPost, repo, "/pulls",
		map[string]string{"head": pr.Branch, "base": pr.Base, "title": pr.Title, "body": pr.Body})
}

func (p *Provider) pullRequestAddress(ctx context.Context, method, repo, path string, body map[string]string) (string, error) {
	base, err := p.repoBase(repo)
	if err != nil {
		return "", err
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return "", err
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, payload)
	if err != nil {
		return "", err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	p.authorize(req)
	resp, err := p.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("forgejo: %s %s%s: HTTP %d: %s", method, repo, path, resp.StatusCode, bytes.TrimSpace(snippet))
	}
	var out struct {
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("forgejo: decode %s%s: %w", repo, path, err)
	}
	return out.HTMLURL, nil
}
