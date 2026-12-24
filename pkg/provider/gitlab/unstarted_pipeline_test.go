package gitlab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func commitWithoutStatuses(t *testing.T, pipelinesCode int, pipelines string) *Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/statuses") {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		q := r.URL.Query()
		if r.URL.EscapedPath() != "/api/v4/projects/g%2Fp/pipelines" || q.Get("sha") != "abc" || q.Get("order_by") != "id" || q.Get("sort") != "desc" {
			t.Errorf("unexpected request %s", r.URL)
		}
		w.WriteHeader(pipelinesCode)
		_, _ = w.Write([]byte(pipelines))
	}))
	t.Cleanup(srv.Close)
	return &Provider{BaseURL: srv.URL}
}

func TestCommitStatus_APipelineThatFailedWithoutJobsIsRed(t *testing.T) {
	p := commitWithoutStatuses(t, http.StatusOK,
		`[{"id":141,"status":"failed","web_url":"https://gitlab.example/g/p/-/pipelines/141","updated_at":"2026-12-24T22:14:17.531Z"}]`)
	status, ok, err := p.CommitStatus(context.Background(), "g/p", "abc")
	if err != nil || !ok {
		t.Fatalf("ok = %v, err = %v; a failed pipeline read as a commit without CI", ok, err)
	}
	want := provider.CommitCheck{Context: "pipeline", State: provider.CommitFailure, Description: unstartedPipelineDescription,
		TargetURL: "https://gitlab.example/g/p/-/pipelines/141", NeverStarted: true, UpdatedAt: time.Date(2026, 12, 24, 22, 14, 17, 531000000, time.UTC)}
	if status.SHA != "abc" || status.State != provider.CommitFailure || len(status.Checks) != 1 || status.Checks[0] != want {
		t.Errorf("status = %+v, want only %+v", status, want)
	}
}

func TestCommitStatus_NoStatusAndNoFailedPipelineIsNoCI(t *testing.T) {
	for name, answer := range map[string]struct {
		code int
		body string
	}{
		"no pipeline":           {http.StatusOK, `[]`},
		"only manual jobs":      {http.StatusOK, `[{"id":7,"status":"manual"}]`},
		"CI switched off":       {http.StatusForbidden, `{"message":"403 Forbidden"}`},
		"no pipelines resource": {http.StatusNotFound, `{"message":"404 Not Found"}`},
	} {
		t.Run(name, func(t *testing.T) {
			status, ok, err := commitWithoutStatuses(t, answer.code, answer.body).CommitStatus(context.Background(), "g/p", "abc")
			if err != nil || ok {
				t.Errorf("status = %+v, ok = %v, err = %v, want no CI", status, ok, err)
			}
		})
	}
}

func TestCommitStatus_AnUnreadablePipelineIsAnError(t *testing.T) {
	if _, ok, err := commitWithoutStatuses(t, http.StatusBadGateway, ``).CommitStatus(context.Background(), "g/p", "abc"); err == nil || ok {
		t.Errorf("ok = %v, err = %v, want an error so the Shift waits", ok, err)
	}
}
