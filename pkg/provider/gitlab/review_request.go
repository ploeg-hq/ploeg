package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var username = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// RequestReview asks reviewers for another review with GitLab's
// /request_review quick action, the one way its REST API has to ask somebody
// who already reviewed. GitLab carries the action out and posts no note. An
// edition that keeps one reviewer per merge request asks that one again.
func (p *Provider) RequestReview(ctx context.Context, repo string, mr int, reviewers []string) error {
	if err := validRepo(repo); err != nil {
		return err
	}
	if mr <= 0 {
		return fmt.Errorf("gitlab: merge request iid must be positive, got %d", mr)
	}
	action := "/request_review"
	for _, reviewer := range reviewers {
		if !username.MatchString(reviewer) {
			return fmt.Errorf("gitlab: %q is not a username", reviewer)
		}
		action += " @" + reviewer
	}
	if len(reviewers) == 0 {
		return fmt.Errorf("gitlab: nobody to ask for a review of %s!%d", repo, mr)
	}
	payload, err := json.Marshal(map[string]string{"body": action})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%d/notes",
		strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), mr), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if err := p.authorize(req); err != nil {
		return err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("gitlab: review request on %s!%d: HTTP %d: %s", repo, mr, resp.StatusCode, bytes.TrimSpace(body[:min(len(body), 512)]))
	}
	var done struct {
		Changes map[string]json.RawMessage `json:"commands_changes"`
		Summary []string                   `json:"summary"`
	}
	if json.Unmarshal(body, &done) == nil && len(done.Changes) == 0 && len(done.Summary) > 0 {
		return fmt.Errorf("gitlab: review request on %s!%d: %s", repo, mr, strings.Join(done.Summary, " "))
	}
	return nil
}
