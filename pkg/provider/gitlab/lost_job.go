package gitlab

import (
	"context"
	"fmt"
)

// lostJobReads bounds the jobs read for one commit. A commit with more failed
// jobs than this is not explained by a runner that fell over.
const lostJobReads = 20

// endedByRunner are the reasons GitLab gives for a job that GitLab or its
// runner ended, by the names of GitLab 19.7. GitLab splits a reason now and
// then: stuck_or_timeout_failure is what earlier releases say for the
// three after it. A script that failed, a job that ran longer than it may and
// every reason not listed here stay the change's to answer for. A job whose
// container was killed, for example out of memory, reads as a script that
// failed.
var endedByRunner = map[string]bool{
	"api_failure":                         true,
	"ci_quota_exceeded":                   true,
	"data_integrity_failure":              true,
	"ip_restriction_failure":              true,
	"job_router_failure":                  true,
	"no_matching_runner":                  true,
	"runner_configuration_error":          true,
	"runner_external_dependency_failure":  true,
	"runner_interrupted":                  true,
	"runner_system_failure":               true,
	"runner_unsupported":                  true,
	"scheduler_failure":                   true,
	"stuck_or_timeout_failure":            true,
	"no_updates_running":                  true,
	"stuck_pending_no_matching_runners":   true,
	"stuck_pending_with_matching_runners": true,
	"user_blocked":                        true,
}

// explainFailures looks behind the failed statuses. The commit status of a job
// of GitLab CI carries neither its page nor why it failed, so each failed one
// is read from GET /projects/:id/jobs/:job_id. A status that a tool outside
// GitLab CI reported is no job, and neither is one the token may not read: both
// stay as they are, which leaves the check failed on its own account. A job that
// started another pipeline is no job there either, and gives way to what failed
// in that pipeline.
func (p *Provider) explainFailures(ctx context.Context, repo string, statuses []commitStatus) ([]commitStatus, error) {
	explained := make([]commitStatus, 0, len(statuses))
	reads := 0
	for _, st := range statuses {
		if st.Status != "failed" || st.AllowFailure || reads == lostJobReads {
			explained = append(explained, st)
			continue
		}
		reads++
		var job pipelineJob
		isJob, err := p.readable(ctx, p.repositoryURL(repo, fmt.Sprintf("/jobs/%d", st.ID)), &job)
		if err != nil {
			return nil, err
		}
		if isJob {
			explained = append(explained, st.failedAs(job))
			continue
		}
		behind, err := p.behindTrigger(ctx, repo, st)
		if err != nil {
			return nil, err
		}
		explained = append(explained, behind...)
	}
	return explained, nil
}

type pipelineJob struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	AllowFailure  bool   `json:"allow_failure"`
	FailureReason string `json:"failure_reason"`
	WebURL        string `json:"web_url"`
}

func (st commitStatus) failedAs(job pipelineJob) commitStatus {
	st.lostByRunner = endedByRunner[job.FailureReason]
	if st.TargetURL == "" {
		st.TargetURL = job.WebURL
	}
	return st
}
