package gitlab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// mergedResultProject answers like a project whose merge request !7 has the
// head "head" and whose newest pipeline ran on the commit "result".
func mergedResultProject(t *testing.T, answers map[string]string) *Provider {
	t.Helper()
	project := map[string]string{
		"/repository/commits/head/statuses":       `[]`,
		"/pipelines?sha=head":                     `[]`,
		"/repository/commits/head/merge_requests": `[{"iid":6,"sha":"other"},{"iid":7,"sha":"head"}]`,
		"/merge_requests/7":                       `{"iid":7,"sha":"head","head_pipeline":{"id":90,"sha":"result","status":"failed"}}`,
		"/repository/commits/result":              `{"id":"result","parent_ids":["target","head"]}`,
		"/repository/commits/result/statuses":     `[{"id":11,"name":"test","status":"failed","pipeline_id":90},{"id":12,"name":"lint","status":"success","pipeline_id":90}]`,
		"/pipelines?sha=result":                   `[{"id":90,"sha":"result","status":"success","source":"merge_request_event"}]`,
		"/jobs/11":                                `{"id":11,"failure_reason":"script_failure"}`,
	}
	for path, answer := range answers {
		project[path] = answer
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4/projects/g%2Fp")
		if sha := r.URL.Query().Get("sha"); sha != "" {
			path += "?sha=" + sha
		}
		answer, ok := project[path]
		if !ok || answer == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return &Provider{BaseURL: srv.URL, Secret: "s"}
}

func TestCommitStatus_AMergedResultsPipelineCountsForTheHead(t *testing.T) {
	const greenResult = `[{"id":11,"name":"test","status":"success","pipeline_id":90}]`
	const unstartedPush = `[{"id":89,"status":"failed","source":"push"}]`
	for name, tc := range map[string]struct {
		answers map[string]string
		state   provider.CommitState
		checks  int
	}{
		"red on the merged result": {nil, provider.CommitFailure, 2},
		"green on the merged result": {map[string]string{"/repository/commits/result/statuses": greenResult},
			provider.CommitSuccess, 1},
		"a review bot that passed the head does not hide the red result": {map[string]string{
			"/repository/commits/head/statuses": `[{"id":1,"name":"review-bot","status":"success","pipeline_id":80}]`,
			"/pipelines?sha=head":               `[{"id":80,"status":"success","source":"external"}]`}, provider.CommitFailure, 3},
		"a pipeline that never started": {map[string]string{
			"/repository/commits/result/statuses": `[]`,
			"/pipelines?sha=result":               `[{"id":90,"sha":"result","status":"failed","source":"merge_request_event"}]`}, provider.CommitFailure, 1},
		"green after the push started none": {map[string]string{"/pipelines?sha=head": unstartedPush,
			"/repository/commits/result/statuses": greenResult}, provider.CommitSuccess, 1},
		"red after the push started none": {map[string]string{"/pipelines?sha=head": unstartedPush}, provider.CommitFailure, 2},
		"still running after the push started none": {map[string]string{"/pipelines?sha=head": unstartedPush,
			"/repository/commits/result/statuses": `[{"id":11,"name":"test","status":"running","pipeline_id":90}]`}, provider.CommitPending, 1},
		"green after the push started none, with a review bot": {map[string]string{
			"/repository/commits/head/statuses":   `[{"id":1,"name":"review-bot","status":"success","pipeline_id":80}]`,
			"/pipelines?sha=head":                 `[{"id":81,"status":"failed","source":"push"},{"id":80,"status":"success","source":"external"}]`,
			"/repository/commits/result/statuses": greenResult}, provider.CommitSuccess, 2},
	} {
		t.Run(name, func(t *testing.T) {
			status, ok, err := mergedResultProject(t, tc.answers).CommitStatus(context.Background(), "g/p", "head")
			if err != nil || !ok {
				t.Fatalf("ok = %v, err = %v; the merge request read as one without CI", ok, err)
			}
			if status.SHA != "head" || status.State != tc.state || len(status.Checks) != tc.checks {
				t.Errorf("status = %+v, want %s on head with %d checks", status, tc.state, tc.checks)
			}
		})
	}
}

func TestCommitStatus_APushAndAMergedResultThatBothStartedNothingStayNeverStarted(t *testing.T) {
	status, ok, err := mergedResultProject(t, map[string]string{
		"/pipelines?sha=head":                 `[{"id":89,"status":"failed","source":"push"}]`,
		"/repository/commits/result/statuses": `[]`,
		"/pipelines?sha=result":               `[{"id":90,"status":"failed","source":"merge_request_event"}]`,
	}).CommitStatus(context.Background(), "g/p", "head")
	if err != nil || !ok || status.State != provider.CommitFailure || len(status.Checks) != 1 || !status.Checks[0].NeverStarted {
		t.Errorf("status = %+v, %v, %v; want one pipeline that never started", status, ok, err)
	}
}

func TestCommitStatus_AnotherCommitsPipelineIsNotTheMergedResult(t *testing.T) {
	for name, answers := range map[string]map[string]string{
		"of an older head":            {"/repository/commits/result": `{"id":"result","parent_ids":["target","older"]}`},
		"the merge request has none":  {"/merge_requests/7": `{"iid":7,"sha":"head","head_pipeline":null}`},
		"no merge request":            {"/repository/commits/head/merge_requests": `[]`},
		"merge requests not readable": {"/repository/commits/head/merge_requests": ""},
	} {
		t.Run(name, func(t *testing.T) {
			status, ok, err := mergedResultProject(t, answers).CommitStatus(context.Background(), "g/p", "head")
			if err != nil || ok {
				t.Errorf("status = %+v, %v, %v; want a commit without CI", status, ok, err)
			}
		})
	}
}

func TestParseWebhook_AFailedMergedResultsPipelineNamesTheHead(t *testing.T) {
	const failed = `{"object_kind":"pipeline","project":{"path_with_namespace":"g/p"},
		"object_attributes":{"status":"failed","ref":"agent/vik-1","sha":"result"},
		"merge_request":{"iid":7,"source_branch":"agent/vik-1"}}`
	for name, tc := range map[string]struct {
		answers map[string]string
		want    string
	}{
		"the merged result of the head": {nil, "head"},
		"the head itself":               {map[string]string{"/merge_requests/7": `{"iid":7,"sha":"result"}`}, "result"},
		"an older head":                 {map[string]string{"/repository/commits/result": `{"id":"result","parent_ids":["target","older"]}`}, "result"},
		"GitLab does not answer":        {map[string]string{"/merge_requests/7": ""}, "result"},
	} {
		t.Run(name, func(t *testing.T) {
			events, err := post(t, mergedResultProject(t, tc.answers), "", json.RawMessage(failed))
			if err != nil || len(events) != 1 || events[0].Kind != provider.ForgeCheckFailed || events[0].PullRequest.HeadSHA != tc.want {
				t.Errorf("events = %+v, %v; want a failed check on %s", events, err, tc.want)
			}
		})
	}
}
