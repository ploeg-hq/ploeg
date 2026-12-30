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

const (
	openMergeRequestsPageSize = 100
	maxOpenMergeRequestPages  = 10
)

// OpenPullRequests lists the IIDs of repo's open merge requests whose source
// branch is branch in the project itself, from GET
// /projects/:id/merge_requests?state=opened&source_branch=branch.
func (p *Provider) OpenPullRequests(ctx context.Context, repo, branch string) ([]int, error) {
	if err := validRepo(repo); err != nil {
		return nil, err
	}
	if branch == "" {
		return nil, fmt.Errorf("gitlab: open merge requests of %s: branch is empty", repo)
	}
	base := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests", strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo))
	var out []int
	for page := 1; page <= maxOpenMergeRequestPages; page++ {
		query := url.Values{"state": {"opened"}, "source_branch": {branch},
			"per_page": {fmt.Sprint(openMergeRequestsPageSize)}, "page": {fmt.Sprint(page)}}
		var mrs []struct {
			IID             int    `json:"iid"`
			SourceBranch    string `json:"source_branch"`
			SourceProjectID int64  `json:"source_project_id"`
			TargetProjectID int64  `json:"target_project_id"`
		}
		status, err := p.inspect(ctx, http.MethodGet, base+"?"+query.Encode(), &mrs)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("gitlab: open merge requests of %s: HTTP %d", repo, status)
		}
		for _, mr := range mrs {
			if mr.SourceBranch == branch && mr.SourceProjectID == mr.TargetProjectID {
				out = append(out, mr.IID)
			}
		}
		if len(mrs) < openMergeRequestsPageSize {
			return out, nil
		}
	}
	return nil, fmt.Errorf("gitlab: open merge requests of %s: more than %d pages", repo, maxOpenMergeRequestPages)
}

// ClosePullRequest closes a merge request with PUT
// /projects/:id/merge_requests/:iid and state_event close. Its branch stays.
func (p *Provider) ClosePullRequest(ctx context.Context, repo string, mr int) error {
	return p.editMergeRequest(ctx, repo, mr, "close", map[string]string{"state_event": "close"})
}

// ReopenPullRequest opens a closed merge request again with PUT
// /projects/:id/merge_requests/:iid and state_event reopen.
func (p *Provider) ReopenPullRequest(ctx context.Context, repo string, mr int) error {
	return p.editMergeRequest(ctx, repo, mr, "reopen", map[string]string{"state_event": "reopen"})
}

// draftMarks are the starts of a title GitLab reads as a draft. An older
// GitLab reads WIP instead.
var draftMarks = []string{"Draft:", "[Draft]", "(Draft)", "WIP:", "[WIP]"}

// MarkPullRequestReady takes the mark that makes a merge request a draft off
// its title: GitLab's API keeps no other one to change.
func (p *Provider) MarkPullRequestReady(ctx context.Context, repo string, mr int) error {
	endpoint, err := p.mergeRequest(repo, mr)
	if err != nil {
		return err
	}
	var found struct {
		Title          string `json:"title"`
		Draft          bool   `json:"draft"`
		WorkInProgress bool   `json:"work_in_progress"`
	}
	status, err := p.inspect(ctx, http.MethodGet, endpoint, &found)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("gitlab: read %s!%d: HTTP %d", repo, mr, status)
	}
	if !found.Draft && !found.WorkInProgress {
		return nil
	}
	return p.editMergeRequest(ctx, repo, mr, "mark ready", map[string]string{"title": provider.TitleWithoutMark(found.Title, draftMarks)})
}

func (p *Provider) mergeRequest(repo string, mr int) (string, error) {
	if err := validRepo(repo); err != nil {
		return "", err
	}
	if mr <= 0 {
		return "", fmt.Errorf("gitlab: merge request iid must be positive, got %d", mr)
	}
	return fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%d", strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), mr), nil
}

func (p *Provider) editMergeRequest(ctx context.Context, repo string, mr int, does string, fields map[string]string) error {
	endpoint, err := p.mergeRequest(repo, mr)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(payload))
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
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("gitlab: %s %s!%d: HTTP %d: %s", does, repo, mr, resp.StatusCode, bytes.TrimSpace(snippet))
	}
	return nil
}
