package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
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

// lostJobs returns the ids of the failed jobs in statuses that GitLab says it or
// its runner ended. The commit status of a job carries no reason, so each failed
// one is read from GET /projects/:id/jobs/:job_id. A status that a tool outside
// GitLab CI reported is no job, and neither is one the token may not read:
// both stay out, which leaves the check failed on its own account.
func (p *Provider) lostJobs(ctx context.Context, repo string, statuses []commitStatus) (map[int64]bool, error) {
	lost := map[int64]bool{}
	reads := 0
	for _, st := range statuses {
		if st.Status != "failed" || st.AllowFailure || reads == lostJobReads {
			continue
		}
		reads++
		var job struct {
			FailureReason string `json:"failure_reason"`
		}
		err := p.getJSON(ctx, fmt.Sprintf("%s/api/v4/projects/%s/jobs/%d", strings.TrimRight(p.BaseURL, "/"), url.PathEscape(repo), st.ID), &job)
		var answered answeredStatus
		if errors.As(err, &answered) && (answered == http.StatusForbidden || answered == http.StatusNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("gitlab: why job %d of %s failed: %w", st.ID, repo, err)
		}
		if endedByRunner[job.FailureReason] {
			lost[st.ID] = true
		}
	}
	return lost, nil
}
