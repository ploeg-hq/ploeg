package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var _ provider.PullRequestOpener = (*Provider)(nil)

func TestOpenPullRequest_OpensItAndAnswersItsAddress(t *testing.T) {
	f, p := newFake(t)
	f.json("POST /repos/acme/widgets/pulls", http.StatusCreated, `{"number":5,"html_url":"https://github.com/acme/widgets/pull/5"}`)
	link, err := p.OpenPullRequest(context.Background(), "acme/widgets", provider.NewPullRequest{Branch: "agent/vik-1", Base: "main", Title: "feat: x", Body: "VIK-1"})
	if err != nil || link != "https://github.com/acme/widgets/pull/5" {
		t.Fatalf("opened %q, %v", link, err)
	}
	var body map[string]string
	_ = json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &body)
	if want := map[string]string{"head": "agent/vik-1", "base": "main", "title": "feat: x", "body": "VIK-1"}; !reflect.DeepEqual(body, want) {
		t.Fatalf("body = %v, want %v", body, want)
	}
}

func TestOpenPullRequest_ReportsGitHubsRefusal(t *testing.T) {
	f, p := newFake(t)
	f.json("POST /repos/acme/widgets/pulls", http.StatusForbidden, `{"message":"Resource not accessible by integration"}`)
	if link, err := p.OpenPullRequest(context.Background(), "acme/widgets", provider.NewPullRequest{Branch: "b", Base: "main"}); err == nil {
		t.Fatalf("a refused pull request reported success at %q", link)
	}
}

func TestPullRequestURL_ReadsTheAddressPeopleOpen(t *testing.T) {
	f, p := newFake(t)
	f.json("GET /repos/acme/widgets/pulls/5", http.StatusOK, `{"number":5,"html_url":"https://github.com/acme/widgets/pull/5"}`)
	if link, err := p.PullRequestURL(context.Background(), "acme/widgets", 5); err != nil || link != "https://github.com/acme/widgets/pull/5" {
		t.Fatalf("address = %q, %v", link, err)
	}
}

func TestIsAncestor_SaysThatABranchWasNeverPushed(t *testing.T) {
	f, p := newFake(t)
	f.json("GET /repos/acme/widgets/compare/main...agent%2Fvik-1", http.StatusNotFound, `{"message":"Not Found"}`)
	f.json("GET /repos/acme/widgets/compare/main...agent/vik-1", http.StatusNotFound, `{"message":"Not Found"}`)
	if _, err := p.IsAncestor(context.Background(), "acme/widgets", "agent/vik-1", "main"); !errors.Is(err, provider.ErrNoSuchRef) {
		t.Fatalf("a missing branch answers %v, want ErrNoSuchRef", err)
	}
}
