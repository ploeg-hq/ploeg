package gitlab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func pagedStatuses(t *testing.T, pages []string, failPage int) (*httptest.Server, *[]int) {
	t.Helper()
	var requested []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pipelines") {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if strings.Contains(r.URL.Path, "/jobs/") {
			http.NotFound(w, r)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		requested = append(requested, page)
		if page == failPage {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if page < 1 || page > len(pages) {
			w.Header().Set("X-Next-Page", "")
			_, _ = w.Write([]byte(`[]`))
			return
		}
		next := ""
		if page < len(pages) {
			next = strconv.Itoa(page + 1)
		}
		w.Header().Set("X-Next-Page", next)
		_, _ = w.Write([]byte(pages[page-1]))
	}))
	t.Cleanup(srv.Close)
	return srv, &requested
}

func TestCommitStatus_AFailedCheckOnPageTwoFailsTheCommit(t *testing.T) {
	srv, requested := pagedStatuses(t, []string{
		`[{"id":1,"name":"verify","status":"success"}]`,
		`[{"id":2,"name":"lint","status":"failed"}]`,
	}, 0)
	status, ok, err := (&Provider{BaseURL: srv.URL}).CommitStatus(context.Background(), "g/p", "abc")
	if err != nil || !ok {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
	if status.State != provider.CommitFailure || len(status.Checks) != 2 {
		t.Errorf("status = %+v, want failure from the page-two check", status)
	}
	if len(*requested) != 2 || (*requested)[0] != 1 || (*requested)[1] != 2 {
		t.Errorf("pages requested = %v, want [1 2]", *requested)
	}
}

func TestCommitStatus_APendingCheckOnPageTwoKeepsTheCommitPending(t *testing.T) {
	srv, _ := pagedStatuses(t, []string{
		`[{"id":1,"name":"verify","status":"success"}]`,
		`[{"id":2,"name":"e2e","status":"running"}]`,
	}, 0)
	status, ok, err := (&Provider{BaseURL: srv.URL}).CommitStatus(context.Background(), "g/p", "abc")
	if err != nil || !ok || status.State != provider.CommitPending {
		t.Fatalf("status = %+v, ok = %v, err = %v; want pending", status, ok, err)
	}
}

func TestCommitStatus_FollowsAFullPageWithoutANextPageHeader(t *testing.T) {
	full := make([]string, notesPerPage)
	for i := range full {
		full[i] = `{"id":` + strconv.Itoa(i+1) + `,"name":"job` + strconv.Itoa(i) + `","status":"success"}`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/jobs/") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("page") == "1" {
			_, _ = w.Write([]byte("[" + strings.Join(full, ",") + "]"))
			return
		}
		_, _ = w.Write([]byte(`[{"id":1000,"name":"late","status":"failed"}]`))
	}))
	defer srv.Close()
	status, ok, err := (&Provider{BaseURL: srv.URL}).CommitStatus(context.Background(), "g/p", "abc")
	if err != nil || !ok || status.State != provider.CommitFailure || len(status.Checks) != notesPerPage+1 {
		t.Fatalf("state = %s, checks = %d, ok = %v, err = %v", status.State, len(status.Checks), ok, err)
	}
}

func TestCommitStatus_TheNewestStatusOfARepeatedCheckCounts(t *testing.T) {
	srv, _ := pagedStatuses(t, []string{
		`[{"id":5,"name":"verify","status":"success"},{"id":1,"name":"lint","status":"failed"}]`,
		`[{"id":3,"name":"verify","status":"failed"},{"id":9,"name":"lint","status":"success"}]`,
	}, 0)
	status, ok, err := (&Provider{BaseURL: srv.URL}).CommitStatus(context.Background(), "g/p", "abc")
	if err != nil || !ok {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
	if status.State != provider.CommitSuccess || len(status.Checks) != 2 {
		t.Errorf("status = %+v, want success from the newest status of each check", status)
	}
}

func TestCommitStatus_AFailedPageIsAnErrorNotAPartialSuccess(t *testing.T) {
	srv, _ := pagedStatuses(t, []string{
		`[{"id":1,"name":"verify","status":"success"}]`,
		`[]`,
	}, 2)
	status, ok, err := (&Provider{BaseURL: srv.URL}).CommitStatus(context.Background(), "g/p", "abc")
	if err == nil || ok || status.State != "" {
		t.Fatalf("status = %+v, ok = %v, err = %v; want an error and no state", status, ok, err)
	}
}

func TestCommitStatus_OnlyAJobNobodyWaitsForIsLeftOut(t *testing.T) {
	for status, want := range map[string]provider.CommitState{
		"manual": provider.CommitSuccess, "skipped": provider.CommitSuccess,
		"created": provider.CommitPending, "waiting_for_resource": provider.CommitPending, "preparing": provider.CommitPending,
		"waiting_for_callback": provider.CommitPending, "pending": provider.CommitPending, "running": provider.CommitPending,
		"scheduled": provider.CommitPending, "canceling": provider.CommitPending, "a status GitLab adds later": provider.CommitPending,
	} {
		t.Run(status, func(t *testing.T) {
			srv, _ := pagedStatuses(t, []string{`[{"id":1,"name":"lint","status":"success"},{"id":2,"name":"test","status":"` + status + `"}]`}, 0)
			got, ok, err := (&Provider{BaseURL: srv.URL}).CommitStatus(context.Background(), "g/p", "abc")
			if err != nil || !ok || got.State != want {
				t.Fatalf("status = %+v, ok = %v, err = %v; want %s", got, ok, err, want)
			}
		})
	}
}

func TestCommitStatus_AJobAllowedToFailDoesNotFailTheCommit(t *testing.T) {
	for name, tc := range map[string]struct {
		jobs   string
		want   provider.CommitState
		failed bool
	}{
		"red and allowed":         {`{"id":2,"name":"spelling","status":"failed","allow_failure":true}`, provider.CommitSuccess, false},
		"cancelled and allowed":   {`{"id":2,"name":"spelling","status":"canceled","allow_failure":true}`, provider.CommitSuccess, false},
		"still running":           {`{"id":2,"name":"spelling","status":"running","allow_failure":true}`, provider.CommitPending, false},
		"red and not allowed":     {`{"id":2,"name":"spelling","status":"failed","allow_failure":false}`, provider.CommitFailure, true},
		"allowed beside required": {`{"id":2,"name":"spelling","status":"failed","allow_failure":true},{"id":3,"name":"lint","status":"failed"}`, provider.CommitFailure, true},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := pagedStatuses(t, []string{`[{"id":1,"name":"verify","status":"success"},` + tc.jobs + `]`}, 0)
			status, ok, err := (&Provider{BaseURL: srv.URL}).CommitStatus(context.Background(), "g/p", "abc")
			if err != nil || !ok || status.State != tc.want {
				t.Fatalf("status = %+v, ok = %v, err = %v; want %s", status, ok, err, tc.want)
			}
			if got := status.Checks[len(status.Checks)-1].Failed(); got != tc.failed {
				t.Errorf("the last check failed = %v, want %v", got, tc.failed)
			}
		})
	}
}
