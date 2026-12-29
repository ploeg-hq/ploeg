package clickup

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func TestOnlyARefusedOrMissingTaskIsOutOfReach(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"deleted":             {404, `{"err":"Task not found, deleted","ECODE":"ITEM_013"}`, true},
		"hidden":              {401, `{"err":"Team not authorized","ECODE":"OAUTH_027"}`, true},
		"forbidden":           {403, `{}`, true},
		"token expired":       {401, `{"err":"Token invalid","ECODE":"OAUTH_025"}`, false},
		"rate limited":        {429, `{}`, false},
		"clickup has a fault": {500, `{}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, err := (&Provider{BaseURL: srv.URL, Token: "fixture"}).FetchItem(context.Background(), "t1")
			if err == nil || provider.OutOfReach(err) != tc.want {
				t.Fatalf("out of reach = %v for %v, want %v", provider.OutOfReach(err), err, tc.want)
			}
		})
	}
	if _, err := (&Provider{}).FetchItem(context.Background(), "t1"); !provider.OutOfReach(err) {
		t.Fatalf("a task no connection covers is not out of reach: %v", err)
	}
}
