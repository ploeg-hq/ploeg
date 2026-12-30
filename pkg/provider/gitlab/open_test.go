package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var _ provider.PullRequestOpener = (*Provider)(nil)

func TestOpenPullRequest_OpensItAndReadsItsAddress(t *testing.T) {
	const link = "https://gitlab.example/acme/internal/widgets/-/merge_requests/5"
	var body map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.EscapedPath() {
		case "POST /api/v4/projects/acme%2Finternal%2Fwidgets/merge_requests":
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusCreated)
		case "GET /api/v4/projects/acme%2Finternal%2Fwidgets/merge_requests/5":
		default:
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"web_url":%q}`, link)
	}))
	defer srv.Close()
	p := &Provider{BaseURL: srv.URL}
	opened, err := p.OpenPullRequest(context.Background(), "acme/internal/widgets", provider.NewPullRequest{Branch: "agent/vik-1", Base: "main", Title: "feat: x", Body: "VIK-1"})
	if err != nil || opened != link {
		t.Fatalf("opened %q, %v; want %q", opened, err, link)
	}
	if want := (map[string]string{"source_branch": "agent/vik-1", "target_branch": "main", "title": "feat: x", "description": "VIK-1"}); !reflect.DeepEqual(body, want) {
		t.Errorf("body = %v, want %v", body, want)
	}
	if read, err := p.PullRequestURL(context.Background(), "acme/internal/widgets", 5); err != nil || read != link {
		t.Errorf("address = %q, %v; want %q", read, err, link)
	}
	if _, err := p.IsAncestor(context.Background(), "acme/internal/widgets", "agent/vik-1", "main"); !errors.Is(err, provider.ErrNoSuchRef) {
		t.Errorf("a branch that was never pushed answers %v, want ErrNoSuchRef", err)
	}
}

func TestOpenPullRequest_ReportsTheRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "403 Forbidden", http.StatusForbidden)
	}))
	defer srv.Close()
	if link, err := (&Provider{BaseURL: srv.URL}).OpenPullRequest(context.Background(), "acme/internal/widgets", provider.NewPullRequest{Branch: "b", Base: "main"}); err == nil {
		t.Fatalf("a refused pull request reported success at %q", link)
	}
}
