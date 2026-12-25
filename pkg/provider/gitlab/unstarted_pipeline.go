package gitlab

import (
	"context"
	"fmt"
	"net/url"
	"slices"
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

// commitPipelines lists the pipelines of a commit, newest first, and reports
// whether GitLab gave them: a project with CI switched off refuses the read,
// which is a commit without CI.
func (p *Provider) commitPipelines(ctx context.Context, repo, sha string) ([]commitPipeline, bool, error) {
	var newestFirst []commitPipeline
	given, err := p.readable(ctx, p.repositoryURL(repo, fmt.Sprintf("/pipelines?sha=%s&order_by=id&sort=desc&per_page=%d",
		url.QueryEscape(sha), notesPerPage)), &newestFirst)
	return newestFirst, given, err
}

func fromGitLabCI(pipeline commitPipeline) bool { return pipeline.Source != externalPipeline }

// ranAJob reports whether one of statuses comes from a job of GitLab CI and not
// from a tool that reports a status of its own.
func ranAJob(pipelines []commitPipeline, statuses []commitStatus) bool {
	external := map[int64]bool{}
	for _, pipeline := range pipelines {
		external[pipeline.ID] = !fromGitLabCI(pipeline)
	}
	return slices.ContainsFunc(statuses, func(st commitStatus) bool { return !external[st.PipelineID] })
}

// unstartedPipeline reports the newest GitLab CI pipeline of a commit when it
// failed and none of statuses comes from a job of GitLab CI. GitLab fails a
// pipeline without creating a job when its CI configuration is invalid or
// includes a file that the user who started it may not read, and such a
// pipeline leaves no commit status. A tool that reports a status of its own,
// such as a review bot, gets a pipeline with the source external, which says
// nothing about the project's tests.
func unstartedPipeline(newestFirst []commitPipeline, statuses []commitStatus) (provider.CommitCheck, bool) {
	i := slices.IndexFunc(newestFirst, fromGitLabCI)
	if i < 0 || newestFirst[i].Status != "failed" || ranAJob(newestFirst, statuses) {
		return provider.CommitCheck{}, false
	}
	newest := newestFirst[i]
	check := provider.CommitCheck{Context: unstartedPipelineCheck, State: provider.CommitFailure,
		Description: unstartedPipelineDescription, TargetURL: newest.WebURL, NeverStarted: true}
	if newest.UpdatedAt != nil {
		check.UpdatedAt = *newest.UpdatedAt
	}
	return check, true
}
