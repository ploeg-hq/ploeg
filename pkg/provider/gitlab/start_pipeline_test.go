package gitlab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStartCIStartsAMergeRequestPipeline(t *testing.T) {
	for name, tc := range map[string]struct {
		code    int
		answer  string
		started bool
	}{
		"started":                             {http.StatusCreated, `{"id":9,"status":"created"}`, true},
		"the account cannot read the CI file": {http.StatusCreated, `{"id":9,"status":"failed"}`, false},
		"no job for a merge request":          {http.StatusBadRequest, `{"message":{"base":["No stages / jobs for this pipeline."]}}`, false},
		"not allowed":                         {http.StatusForbidden, `{"message":"403 Forbidden"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			asked := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked++
				if r.Method != http.MethodPost || r.URL.EscapedPath() != "/api/v4/projects/g%2Fp/merge_requests/7/pipelines" || r.Header.Get("PRIVATE-TOKEN") != "tok" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.answer))
			}))
			t.Cleanup(srv.Close)
			err := (&Provider{BaseURL: srv.URL, Token: "tok"}).StartCI(context.Background(), "g/p", 7)
			if (err == nil) != tc.started || asked != 1 {
				t.Errorf("err = %v after %d requests, want started = %v after one", err, asked, tc.started)
			}
		})
	}
}
