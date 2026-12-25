package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func commitWithJobs(t *testing.T, statuses string, jobs map[string]string) (*Provider, *[]string) {
	t.Helper()
	var read []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, isJob := strings.CutPrefix(r.URL.EscapedPath(), "/api/v4/projects/g%2Fp/jobs/")
		switch {
		case strings.HasSuffix(r.URL.Path, "/statuses"):
			_, _ = w.Write([]byte(statuses))
		case strings.HasSuffix(r.URL.Path, "/bridges"):
			_, _ = w.Write([]byte(`[]`))
		case isJob && jobs[id] == "":
			read = append(read, id)
			w.WriteHeader(http.StatusNotFound)
		case isJob && jobs[id] == "502":
			w.WriteHeader(http.StatusBadGateway)
		case isJob:
			read = append(read, id)
			_, _ = fmt.Fprintf(w, `{"id":%s,"status":"failed","failure_reason":%q,"web_url":"https://gitlab.example/g/p/-/jobs/%[1]s"}`, id, jobs[id])
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	return &Provider{BaseURL: srv.URL}, &read
}

func TestCommitStatus_NamesTheJobsTheRunnerEnded(t *testing.T) {
	p, read := commitWithJobs(t, `[
		{"id":1,"name":"unit","status":"failed","pipeline_id":7},
		{"id":2,"name":"lint","status":"failed","pipeline_id":7},
		{"id":3,"name":"slow","status":"failed","pipeline_id":7},
		{"id":10,"name":"image","status":"failed","pipeline_id":7},
		{"id":4,"name":"review-bot","status":"failed","pipeline_id":8},
		{"id":5,"name":"advice","status":"failed","allow_failure":true,"pipeline_id":7},
		{"id":6,"name":"build","status":"success","pipeline_id":7},
		{"id":9,"name":"deploy","status":"canceled","pipeline_id":7}]`,
		map[string]string{"1": "runner_system_failure", "2": "script_failure", "3": "job_execution_timeout", "10": "runner_configuration_error"})
	status, ok, err := p.CommitStatus(context.Background(), "g/p", "abc")
	if err != nil || !ok || status.State != provider.CommitFailure {
		t.Fatalf("status = %+v, ok = %v, err = %v", status, ok, err)
	}
	for _, c := range status.Checks {
		if want := c.Context == "unit" || c.Context == "image"; c.LostByRunner != want {
			t.Errorf("check %q lost by its runner = %v, want %v", c.Context, c.LostByRunner, want)
		}
		if c.Context == "lint" && c.TargetURL != "https://gitlab.example/g/p/-/jobs/2" {
			t.Errorf("the failed job names the page %q, want its own", c.TargetURL)
		}
	}
	if got := strings.Join(*read, ","); got != "1,2,3,10,4" {
		t.Errorf("jobs read = %s, want only the failed ones that count: 1,2,3,10,4", got)
	}
}

func TestCommitStatus_AJobThatCannotBeReadIsNoReasonToStartWork(t *testing.T) {
	p, _ := commitWithJobs(t, `[{"id":1,"name":"unit","status":"failed","pipeline_id":7}]`, map[string]string{"1": "502"})
	if status, _, err := p.CommitStatus(context.Background(), "g/p", "abc"); err == nil {
		t.Errorf("status = %+v without knowing why the job failed", status)
	}
}

func TestCommitStatus_ManyFailedJobsAreNotAllRead(t *testing.T) {
	var statuses []string
	for id := 1; id <= lostJobReads+5; id++ {
		statuses = append(statuses, fmt.Sprintf(`{"id":%d,"name":"job-%d","status":"failed","pipeline_id":7}`, id, id))
	}
	p, read := commitWithJobs(t, "["+strings.Join(statuses, ",")+"]", nil)
	if _, _, err := p.CommitStatus(context.Background(), "g/p", "abc"); err != nil {
		t.Fatal(err)
	}
	if len(*read) != lostJobReads {
		t.Errorf("read %d jobs, want %d", len(*read), lostJobReads)
	}
}
