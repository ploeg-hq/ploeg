package gitlab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

type proofProject struct {
	status    string
	onResult  bool
	refuses   bool
	plays     int
	jobMissed bool
}

func (g *proofProject) serve(t *testing.T) *Provider {
	t.Helper()
	const project = "/api/v4/projects/g%2Fp"
	statuses := func(here bool) string {
		if !here || g.jobMissed {
			return `[{"id":1,"name":"test","status":"success","target_url":"https://gl/g/p/-/jobs/1"}]`
		}
		return fmt.Sprintf(`[{"id":1,"name":"test","status":"success","target_url":"https://gl/g/p/-/jobs/1"},
			{"id":8,"name":"film","status":"canceled","target_url":"https://gl/g/p/-/jobs/8"},
			{"id":9,"name":"film","status":%q,"allow_failure":true,"target_url":"https://gl/g/p/-/jobs/9"}]`, g.status)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "tok" {
			t.Errorf("%s without the token", r.URL)
		}
		switch path := strings.TrimPrefix(r.URL.EscapedPath(), project); r.Method + " " + path {
		case "GET /repository/commits/head/statuses":
			fmt.Fprint(w, statuses(!g.onResult))
		case "GET /repository/commits/merged/statuses":
			fmt.Fprint(w, statuses(g.onResult))
		case "GET /repository/commits/head/merge_requests":
			fmt.Fprint(w, `[{"iid":7,"sha":"head"}]`)
		case "GET /merge_requests/7":
			fmt.Fprint(w, `{"head_pipeline":{"sha":"merged"}}`)
		case "GET /repository/commits/merged":
			fmt.Fprint(w, `{"parent_ids":["base","head"]}`)
		case "GET /repository/commits/head", "GET /pipelines":
			fmt.Fprint(w, `[]`)
		case "GET /jobs/9":
			fmt.Fprintf(w, `{"id":9,"status":%q,"web_url":"https://gl/g/p/-/jobs/9"}`, g.status)
		case "POST /jobs/9/play":
			g.plays++
			g.status = "pending"
			if g.refuses {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"id":9,"status":"pending","web_url":"https://gl/g/p/-/jobs/9"}`)
		case "GET /jobs/9/artifacts/change-proof/report.json":
			fmt.Fprint(w, `{"version":1}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return &Provider{BaseURL: srv.URL, Token: "tok", ProofJobName: "film"}
}

func TestFindProofJobReadsTheNewestJobOfTheHead(t *testing.T) {
	for status, want := range map[string]provider.ProofJob{
		"manual":  {State: provider.CommitPending, Waiting: true},
		"created": {State: provider.CommitPending},
		"running": {State: provider.CommitPending},
		"success": {State: provider.CommitSuccess},
		"failed":  {State: provider.CommitFailure},
		"skipped": {State: provider.CommitError},
	} {
		for _, onResult := range []bool{false, true} {
			project := proofProject{status: status, onResult: onResult}
			got, err := project.serve(t).FindProofJob(context.Background(), "g/p", "head")
			want.ID, want.URL = 9, "https://gl/g/p/-/jobs/9"
			if err != nil || got != want || project.plays != 0 {
				t.Errorf("%s, on the merged result %v: %+v, %v after %d plays; want %+v and none", status, onResult, got, err, project.plays, want)
			}
		}
	}
}

func TestFindProofJobKnowsAProjectWithoutTheJob(t *testing.T) {
	project := proofProject{jobMissed: true}
	if _, err := project.serve(t).FindProofJob(context.Background(), "g/p", "head"); !errors.Is(err, provider.ErrNoProofJob) {
		t.Errorf("err = %v, want ErrNoProofJob", err)
	}
	if _, err := (&Provider{BaseURL: "http://nowhere.invalid"}).FindProofJob(context.Background(), "g/p", "head"); !errors.Is(err, provider.ErrNoProofJob) {
		t.Errorf("err = %v without a job name, want ErrNoProofJob before any request", err)
	}
}

func TestStartProofJobPressesPlay(t *testing.T) {
	for name, project := range map[string]*proofProject{
		"a manual job":                          {status: "manual"},
		"another sweep pressed play just first": {status: "manual", refuses: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := project.serve(t).StartProofJob(context.Background(), "g/p", 9)
			want := provider.ProofJob{ID: 9, URL: "https://gl/g/p/-/jobs/9", State: provider.CommitPending}
			if err != nil || got != want || project.plays != 1 {
				t.Errorf("StartProofJob = %+v, %v after %d plays; want %+v after one", got, err, project.plays, want)
			}
		})
	}
	if _, err := (&proofProject{status: "manual"}).serve(t).StartProofJob(context.Background(), "g/p", 10); err == nil {
		t.Error("a job GitLab does not know was started")
	}
}

func TestTheProofJobSaysNothingAboutTheCommit(t *testing.T) {
	for _, status := range []string{"running", "failed", "success", "manual"} {
		project := proofProject{status: status}
		got, known, err := project.serve(t).CommitStatus(context.Background(), "g/p", "head")
		if err != nil || !known || got.State != provider.CommitSuccess || len(got.Checks) != 1 || got.Checks[0].Context != "test" {
			t.Errorf("CommitStatus with the film %s = %+v, %v, %v; want the test alone", status, got, known, err)
		}
	}
}

func TestProofFileReadsOneArtifact(t *testing.T) {
	project := proofProject{status: "success"}
	p := project.serve(t)
	file, err := p.ProofFile(context.Background(), "g/p", 9, "change-proof/report.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if raw, err := io.ReadAll(file); err != nil || string(raw) != `{"version":1}` {
		t.Errorf("file = %q, %v", raw, err)
	}
	for _, path := range []string{"", "change-proof/../../9/trace", "a?b", "change-proof/missing.webm"} {
		if _, err := p.ProofFile(context.Background(), "g/p", 9, path); err == nil {
			t.Errorf("ProofFile(%q) opened", path)
		}
	}
}

func TestProofFileKeepsTheTokenFromObjectStorage(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "" {
			t.Error("object storage got the token")
		}
		fmt.Fprint(w, "film")
	}))
	t.Cleanup(storage.Close)
	gitlab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/film", http.StatusFound)
	}))
	t.Cleanup(gitlab.Close)
	file, err := (&Provider{BaseURL: gitlab.URL, Token: "tok"}).ProofFile(context.Background(), "g/p", 9, "change-proof/demo.webm")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if raw, _ := io.ReadAll(file); string(raw) != "film" {
		t.Errorf("file = %q", raw)
	}
}
