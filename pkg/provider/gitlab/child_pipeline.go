package gitlab

import (
	"context"
	"fmt"
	"slices"
)

type triggerJob struct {
	pipelineJob
	Pipeline struct {
		ProjectID int64 `json:"project_id"`
	} `json:"pipeline"`
	Downstream *struct {
		ID        int64  `json:"id"`
		ProjectID int64  `json:"project_id"`
		WebURL    string `json:"web_url"`
	} `json:"downstream_pipeline"`
}

// behindTrigger returns the failed jobs of the child pipeline that trigger
// started, each named after both, such as "tests / unit". GitLab reports a child
// pipeline on the commit as its trigger job alone, which has no log. The trigger
// itself remains when nothing in the child pipeline says more, and when the
// pipeline belongs to another project, whose jobs are not this repository's.
func (p *Provider) behindTrigger(ctx context.Context, repo string, trigger commitStatus) ([]commitStatus, error) {
	triggers, err := p.failedTriggers(ctx, repo, trigger.PipelineID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(triggers, func(t triggerJob) bool { return t.ID == trigger.ID })
	if i < 0 || triggers[i].Downstream == nil {
		return []commitStatus{trigger}, nil
	}
	child := triggers[i].Downstream
	trigger.TargetURL = child.WebURL
	if child.ProjectID != triggers[i].Pipeline.ProjectID {
		return []commitStatus{trigger}, nil
	}
	failed, err := p.childFailures(ctx, repo, trigger.Name, child.ID)
	if err != nil {
		return nil, err
	}
	if len(failed) == 0 {
		return []commitStatus{trigger}, nil
	}
	return failed, nil
}

func (p *Provider) childFailures(ctx context.Context, repo, trigger string, child int64) ([]commitStatus, error) {
	inChild := func(job pipelineJob) commitStatus {
		return commitStatus{ID: job.ID, Name: trigger + " / " + job.Name, Status: "failed", PipelineID: child}
	}
	var jobs []pipelineJob
	if _, err := p.readable(ctx, p.failedInPipeline(repo, child, "jobs"), &jobs); err != nil {
		return nil, err
	}
	var failed []commitStatus
	for _, job := range jobs {
		if !job.AllowFailure {
			failed = append(failed, inChild(job).failedAs(job))
		}
	}
	triggers, err := p.failedTriggers(ctx, repo, child)
	if err != nil {
		return nil, err
	}
	for _, nested := range triggers {
		if nested.AllowFailure {
			continue
		}
		behind, err := p.behindTrigger(ctx, repo, inChild(nested.pipelineJob))
		if err != nil {
			return nil, err
		}
		failed = append(failed, behind...)
	}
	return failed, nil
}

func (p *Provider) failedTriggers(ctx context.Context, repo string, pipeline int64) ([]triggerJob, error) {
	if pipeline == 0 {
		return nil, nil
	}
	var triggers []triggerJob
	_, err := p.readable(ctx, p.failedInPipeline(repo, pipeline, "bridges"), &triggers)
	return triggers, err
}

func (p *Provider) failedInPipeline(repo string, pipeline int64, kind string) string {
	return p.repositoryURL(repo, fmt.Sprintf("/pipelines/%d/%s?scope[]=failed&per_page=%d", pipeline, kind, notesPerPage))
}
