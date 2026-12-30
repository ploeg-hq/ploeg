package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var _ provider.PullRequestLister = (*Provider)(nil)

const ownPullRequest = `{"number":386,"title":"Add dark mode","body":"Why it is needed","draft":false,"user":{"login":"noor"},
	"head":{"ref":"feat/dark-mode","sha":"69762db","repo":{"full_name":"Acme/Widgets"}},"base":{"ref":"main"},
	"html_url":"https://github.com/acme/widgets/pull/386"}`

var ownPullRequestSummary = provider.PullRequestSummary{Number: 386, Title: "Add dark mode", Body: "Why it is needed", Author: "noor",
	HeadBranch: "feat/dark-mode", HeadSHA: "69762db", BaseBranch: "main", URL: "https://github.com/acme/widgets/pull/386"}

func TestListOpenPullRequests_ReadsEveryPageAndLeavesForksOut(t *testing.T) {
	f, p := newFake(t)
	f.on("GET /repos/acme/widgets/pulls?per_page=100&state=open", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<http://`+r.Host+`/repos/acme/widgets/pulls?page=2>; rel="next"`)
		_, _ = io.WriteString(w, `[`+ownPullRequest+`,
			{"number":387,"title":"from a fork","user":{"login":"someone"},"head":{"ref":"feat/dark-mode","repo":{"full_name":"someone/widgets"}}},
			{"number":388,"title":"from a deleted fork","user":{"login":"someone"},"head":{"ref":"main","repo":null}}]`)
	})
	f.json("GET /repos/acme/widgets/pulls?page=2", http.StatusOK,
		`[{"number":390,"title":"later","draft":true,"user":null,"head":{"ref":"feat/later","repo":{"full_name":"acme/widgets"}},"base":{"ref":"main"}}]`)
	got, err := p.ListOpenPullRequests(context.Background(), "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.PullRequestSummary{ownPullRequestSummary,
		{Number: 390, Title: "later", Draft: true, HeadBranch: "feat/later", BaseBranch: "main"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listed %+v, want %+v", got, want)
	}
}

func TestPullRequestSummary_ReadsOnePullRequest(t *testing.T) {
	f, p := newFake(t)
	f.json("GET /repos/acme/widgets/pulls/386", http.StatusOK, ownPullRequest)
	f.json("GET /repos/acme/widgets/pulls/387", http.StatusOK, `{"number":387,"head":{"ref":"main","repo":{"full_name":"someone/widgets"}}}`)
	f.json("GET /repos/acme/widgets/pulls/1", http.StatusNotFound, `{"message":"Not Found"}`)
	got, err := p.PullRequestSummary(context.Background(), "acme/widgets", 386)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, ownPullRequestSummary) {
		t.Errorf("summary = %+v, want %+v", got, ownPullRequestSummary)
	}
	if fork, err := p.PullRequestSummary(context.Background(), "acme/widgets", 387); err != nil || !fork.FromFork {
		t.Errorf("a pull request from a fork read as %+v, %v", fork, err)
	}
	if _, err := p.PullRequestSummary(context.Background(), "acme/widgets", 1); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("a missing pull request read as %v, want not found", err)
	}
}
