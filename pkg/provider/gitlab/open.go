package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// PullRequestURL reads the address people open the merge request at from GET
// /projects/:id/merge_requests/:iid.
func (p *Provider) PullRequestURL(ctx context.Context, repo string, mr int) (string, error) {
	if mr <= 0 {
		return "", fmt.Errorf("gitlab: merge request iid must be positive, got %d", mr)
	}
	return p.mergeRequestAddress(ctx, http.MethodGet, repo, fmt.Sprintf("/%d", mr), nil)
}

// OpenPullRequest opens a merge request with POST
// /projects/:id/merge_requests.
func (p *Provider) OpenPullRequest(ctx context.Context, repo string, pr provider.NewPullRequest) (string, error) {
	return p.mergeRequestAddress(ctx, http.MethodPost, repo, "",
		map[string]string{"source_branch": pr.Branch, "target_branch": pr.Base, "title": pr.Title, "description": pr.Body})
}

func (p *Provider) mergeRequestAddress(ctx context.Context, method, repo, path string, body map[string]string) (string, error) {
	if err := validRepo(repo); err != nil {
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
	endpoint := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests%s", strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), path)
	req, err := http.NewRequestWithContext(ctx, method, endpoint, payload)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := p.authorize(req); err != nil {
		return "", err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("gitlab: %s merge_requests%s of %s: HTTP %d: %s", method, path, repo, resp.StatusCode, bytes.TrimSpace(snippet))
	}
	var out struct {
		WebURL string `json:"web_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("gitlab: decode merge_requests%s of %s: %w", path, repo, err)
	}
	return out.WebURL, nil
}
