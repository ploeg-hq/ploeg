package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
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

// externalPipeline is the source GitLab gives the pipeline it makes to hold
// the commit statuses that a tool outside GitLab CI reports.
const externalPipeline = "external"

type commitPipeline struct {
	ID        int64      `json:"id"`
	Status    string     `json:"status"`
	Source    string     `json:"source"`
	WebURL    string     `json:"web_url"`
	UpdatedAt *time.Time `json:"updated_at"`
}

// unstartedPipeline reports the newest GitLab CI pipeline of a commit when it
// failed and none of statuses comes from a job of GitLab CI. GitLab fails a
// pipeline without creating a job when its CI configuration is invalid or
// includes a file that the user who started it may not read, and such a
// pipeline leaves no commit status. A tool that reports a status of its own,
// such as a review bot, gets a pipeline with the source external, which says
// nothing about the project's tests. A project with CI switched off refuses
// the read, which is a commit without CI.
func (p *Provider) unstartedPipeline(ctx context.Context, repo, sha string, statuses []commitStatus) (provider.CommitCheck, bool, error) {
	var newestFirst []commitPipeline
	err := p.getJSON(ctx, fmt.Sprintf("%s/api/v4/projects/%s/pipelines?sha=%s&order_by=id&sort=desc&per_page=%d",
		strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), url.QueryEscape(sha), notesPerPage), &newestFirst)
	var answered answeredStatus
	if errors.As(err, &answered) && (answered == http.StatusForbidden || answered == http.StatusNotFound) {
		return provider.CommitCheck{}, false, nil
	}
	if err != nil {
		return provider.CommitCheck{}, false, fmt.Errorf("gitlab: pipelines of %s@%s: %w", repo, sha, err)
	}
	external := map[int64]bool{}
	var newest *commitPipeline
	for i, pipeline := range newestFirst {
		switch {
		case pipeline.Source == externalPipeline:
			external[pipeline.ID] = true
		case newest == nil:
			newest = &newestFirst[i]
		}
	}
	ranAJob := slices.ContainsFunc(statuses, func(st commitStatus) bool { return !external[st.PipelineID] })
	if newest == nil || newest.Status != "failed" || ranAJob {
		return provider.CommitCheck{}, false, nil
	}
	check := provider.CommitCheck{Context: unstartedPipelineCheck, State: provider.CommitFailure,
		Description: unstartedPipelineDescription, TargetURL: newest.WebURL, NeverStarted: true}
	if newest.UpdatedAt != nil {
		check.UpdatedAt = *newest.UpdatedAt
	}
	return check, true, nil
}
