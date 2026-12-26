package github

import (
	"context"
	"net/http"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func TestRepositoryIsPrivateReadsTheRepository(t *testing.T) {
	f, p := newFake(t)
	f.json("GET /repos/acme/secret", http.StatusOK, `{"private":true}`)
	f.json("GET /repos/acme/open", http.StatusOK, `{"private":false}`)
	f.json("GET /repos/acme/gone", http.StatusNotFound, `{"message":"Not Found"}`)
	for repo, want := range map[string]bool{"acme/secret": true, "acme/open": false} {
		if got, err := provider.RepositoryIsPrivate(context.Background(), p, repo); err != nil || got != want {
			t.Errorf("%s: private = %v, err = %v, want %v", repo, got, err, want)
		}
	}
	if private, err := provider.RepositoryIsPrivate(context.Background(), p, "acme/gone"); err == nil || private {
		t.Errorf("private = %v, err = %v for a repository GitHub does not show, want an error", private, err)
	}
}
