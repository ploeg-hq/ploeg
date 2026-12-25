package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func TestHasWriteAccessNeedsAnExactActiveDeveloperOrMore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "tok" {
			t.Errorf("missing PRIVATE-TOKEN: %q", r.Header.Get("PRIVATE-TOKEN"))
		}
		if r.URL.EscapedPath() != inspectedProject+"/members/all" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("query") {
		case "dev":
			_, _ = w.Write([]byte(`[{"username":"developer","access_level":30,"state":"active"},{"username":"dev","access_level":30,"state":"active"}]`))
		case "rep":
			_, _ = w.Write([]byte(`[{"username":"reporter","access_level":20,"state":"active"},{"username":"rep","access_level":20,"state":"active"}]`))
		case "maint":
			_, _ = w.Write([]byte(`[{"username":"maintainer","access_level":40,"state":"active"}]`))
		case "blocked":
			_, _ = w.Write([]byte(`[{"username":"blocked","access_level":40,"state":"blocked"}]`))
		case "broken":
			w.WriteHeader(http.StatusForbidden)
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(srv.Close)
	p := &Provider{BaseURL: srv.URL, Token: "tok"}
	ctx := context.Background()
	for login, want := range map[string]bool{"dev": true, "rep": false, "maint": false, "blocked": false, "stranger": false} {
		got, err := provider.HasWriteAccess(ctx, p, "acme/internal/widgets", login)
		if err != nil {
			t.Fatalf("%s: %v", login, err)
		}
		if got != want {
			t.Errorf("%s: write access = %v, want %v", login, got, want)
		}
	}
	if _, err := provider.HasWriteAccess(ctx, p, "acme/internal/widgets", "broken"); err == nil {
		t.Error("a member list GitLab refused to show read as an answer")
	}
}

func TestTheAccountOfAnAccessTokenHasNoWriteAccessOfItsOwn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `[{"username":%q,"access_level":30,"state":"active"}]`, r.URL.Query().Get("query"))
	}))
	t.Cleanup(srv.Close)
	p := &Provider{BaseURL: srv.URL, Token: "tok"}
	for login, want := range map[string]bool{
		"group_461_bot_416be4106dfc14cf3153f1af2623e75b": false,
		"project_4_bot": false,
		"service_account_group_461_9f86d081884c7d659a2feaa0c55ad015": false,
		"group_leader_botha": true,
		"project_4_botanist": true,
	} {
		got, err := p.HasWriteAccess(context.Background(), "acme/internal/widgets", login)
		if err != nil || got != want {
			t.Errorf("%s: write access = %v, %v, want %v", login, got, err, want)
		}
	}
}
