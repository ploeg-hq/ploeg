package clickup

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestListAssignedReadsAPageOfTasksWithManyCustomFields(t *testing.T) {
	options := make([]map[string]any, 20)
	for i := range options {
		options[i] = map[string]any{"id": "0f0aaaaa-0000-4000-8000-000000000000", "name": "Option", "color": "#ff7fab", "orderindex": i}
	}
	fields := make([]map[string]any, 8)
	for i := range fields {
		fields[i] = map[string]any{"id": "f0aaaaaa-0000-4000-8000-000000000000", "type": "drop_down", "type_config": map[string]any{"options": options}}
	}
	tasks := make([]map[string]any, 100)
	for i := range tasks {
		tasks[i] = map[string]any{"id": fmt.Sprintf("t%d", i), "name": "Update a package", "custom_fields": fields,
			"status": map[string]string{"status": "to do", "type": "open"}, "assignees": []map[string]any{{"id": 41, "username": "Ploeg"}}}
	}
	page, err := json.Marshal(map[string]any{"tasks": tasks, "last_page": true})
	if err != nil || len(page) < 1<<20 {
		t.Fatalf("the page is %d bytes, %v; ClickUp's are above 1 MiB", len(page), err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"user":{"id":41,"username":"Ploeg"}}`))
			return
		}
		_, _ = w.Write(page)
	}))
	defer srv.Close()
	assigned, err := (&Provider{Token: "tok", BaseURL: srv.URL}).ListAssigned(context.Background(), "901")
	if err != nil || len(assigned) != 100 {
		t.Fatalf("%d assigned tasks read, %v; want 100", len(assigned), err)
	}
}
