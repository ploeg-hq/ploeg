package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/plan"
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
		"a cap above the Role's own":         {[]map[string]any{{"role": "reviewer", "maxBudgetUsd": 1.5}}, 422, "role_budget_above_cap"},
		"a skill the Role was not given":     {[]map[string]any{{"role": "reviewer", "skills": []string{"skl_other"}}}, 422, "skill_not_offered"},
		"a tool the Role was not given":      {[]map[string]any{{"role": "reviewer", "tools": []string{"mcp_other"}}}, 422, "tool_not_offered"},
		"a cap no Run can work with":         {[]map[string]any{{"role": "reviewer", "maxBudgetUsd": 0.01}}, 400, "invalid_admission"},
		"a time limit under five minutes":    {[]map[string]any{{"role": "reviewer", "maxMinutes": 4}}, 400, "invalid_admission"},
		"instructions over 4000 characters":  {[]map[string]any{{"role": "reviewer", "instructions": strings.Repeat("é", 4001)}}, 400, "invalid_admission"},
		"instructions of white space":        {[]map[string]any{{"role": "reviewer", "instructions": " \n"}}, 400, "invalid_admission"},
		"an agent name of two lines":         {[]map[string]any{{"role": "reviewer", "agent": map[string]any{"name": "Rosa\nadmin"}}}, 400, "invalid_admission"},
		"a next agent on another's Harness":  {[]map[string]any{{"role": "reviewer", "whenStuck": map[string]any{"harness": "acp/openhands"}}}, 422, "harness_not_allowed"},
		"a next agent above the Role's cap":  {[]map[string]any{{"role": "reviewer", "whenStuck": map[string]any{"maxBudgetUsd": 1.5}}}, 422, "role_budget_above_cap"},
		"a next agent that chooses nothing":  {[]map[string]any{{"role": "reviewer", "whenStuck": map[string]any{}}}, 400, "invalid_admission"},
		"a next agent for another Role":      {[]map[string]any{{"role": "reviewer", "whenStuck": map[string]any{"role": "builder", "model": "glm-4.7"}}}, 400, "invalid_admission"},
		"a next agent with one of its own":   {[]map[string]any{{"role": "reviewer", "whenStuck": map[string]any{"model": "glm-4.7", "whenStuck": map[string]any{"model": "glm-4.7"}}}}, 400, "invalid_admission"},
		"a trial on another's Harness":       {[]map[string]any{{"role": "reviewer", "trial": map[string]any{"ref": "tr-1", "tasks": 5, "harness": "acp/openhands"}}}, 422, "harness_not_allowed"},
		"a trial without a ref":              {[]map[string]any{{"role": "reviewer", "trial": map[string]any{"tasks": 5, "model": "glm-4.7"}}}, 400, "invalid_admission"},
		"a trial of no tasks":                {[]map[string]any{{"role": "reviewer", "trial": map[string]any{"ref": "tr-1", "tasks": 0, "model": "glm-4.7"}}}, 400, "invalid_admission"},
		"a trial of too many tasks":          {[]map[string]any{{"role": "reviewer", "trial": map[string]any{"ref": "tr-1", "tasks": 101, "model": "glm-4.7"}}}, 400, "invalid_admission"},
		"a trial that chooses nothing":       {[]map[string]any{{"role": "reviewer", "trial": map[string]any{"ref": "tr-1", "tasks": 5}}}, 400, "invalid_admission"},
		"a trial with a next agent":          {[]map[string]any{{"role": "reviewer", "trial": map[string]any{"ref": "tr-1", "tasks": 5, "model": "glm-4.7", "whenStuck": map[string]any{"model": "glm-4.7"}}}}, 400, "invalid_admission"},
		"a next agent with a trial":          {[]map[string]any{{"role": "reviewer", "whenStuck": map[string]any{"model": "glm-4.7", "trial": map[string]any{"ref": "tr-1", "tasks": 5, "model": "glm-4.7"}}}}, 400, "invalid_admission"},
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
	want := []any{map[string]any{"role": "reviewer", "harness": "openhands", "model": nil, "agent": nil, "instructions": nil, "skills": nil, "tools": nil, "maxBudgetUsd": nil, "maxMinutes": nil, "whenStuck": nil, "trial": nil, "runsOn": nil}}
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

func carefulReviewer() map[string]any {
	return map[string]any{"role": "reviewer", "agent": map[string]any{"ref": "agt_rosa@3", "name": "Rosa"},
		"instructions": "Watch for missing tests.\nSay which file.", "skills": []string{"skl_static_review"}, "tools": []string{}, "maxBudgetUsd": 0.5, "maxMinutes": 20}
}

func TestAnAdmissionGivesARoleWhatItsAgentBrings(t *testing.T) {
	f := newSelectionFixture(t)
	withRunTools(t, f.server)
	_, id := f.admitSelection(t, choose("req-agent", carefulReviewer()), http.StatusCreated)
	if _, again := f.admitSelection(t, choose("req-agent", carefulReviewer()), http.StatusOK); again != id {
		t.Fatalf("the same request admitted %d, want %d again", again, id)
	}
	changed := carefulReviewer()
	changed["instructions"] = "Watch for slow queries."
	if w, _ := f.admitSelection(t, choose("req-agent", changed), http.StatusConflict); !strings.Contains(w.Body.String(), "request_conflict") {
		t.Fatalf("other instructions under one requestId: %s", w.Body)
	}
	body := operatorSchemaGET(t, f.server, f.token, "work-items/"+decimalID(id))
	validateOperatorSchema(t, body)
	var detail struct {
		Item struct{ Roles []map[string]any }
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{{"role": "reviewer", "harness": nil, "model": nil, "agent": map[string]any{"ref": "agt_rosa@3", "name": "Rosa"},
		"instructions": "Watch for missing tests.\nSay which file.", "skills": []any{"skl_static_review"}, "tools": []any{}, "maxBudgetUsd": 0.5, "maxMinutes": 20.0, "whenStuck": nil, "trial": nil, "runsOn": nil}}
	if !reflect.DeepEqual(detail.Item.Roles, want) {
		t.Fatalf("read back %v, want %v", detail.Item.Roles, want)
	}
	if n := countRows(t, `SELECT count(*) FROM audit_log WHERE detail::text LIKE '%missing tests%'`); n != 0 {
		t.Fatalf("%d audit entries repeat a person's instructions", n)
	}
}

func TestAChoiceNamesWhoGoesOnWhenItsRunIsStuck(t *testing.T) {
	f := newSelectionFixture(t)
	withRunTools(t, f.server)
	body := func(instructions string) map[string]any {
		return choose("req-next", map[string]any{"role": "reviewer", "model": "glm-4.7",
			"whenStuck": map[string]any{"agent": map[string]any{"name": "Rosa"}, "instructions": instructions, "tools": []string{}}})
	}
	_, id := f.admitSelection(t, body("Watch for missing tests."), http.StatusCreated)
	if _, again := f.admitSelection(t, body("Watch for missing tests."), http.StatusOK); again != id {
		t.Fatalf("the same request admitted %d, want %d again", again, id)
	}
	if w, _ := f.admitSelection(t, body("Watch for slow queries."), http.StatusConflict); !strings.Contains(w.Body.String(), "request_conflict") {
		t.Fatalf("another next agent under one requestId: %s", w.Body)
	}
	read := operatorSchemaGET(t, f.server, f.token, "work-items/"+decimalID(id))
	validateOperatorSchema(t, read)
	var detail struct {
		Item struct{ Roles []map[string]any }
	}
	if err := json.Unmarshal(read, &detail); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"harness": nil, "model": nil, "agent": map[string]any{"ref": nil, "name": "Rosa"}, "instructions": "Watch for missing tests.",
		"skills": nil, "tools": []any{}, "maxBudgetUsd": nil, "maxMinutes": nil}
	if got := detail.Item.Roles[0]["whenStuck"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %v, want %v", got, want)
	}
	if n := countRows(t, `SELECT count(*) FROM audit_log WHERE detail::text LIKE '%missing tests%'`); n != 0 {
		t.Fatalf("%d audit entries repeat a person's instructions", n)
	}
}

func TestATrackerBindingNamesWhoGoesOnWhenARunIsStuck(t *testing.T) {
	f := newHarnessBindingFixture(t)
	w := f.do(t, "POST", bindingsPath, `{"connection":"clickup","scope":{"id":"901"},"default":"app","roles":[{"role":"reviewer","whenStuck":{"harness":"openhands","instructions":"Read it twice."}}]}`)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	validateOperatorSchema(t, w.Body.Bytes())
	f.assign(t, &pauseTracker{}, "T1")
	want := work.RoleChoices{{Role: "reviewer", WhenStuck: &work.RoleChoice{Role: "reviewer", Harness: "openhands", Instructions: "Read it twice."}}}
	for _, id := range versionRows(t, "T1") {
		if item, err := testStore.WorkItem(context.Background(), id); err != nil || !item.RoleChoices.Equal(want) {
			t.Errorf("a task of the List keeps %+v (%v), want %+v", item.RoleChoices, err, want)
		}
	}
}

func TestAnAdmissionNamesAnAgentToTry(t *testing.T) {
	f := newSelectionFixture(t)
	withRunTools(t, f.server)
	trial := map[string]any{"ref": "tr-1", "tasks": 5, "model": "glm-4.7", "agent": map[string]any{"name": "Rosa"}, "instructions": "Watch for missing tests."}
	_, id := f.admitSelection(t, choose("req-trial", map[string]any{"role": "reviewer", "trial": trial}), http.StatusCreated)
	read := operatorSchemaGET(t, f.server, f.token, "work-items/"+decimalID(id))
	validateOperatorSchema(t, read)
	var detail struct {
		Item struct{ Roles []map[string]any }
	}
	if err := json.Unmarshal(read, &detail); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"ref": "tr-1", "tasks": 5.0, "harness": nil, "model": "glm-4.7", "agent": map[string]any{"ref": nil, "name": "Rosa"},
		"instructions": "Watch for missing tests.", "skills": nil, "tools": nil, "maxBudgetUsd": nil, "maxMinutes": nil}
	if got := detail.Item.Roles[0]["trial"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %v, want %v", got, want)
	}
	if n := countRows(t, `SELECT count(*) FROM audit_log WHERE detail::text LIKE '%missing tests%'`); n != 0 {
		t.Fatalf("%d audit entries repeat a person's instructions", n)
	}
}

func TestPloegRefusesATrialItCannotStartByItself(t *testing.T) {
	f := newSelectionFixture(t)
	try := func(role, harness string) string {
		return operatorExecutionRequest(f.server, "POST", admissionPath, f.token, "alice", choose("req-trial-refused",
			map[string]any{"role": role, "trial": map[string]any{"ref": "tr-1", "tasks": 5, "harness": harness}})).Body.String()
	}
	f.server.OperatorConfig.TeamHarnesses["bronze"]["builder"] = clientCarriedHarnesses()["bronze"]["builder"]
	if got := try("builder", "claude-environment"); !strings.Contains(got, `"trial_needs_a_worker"`) {
		t.Errorf("a Harness that runs in a person's client: %s", got)
	}
	f.server.RoleCaps = plan.Plans{}
	if got := try("reviewer", "openhands"); !strings.Contains(got, `"trial_needs_a_cap"`) {
		t.Errorf("a reading Role without a cap: %s", got)
	}
}

func TestATrackerBindingNamesAnAgentToTry(t *testing.T) {
	f := newHarnessBindingFixture(t)
	w := f.do(t, "POST", bindingsPath, `{"connection":"clickup","scope":{"id":"901"},"default":"app","roles":[{"role":"reviewer","trial":{"ref":"tr-1","tasks":5,"harness":"openhands","instructions":"Read it twice."}}]}`)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	validateOperatorSchema(t, w.Body.Bytes())
	f.assign(t, &pauseTracker{}, "T1")
	want := work.RoleChoices{{Role: "reviewer", Trial: &work.RoleTrial{Ref: "tr-1", Tasks: 5, RoleChoice: work.RoleChoice{Role: "reviewer", Harness: "openhands", Instructions: "Read it twice."}}}}
	for _, id := range versionRows(t, "T1") {
		if item, err := testStore.WorkItem(context.Background(), id); err != nil || !item.RoleChoices.Equal(want) {
			t.Errorf("a task of the List keeps %+v (%v), want %+v", item.RoleChoices, err, want)
		}
	}
}

func TestTheTeamsReadTellsWhatAnAgentOnEachRoleCanGet(t *testing.T) {
	f := newSelectionFixture(t)
	reviewer := func() map[string]any {
		t.Helper()
		body := operatorSchemaGET(t, f.server, f.token, "teams")
		validateOperatorSchema(t, body)
		var teams struct {
			Teams []struct {
				ID    string
				Roles []map[string]any
			}
		}
		if err := json.Unmarshal(body, &teams); err != nil {
			t.Fatal(err)
		}
		for _, team := range teams.Teams {
			for _, role := range team.Roles {
				if team.ID == "bronze" && role["id"] == "reviewer" {
					return role
				}
			}
		}
		t.Fatalf("no reviewer in %s", body)
		return nil
	}
	role := reviewer()
	if role["round"] != 2.0 || role["writes"] != false || role["maxBudgetUsd"] != 1.0 || role["skills"] != nil || role["tools"] != nil {
		t.Fatalf("reviewer without a tool registry = %v", role)
	}
	withRunTools(t, f.server)
	role = reviewer()
	if want := []any{map[string]any{"id": "skl_static_review", "key": "review", "name": "", "contents": []any{"review"}}}; !reflect.DeepEqual(role["skills"], want) {
		t.Errorf("skills = %v, want %v", role["skills"], want)
	}
	if want := []any{map[string]any{"id": "mcp_static_obs", "key": "obs", "name": "", "contents": []any{"search_logs"}}}; !reflect.DeepEqual(role["tools"], want) {
		t.Errorf("tools = %v, want %v", role["tools"], want)
	}
}

type labelledTracker struct {
	pauseTracker
	labels []string
}

func (p *labelledTracker) FetchItem(_ context.Context, id string) (work.WorkItem, error) {
	return work.WorkItem{Provider: "clickup", ExternalID: id, ExternalScope: "901", Title: id, Labels: p.labels}, nil
}

func TestATrackerBindingChoosesOtherAgentsForWorkWithALabel(t *testing.T) {
	f := newHarnessBindingFixture(t)
	const byLabel = `"rolesByLabel":[{"label":"Payments","roles":[{"role":"builder","harness":"acp/opencode","instructions":"Count cents."}]},{"label":"text","roles":[{"role":"reviewer","maxMinutes":20}]}]`
	w := f.do(t, "POST", bindingsPath, `{"connection":"clickup","scope":{"id":"901"},"default":"app","roles":[{"role":"builder","maxMinutes":30},{"role":"reviewer","harness":"openhands"}],`+byLabel+`}`)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	validateOperatorSchema(t, w.Body.Bytes())
	created := bindingBody(t, w)["binding"].(map[string]any)
	lines, _ := created["rolesByLabel"].([]any)
	if len(lines) != 2 || lines[0].(map[string]any)["label"] != "Payments" || lines[1].(map[string]any)["label"] != "text" {
		t.Fatalf("the binding reads back %v, want both labels in their order", created["rolesByLabel"])
	}
	var recorded string
	if err := testPool.QueryRow(context.Background(), `SELECT detail->'binding'->>'rolesByLabel' FROM audit_log WHERE action = 'tracker_binding.created'`).Scan(&recorded); err != nil || !strings.Contains(recorded, "Payments") || strings.Contains(recorded, "Count cents.") {
		t.Errorf("the audit log says %q (%v), want the labels without a person's own words", recorded, err)
	}
	usual := work.RoleChoices{{Role: "builder", MaxMinutes: 30}, {Role: "reviewer", Harness: "openhands"}}
	payments := work.RoleChoices{{Role: "builder", Harness: "acp/opencode", Instructions: "Count cents."}, usual[1]}
	for ticket, c := range map[string]struct {
		labels []string
		want   work.RoleChoices
	}{
		"T1": {nil, usual},
		"T2": {[]string{"urgent"}, usual},
		"T3": {[]string{"text", "payments"}, payments},
		"T4": {[]string{"text"}, work.RoleChoices{usual[0], {Role: "reviewer", MaxMinutes: 20}}},
	} {
		f.assign(t, &labelledTracker{labels: c.labels}, ticket)
		for _, id := range versionRows(t, ticket) {
			if item, err := testStore.WorkItem(context.Background(), id); err != nil || !item.RoleChoices.Equal(c.want) {
				t.Errorf("a task with labels %v keeps %+v (%v), want %+v", c.labels, item.RoleChoices, err, c.want)
			}
		}
	}
	path := bindingsPath + "/" + created["id"].(string)
	w = f.do(t, "PUT", path, `{"default":"app"}`, "If-Match", `"`+created["revision"].(string)+`"`)
	if w.Code != 200 || len(bindingBody(t, w)["binding"].(map[string]any)["rolesByLabel"].([]any)) != 0 {
		t.Fatalf("replace without choices per label: %d %s", w.Code, w.Body)
	}
}

func TestAChoicePerLabelIsRefusedWhenItsLabelOrItsRolesCannotDecide(t *testing.T) {
	f := newHarnessBindingFixture(t)
	const reviewer = `"roles":[{"role":"reviewer","harness":"openhands"}]`
	for name, c := range map[string]struct {
		lines, code string
		status      int
	}{
		"no label":                          {`{"label":" ",` + reviewer + `}`, "invalid_request", 400},
		"a label that names a repository":   {`{"label":"repo/app",` + reviewer + `}`, "invalid_request", 400},
		"a label named twice":               {`{"label":"text",` + reviewer + `},{"label":"Text",` + reviewer + `}`, "invalid_request", 400},
		"nothing chosen":                    {`{"label":"text","roles":[]}`, "invalid_request", 400},
		"a Harness the Role does not admit": {`{"label":"text","roles":[{"role":"reviewer","harness":"acp/opencode"}]}`, "harness_not_allowed", 422},
	} {
		w := f.do(t, "POST", bindingsPath, `{"connection":"clickup","scope":{"id":"901"},"default":"app","rolesByLabel":[`+c.lines+`]}`)
		if w.Code != c.status || bindingErrorCode(t, w) != c.code {
			t.Errorf("%s: %d %s, want %d %s", name, w.Code, w.Body, c.status, c.code)
		}
	}
}
