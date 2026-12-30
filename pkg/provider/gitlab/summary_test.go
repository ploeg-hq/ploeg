package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var _ provider.PullRequestLister = (*Provider)(nil)

const ownMergeRequest = `{"iid":386,"title":"Add dark mode","description":"Why it is needed","draft":false,"author":{"username":"noor"},
	"source_branch":"feat/dark-mode","target_branch":"main","sha":"69762db","source_project_id":9,"target_project_id":9,
	"web_url":"https://gitlab.example.com/acme/internal/widgets/-/merge_requests/386"}`

var ownMergeRequestSummary = provider.PullRequestSummary{Number: 386, Title: "Add dark mode", Body: "Why it is needed", Author: "noor",
	HeadBranch: "feat/dark-mode", HeadSHA: "69762db", BaseBranch: "main",
	URL: "https://gitlab.example.com/acme/internal/widgets/-/merge_requests/386"}

func TestListOpenPullRequests_ReadsEveryPageAndLeavesForksOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != closedProject || r.URL.Query().Get("state") != "opened" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, `[{"iid":390,"title":"later","draft":true,"source_branch":"feat/later","source_project_id":9,"target_project_id":9}]`)
			return
		}
		fork := `{"iid":387,"title":"from a fork","source_branch":"main","source_project_id":12,"target_project_id":9}`
		fmt.Fprint(w, "["+ownMergeRequest+strings.Repeat(","+fork, summaryPageSize-1)+"]")
	}))
	defer srv.Close()
	got, err := (&Provider{BaseURL: srv.URL, Token: "tok"}).ListOpenPullRequests(context.Background(), "acme/internal/widgets")
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.PullRequestSummary{ownMergeRequestSummary, {Number: 390, Title: "later", Draft: true, HeadBranch: "feat/later"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listed %+v, want %+v", got, want)
	}
}

func TestPullRequestSummary_ReadsOneMergeRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case closedProject + "/386":
			fmt.Fprint(w, ownMergeRequest)
		case closedProject + "/387":
			fmt.Fprint(w, `{"iid":387,"source_branch":"main","source_project_id":12,"target_project_id":9}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := &Provider{BaseURL: srv.URL}
	got, err := p.PullRequestSummary(context.Background(), "acme/internal/widgets", 386)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, ownMergeRequestSummary) {
		t.Errorf("summary = %+v, want %+v", got, ownMergeRequestSummary)
	}
	if fork, err := p.PullRequestSummary(context.Background(), "acme/internal/widgets", 387); err != nil || !fork.FromFork {
		t.Errorf("a merge request from a fork read as %+v, %v", fork, err)
	}
	if _, err := p.PullRequestSummary(context.Background(), "acme/internal/widgets", 1); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("a missing merge request read as %v, want not found", err)
	}
}
