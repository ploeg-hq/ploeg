package github

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var _ provider.PullRequestCloser = (*Provider)(nil)

func TestOpenPullRequests_AsksForTheRepositorysOwnHeadBranch(t *testing.T) {
	f, p := newFake(t)
	f.json("GET /repos/acme/widgets/pulls?head=acme%3Aagent%2Fvikunja-1&per_page=100&state=open", http.StatusOK,
		`[{"number":5,"head":{"ref":"agent/vikunja-1","repo":{"full_name":"acme/widgets"}}},
		  {"number":6,"head":{"ref":"agent/vikunja-1","repo":null}}]`)
	got, err := p.OpenPullRequests(context.Background(), "acme/widgets", "agent/vikunja-1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{5}; !reflect.DeepEqual(got, want) {
		t.Fatalf("open pull requests = %v, want %v", got, want)
	}
}

func TestClosePullRequest_PatchesTheStateClosed(t *testing.T) {
	f, p := newFake(t)
	f.json("PATCH /repos/acme/widgets/pulls/5", http.StatusOK, `{"number":5,"state":"closed"}`)
	if err := p.ClosePullRequest(context.Background(), "acme/widgets", 5); err != nil {
		t.Fatal(err)
	}
	if got := f.bodies[len(f.bodies)-1]; got != `{"state":"closed"}` {
		t.Fatalf("body = %s", got)
	}
}

func TestClosePullRequest_ReportsGitHubsRefusal(t *testing.T) {
	f, p := newFake(t)
	f.json("PATCH /repos/acme/widgets/pulls/5", http.StatusForbidden, `{"message":"Resource not accessible by integration"}`)
	if err := p.ClosePullRequest(context.Background(), "acme/widgets", 5); err == nil {
		t.Fatal("a refused close reported success")
	}
}

var _ provider.PullRequestPreparer = (*Provider)(nil)

func TestReopenPullRequest_PatchesTheStateOpen(t *testing.T) {
	f, p := newFake(t)
	f.json("PATCH /repos/acme/widgets/pulls/5", http.StatusOK, `{"number":5,"state":"open"}`)
	if err := p.ReopenPullRequest(context.Background(), "acme/widgets", 5); err != nil {
		t.Fatal(err)
	}
	if got := f.bodies[len(f.bodies)-1]; got != `{"state":"open"}` {
		t.Fatalf("body = %s", got)
	}
}

func TestMarkPullRequestReady_AsksGraphQLForADraft(t *testing.T) {
	f, p := newFake(t)
	f.json("GET /repos/acme/widgets/pulls/5", http.StatusOK, `{"number":5,"node_id":"PR_abc","draft":true}`)
	f.json("POST /graphql", http.StatusOK, `{"data":{"markPullRequestReadyForReview":{"pullRequest":{"isDraft":false}}}}`)
	if err := p.MarkPullRequestReady(context.Background(), "acme/widgets", 5); err != nil {
		t.Fatal(err)
	}
	var asked struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &asked); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(asked.Query, "markPullRequestReadyForReview") || asked.Variables["id"] != "PR_abc" {
		t.Fatalf("asked %+v", asked)
	}
}

func TestMarkPullRequestReady_LeavesAReadyPullRequestAlone(t *testing.T) {
	f, p := newFake(t)
	f.json("GET /repos/acme/widgets/pulls/5", http.StatusOK, `{"number":5,"node_id":"PR_abc","draft":false}`)
	if err := p.MarkPullRequestReady(context.Background(), "acme/widgets", 5); err != nil {
		t.Fatalf("a pull request that is ready already was asked for again: %v", err)
	}
}

func TestMarkPullRequestReady_ReportsAnErrorGraphQLAnswersWith200(t *testing.T) {
	f, p := newFake(t)
	f.json("GET /repos/acme/widgets/pulls/5", http.StatusOK, `{"number":5,"node_id":"PR_abc","draft":true}`)
	f.json("POST /graphql", http.StatusOK, `{"data":null,"errors":[{"message":"Resource not accessible by integration"}]}`)
	err := p.MarkPullRequestReady(context.Background(), "acme/widgets", 5)
	if err == nil || !strings.Contains(err.Error(), "not accessible") {
		t.Fatalf("err = %v, want GitHub's refusal", err)
	}
}

func TestGraphQL_StandsBesideTheRESTAPI(t *testing.T) {
	for base, want := range map[string]string{
		"https://github.com":          "https://api.github.com/graphql",
		"https://github.acme.example": "https://github.acme.example/api/graphql",
	} {
		if got := (&Provider{BaseURL: base}).graphQL(); got != want {
			t.Errorf("graphQL() of %s = %s, want %s", base, got, want)
		}
	}
}
