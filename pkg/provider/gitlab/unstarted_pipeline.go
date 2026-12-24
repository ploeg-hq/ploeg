package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

const (
	unstartedPipelineCheck       = "pipeline"
	unstartedPipelineDescription = "GitLab could not create any job for it"
)

type answeredStatus int

func (s answeredStatus) Error() string { return fmt.Sprintf("HTTP %d", int(s)) }

// unstartedPipeline reads the newest pipeline of a commit that has no commit
// status. GitLab fails a pipeline without creating a job when its CI
// configuration is invalid or includes a file that the user who started it may
// not read, and such a pipeline leaves no commit status. A project with CI
// switched off refuses the read, which is a commit without CI.
func (p *Provider) unstartedPipeline(ctx context.Context, repo, sha string) (provider.CommitStatus, bool, error) {
	var newest []struct {
		Status    string     `json:"status"`
		WebURL    string     `json:"web_url"`
		UpdatedAt *time.Time `json:"updated_at"`
	}
	err := p.getJSON(ctx, fmt.Sprintf("%s/api/v4/projects/%s/pipelines?sha=%s&order_by=id&sort=desc&per_page=1",
		strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), url.QueryEscape(sha)), &newest)
	var answered answeredStatus
	if errors.As(err, &answered) && (answered == http.StatusForbidden || answered == http.StatusNotFound) {
		return provider.CommitStatus{}, false, nil
	}
	if err != nil {
		return provider.CommitStatus{}, false, fmt.Errorf("gitlab: newest pipeline of %s@%s: %w", repo, sha, err)
	}
	if len(newest) == 0 || newest[0].Status != "failed" {
		return provider.CommitStatus{}, false, nil
	}
	check := provider.CommitCheck{Context: unstartedPipelineCheck, State: provider.CommitFailure,
		Description: unstartedPipelineDescription, TargetURL: newest[0].WebURL, NeverStarted: true}
	if newest[0].UpdatedAt != nil {
		check.UpdatedAt = *newest[0].UpdatedAt
	}
	return provider.CommitStatus{SHA: sha, State: provider.CommitFailure, Checks: []provider.CommitCheck{check}}, true, nil
}
