package gitlab

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestTokenForActsOnEachProjectWithItsOwnTokenAndFailsClosed(t *testing.T) {
	seen := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.URL.EscapedPath()] = r.Header.Get("PRIVATE-TOKEN")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1}`))
	}))
	defer srv.Close()
	refused := errors.New("no connection reaches the project")
	p := &Provider{BaseURL: srv.URL, Token: "static-token", TokenFor: func(_ context.Context, project string) (string, error) {
		switch project {
		case "acme/team/app":
			return "token-team", nil
		case "acme/other":
			return "token-other", nil
		}
		return "", refused
	}}
	ctx := context.Background()
	if err := p.Comment(ctx, "acme/team/app", 7, "card"); err != nil {
		t.Fatal(err)
	}
	if err := p.Comment(ctx, "acme/other", 3, "card"); err != nil {
		t.Fatal(err)
	}
	if got := seen["/api/v4/projects/acme%2Fteam%2Fapp/merge_requests/7/notes"]; got != "token-team" {
		t.Fatalf("acme/team/app was sent %q, want its own connection's token", got)
	}
	if got := seen["/api/v4/projects/acme%2Fother/merge_requests/3/notes"]; got != "token-other" {
		t.Fatalf("acme/other was sent %q, want its own connection's token", got)
	}
	before := len(seen)
	if err := p.Comment(ctx, "acme/unknown", 1, "card"); !errors.Is(err, refused) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if _, err := p.PullRequestFacts(ctx, "acme/unknown", 1); !errors.Is(err, refused) {
		t.Fatalf("facts err = %v, want the refusal", err)
	}
	if len(seen) != before {
		t.Fatal("a request without a token reached GitLab")
	}
}

func TestAProjectOfAConnectionIsActedOnAtTheConnectionsURLWithItsToken(t *testing.T) {
	type request struct{ path, token string }
	record := func(seen *[]request) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*seen = append(*seen, request{r.URL.RequestURI(), r.Header.Get("PRIVATE-TOKEN")})
			w.WriteHeader(http.StatusCreated)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	var own, connected []request
	ownSrv, connectedSrv := record(&own), record(&connected)
	expired := errors.New("the connection's token expired")
	p := &Provider{BaseURL: ownSrv.URL, Token: "own-token", Connected: func(_ context.Context, project string) (string, string, error) {
		switch project {
		case "garden/storefront":
			return connectedSrv.URL + "/gitlab/", "connection-token", nil
		case "garden/expired":
			return connectedSrv.URL, "", expired
		}
		return "", "", nil
	}}
	for repo, want := range map[string]error{"garden/storefront": nil, "acme/webshop": nil, "garden/expired": expired} {
		if err := p.Comment(context.Background(), repo, 7, "card"); !errors.Is(err, want) {
			t.Fatalf("comment on %s = %v, want %v", repo, err, want)
		}
	}
	if want := []request{{"/api/v4/projects/acme%2Fwebshop/merge_requests/7/notes", "own-token"}}; !slices.Equal(own, want) {
		t.Fatalf("the release's own GitLab saw %v, want %v: a project of a connection is not its account's to act on", own, want)
	}
	if want := []request{{"/gitlab/api/v4/projects/garden%2Fstorefront/merge_requests/7/notes", "connection-token"}}; !slices.Equal(connected, want) {
		t.Fatalf("the connection's GitLab saw %v, want %v", connected, want)
	}
}
