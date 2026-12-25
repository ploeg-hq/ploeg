package clickup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func TestStillAssignedReadsTheTaskAsItIsNow(t *testing.T) {
	task := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"user":{"id":41,"username":"Ploeg"}}`))
			return
		}
		if len(task) == 0 {
			http.Error(w, `{"err":"down"}`, http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(task)
	}))
	defer srv.Close()
	var checker provider.AssignmentChecker = &Provider{Token: "tok", BaseURL: srv.URL}
	set := func(assignee int, statusType string) {
		task = map[string]any{"id": "t1", "name": "Opening hours", "list": map[string]string{"id": "901"},
			"status":    map[string]string{"status": statusType, "type": statusType},
			"assignees": []map[string]any{{"id": assignee, "username": "someone"}}}
	}

	if _, err := checker.StillAssigned(context.Background(), "t1"); err == nil {
		t.Error("a task that could not be read has an answer")
	}
	for _, tc := range []struct {
		name       string
		assignee   int
		statusType string
		want       bool
	}{
		{"ours", 41, "open", true},
		{"taken back", 7, "open", false},
		{"closed since", 41, "closed", false},
	} {
		set(tc.assignee, tc.statusType)
		if got, err := checker.StillAssigned(context.Background(), "t1"); err != nil || got != tc.want {
			t.Errorf("%s: %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
}
