package forgejo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func TestRepositoryIsPrivateReadsTheRepository(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/acme/secret":
			_, _ = w.Write([]byte(`{"private":true}`))
		case "/api/v1/repos/acme/open":
			_, _ = w.Write([]byte(`{"private":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	p := &Provider{BaseURL: srv.URL, Token: "tok"}
	for repo, want := range map[string]bool{"acme/secret": true, "acme/open": false} {
		if got, err := provider.RepositoryIsPrivate(context.Background(), p, repo); err != nil || got != want {
			t.Errorf("%s: private = %v, err = %v, want %v", repo, got, err, want)
		}
	}
	if private, err := provider.RepositoryIsPrivate(context.Background(), p, "acme/gone"); err == nil || private {
		t.Errorf("private = %v, err = %v for a repository Forgejo does not show, want an error", private, err)
	}
}
