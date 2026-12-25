package gitlab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// triggeringProject answers like a project whose job "tests" started the
// child pipeline 262, in which "unit" failed.
func triggeringProject(t *testing.T, answers map[string]string) *Provider {
	t.Helper()
	project := map[string]string{
		"/repository/commits/head/statuses": `[{"id":700,"name":"tests","status":"failed","pipeline_id":261},{"id":701,"name":"lint","status":"success","pipeline_id":261}]`,
		"/pipelines/261/bridges": `[{"id":700,"name":"tests","pipeline":{"id":261,"project_id":1},
			"downstream_pipeline":{"id":262,"project_id":1,"web_url":"https://gitlab.example/g/p/-/pipelines/262"}}]`,
		"/pipelines/262/jobs": `[{"id":703,"name":"unit","allow_failure":false,"failure_reason":"script_failure","web_url":"https://gitlab.example/g/p/-/jobs/703"},
			{"id":704,"name":"spelling","allow_failure":true,"failure_reason":"script_failure","web_url":"https://gitlab.example/g/p/-/jobs/704"}]`,
		"/pipelines/262/bridges": `[]`,
	}
	for path, answer := range answers {
		project[path] = answer
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := project[strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4/projects/g%2Fp")]
		if !ok || answer == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return &Provider{BaseURL: srv.URL}
}

func TestCommitStatus_AFailedChildPipelineNamesTheJobThatFailed(t *testing.T) {
	const childPage, unitPage = "https://gitlab.example/g/p/-/pipelines/262", "https://gitlab.example/g/p/-/jobs/703"
	for name, tc := range map[string]struct {
		answers map[string]string
		want    []provider.CommitCheck
	}{
		"a job of the child pipeline": {nil,
			[]provider.CommitCheck{{Context: "tests / unit", TargetURL: unitPage}}},
		"a job its runner ended": {map[string]string{"/pipelines/262/jobs": `[{"id":703,"name":"unit","failure_reason":"runner_system_failure","web_url":"` + unitPage + `"}]`},
			[]provider.CommitCheck{{Context: "tests / unit", TargetURL: unitPage, LostByRunner: true}}},
		"a job of a pipeline the child pipeline started": {map[string]string{
			"/pipelines/262/jobs": `[]`,
			"/pipelines/262/bridges": `[{"id":705,"name":"shop","pipeline":{"id":262,"project_id":1},"downstream_pipeline":{"id":263,"project_id":1,"web_url":"x"}},
				{"id":706,"name":"advice","allow_failure":true,"pipeline":{"id":262,"project_id":1},"downstream_pipeline":{"id":264,"project_id":1,"web_url":"x"}}]`,
			"/pipelines/263/jobs":    `[{"id":707,"name":"unit","failure_reason":"script_failure","web_url":"https://gitlab.example/g/p/-/jobs/707"}]`,
			"/pipelines/263/bridges": `[]`},
			[]provider.CommitCheck{{Context: "tests / shop / unit", TargetURL: "https://gitlab.example/g/p/-/jobs/707"}}},
		"a child pipeline without failed jobs": {map[string]string{"/pipelines/262/jobs": `[]`},
			[]provider.CommitCheck{{Context: "tests", TargetURL: childPage}}},
		"a pipeline of another project": {map[string]string{"/pipelines/261/bridges": `[{"id":700,"pipeline":{"id":261,"project_id":1},"downstream_pipeline":{"id":262,"project_id":2,"web_url":"` + childPage + `"}}]`},
			[]provider.CommitCheck{{Context: "tests", TargetURL: childPage}}},
		"a trigger that started nothing": {map[string]string{"/pipelines/261/bridges": `[{"id":700,"pipeline":{"id":261,"project_id":1},"downstream_pipeline":null}]`},
			[]provider.CommitCheck{{Context: "tests"}}},
		"a trigger GitLab does not show": {map[string]string{"/pipelines/261/bridges": ""},
			[]provider.CommitCheck{{Context: "tests"}}},
	} {
		t.Run(name, func(t *testing.T) {
			status, ok, err := triggeringProject(t, tc.answers).CommitStatus(context.Background(), "g/p", "head")
			if err != nil || !ok || status.State != provider.CommitFailure {
				t.Fatalf("status = %+v, ok = %v, err = %v; want a failure", status, ok, err)
			}
			var failed []provider.CommitCheck
			for _, c := range status.Checks {
				if c.Failed() {
					c.State = ""
					failed = append(failed, c)
				}
			}
			if len(failed) != len(tc.want) || failed[0] != tc.want[0] {
				t.Errorf("failed checks = %+v, want %+v", failed, tc.want)
			}
		})
	}
}
