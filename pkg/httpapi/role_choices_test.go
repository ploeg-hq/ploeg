package httpapi

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func choose(requestID string, roles ...map[string]any) map[string]any {
	body := admissionBody(requestID)
	body["roles"] = roles
	return body
}

func TestAnAdmissionChoosesPerRole(t *testing.T) {
	f := newSelectionFixture(t)
	builder := map[string]any{"role": "builder", "harness": "acp/openhands", "model": "kimi-k3"}
	reviewer := map[string]any{"role": "reviewer", "model": "glm-4.7"}
	body := choose("req-roles", reviewer, builder)
	body["harness"] = "acp/opencode"
	w, id := f.admitSelection(t, body, http.StatusCreated)
	roles := admissionRoles(t, w)
	wantResolved(t, roles, "builder", "acp/openhands", "kimi-k3")
	wantResolved(t, roles, "reviewer", "openhands", "glm-4.7")
	if harness, model := pendingBuilder(t, id); harness != "acp/openhands" || model != "kimi-k3" {
		t.Fatalf("builder Run stores %q/%q, want the choice for its Role", harness, model)
	}
	body["roles"] = []map[string]any{builder, reviewer}
	if _, again := f.admitSelection(t, body, http.StatusOK); again != id {
		t.Fatalf("the same choices in another order admitted %d, want %d again", again, id)
	}
	body["roles"] = []map[string]any{builder}
	if w, _ := f.admitSelection(t, body, http.StatusConflict); !strings.Contains(w.Body.String(), "request_conflict") {
		t.Fatalf("other choices under one requestId: %s", w.Body)
	}

	validateOperatorSchema(t, operatorSchemaGET(t, f.server, f.token, "work-items/"+decimalID(id)))
	validateOperatorSchema(t, operatorSchemaGET(t, f.server, f.token, "work-items"))
	item, err := testStore.WorkItem(context.Background(), id)
	want := work.RoleChoices{{Role: "builder", Harness: "acp/openhands", Model: "kimi-k3"}, {Role: "reviewer", Model: "glm-4.7"}}
	if err != nil || !reflect.DeepEqual(item.RoleChoices, want) {
		t.Fatalf("stored choices = %v (%v), want %v", item.RoleChoices, err, want)
	}
}

func TestAChoiceItsRoleDoesNotAdmitIsRefusedAndNeverReplacedByTheDefault(t *testing.T) {
	f := newSelectionFixture(t)
	for name, tc := range map[string]struct {
		roles  []map[string]any
		status int
		code   string
	}{
		"a Harness only another Role admits": {[]map[string]any{{"role": "reviewer", "harness": "acp/openhands"}}, 422, "harness_not_allowed"},
		"a model only another Role lists":    {[]map[string]any{{"role": "reviewer", "model": "kimi-k3"}}, 422, "model_not_allowed"},
		"an unqualified Harness":             {[]map[string]any{{"role": "builder", "harness": "acp/qwen-code"}}, 422, "harness_unqualified"},
		"a Role outside the plan":            {[]map[string]any{{"role": "designer", "model": "kimi-k3"}}, 422, "role_not_in_plan"},
		"one Role twice":                     {[]map[string]any{{"role": "builder", "model": "kimi-k3"}, {"role": "builder", "harness": "openhands"}}, 400, "invalid_admission"},
		"a Role without a choice":            {[]map[string]any{{"role": "builder"}}, 400, "invalid_admission"},
		"a malformed Harness":                {[]map[string]any{{"role": "builder", "harness": "Open Code"}}, 400, "invalid_admission"},
	} {
		w := operatorExecutionRequest(f.server, "POST", admissionPath, f.token, "alice", choose("req-refused", tc.roles...))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%s: %d %s, want %d %s", name, w.Code, w.Body, tc.status, tc.code)
		}
	}
	if n := countRows(t, `SELECT count(*) FROM work_items`); n != 0 {
		t.Fatalf("%d Work Items after refusals", n)
	}
}

func TestATrackerBindingChoosesPerRole(t *testing.T) {
	f := newHarnessBindingFixture(t)
	w := f.do(t, "POST", bindingsPath, `{"connection":"clickup","scope":{"id":"901"},"default":"app","versions":["acp/opencode"],"roles":[{"role":"reviewer","harness":"openhands"}]}`)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	validateOperatorSchema(t, w.Body.Bytes())
	created := bindingBody(t, w)["binding"].(map[string]any)
	want := []any{map[string]any{"role": "reviewer", "harness": "openhands", "model": nil}}
	if !reflect.DeepEqual(created["roles"], want) {
		t.Fatalf("created binding roles = %v, want %v", created["roles"], want)
	}
	tracker := &pauseTracker{}
	f.assign(t, tracker, "T1")
	for harness, id := range versionRows(t, "T1") {
		item, err := testStore.WorkItem(context.Background(), id)
		if err != nil || len(item.RoleChoices) != 1 || item.RoleChoices[0].Harness != "openhands" {
			t.Errorf("version %q keeps %v (%v), want the reviewer's choice", harness, item.RoleChoices, err)
		}
	}
	path := bindingsPath + "/" + created["id"].(string)
	w = f.do(t, "PUT", path, `{"default":"app","roles":[{"role":"reviewer","harness":"acp/opencode"}]}`, "If-Match", `"`+created["revision"].(string)+`"`)
	if w.Code != 422 || bindingErrorCode(t, w) != "harness_not_allowed" {
		t.Fatalf("a Harness the reviewer does not admit: %d %s", w.Code, w.Body)
	}
	w = f.do(t, "PUT", path, `{"default":"app"}`, "If-Match", `"`+created["revision"].(string)+`"`)
	if w.Code != 200 || len(bindingBody(t, w)["binding"].(map[string]any)["roles"].([]any)) != 0 {
		t.Fatalf("replace without roles: %d %s", w.Code, w.Body)
	}
}
