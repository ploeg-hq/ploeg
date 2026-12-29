package httpapi

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func decimalID(id int64) string { return strconv.FormatInt(id, 10) }

func versionRows(t *testing.T, externalID string) map[string]int64 {
	t.Helper()
	rows, err := testPool.Query(context.Background(), `SELECT COALESCE(w.harness_requested, ''), w.id FROM work_items w
		JOIN work_items first ON first.id = COALESCE(w.version_of, w.id) WHERE first.external_id = $1`, externalID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var harness string
		var id int64
		if err := rows.Scan(&harness, &id); err != nil {
			t.Fatal(err)
		}
		out[harness] = id
	}
	return out
}

func stateOf(t *testing.T, id int64) string {
	t.Helper()
	var state string
	if err := testPool.QueryRow(context.Background(), `SELECT state FROM work_items WHERE id = $1`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestTrackerBindingBuildsOneVersionPerHarness(t *testing.T) {
	f := newHarnessBindingFixture(t)
	w := f.do(t, "POST", bindingsPath, `{"connection":"clickup","scope":{"id":"901"},"default":"app","versions":["acp/opencode"]}`)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	validateOperatorSchema(t, w.Body.Bytes())
	created := bindingBody(t, w)["binding"].(map[string]any)
	if got := created["versions"].([]any); len(got) != 1 || got[0] != "acp/opencode" || created["harness"] != nil {
		t.Fatalf("created binding = %v", created)
	}
	tracker := &pauseTracker{}
	f.assign(t, tracker, "T1")
	versions := versionRows(t, "T1")
	if len(versions) != 2 || versions["acp/opencode"] == 0 || versions[""] == 0 {
		t.Fatalf("T1 became %v, want one Work Item for each agent", versions)
	}
	path := bindingsPath + "/" + created["id"].(string)
	w = f.do(t, "PUT", path, `{"default":"app"}`, "If-Match", `"`+created["revision"].(string)+`"`)
	if w.Code != 200 || len(bindingBody(t, w)["binding"].(map[string]any)["versions"].([]any)) != 0 {
		t.Fatalf("replace without versions: %d %s", w.Code, w.Body)
	}
	f.assign(t, tracker, "T2")
	if got := versionRows(t, "T2"); len(got) != 1 {
		t.Fatalf("T2 became %v, want one Work Item", got)
	}
}

func TestTrackerBindingRefusesVersionsItCannotBuild(t *testing.T) {
	f := newHarnessBindingFixture(t)
	for name, tc := range map[string]struct {
		fields, code string
		status       int
	}{
		"a Harness the Team does not admit": {`"versions":["acp/goose"]`, "harness_not_allowed", 422},
		"the same Harness twice":            {`"versions":["acp/opencode","acp/opencode"]`, "invalid_request", 400},
		"the binding's own Harness":         {`"harness":"acp/opencode","versions":["acp/opencode"]`, "invalid_request", 400},
		"an empty Harness":                  {`"versions":[""]`, "invalid_request", 400},
		"more than a task can have":         {`"versions":["a1","a2","a3","a4","a5","a6"]`, "invalid_request", 400},
	} {
		w := f.do(t, "POST", bindingsPath, `{"connection":"clickup","scope":{"id":"901"},"default":"app",`+tc.fields+`}`)
		if w.Code != tc.status || bindingErrorCode(t, w) != tc.code {
			t.Errorf("%s: %d %s, want %d %s", name, w.Code, w.Body, tc.status, tc.code)
		}
	}
	if n := countRows(t, `SELECT count(*) FROM tracker_bindings`); n != 0 {
		t.Fatalf("%d bindings stored after refusals", n)
	}
}

func TestOperatorAdmissionMakesVersionsOfATask(t *testing.T) {
	f := newAdmissionFixture(t)
	_, first := f.admit(t, admissionBody("v-1"), 201)
	body := admissionBody("v-2")
	body["versionOf"] = decimalID(first)
	_, second := f.admit(t, body, 201)
	if replay, id := f.admit(t, body, 200); !replay.Replayed || id != second {
		t.Fatalf("replay = %+v of %d, want %d again", replay, id, second)
	}

	validateOperatorSchema(t, operatorSchemaGET(t, f.server, f.token, "work-items/"+decimalID(first)))
	detail, err := testStore.OperatorItem(context.Background(), first, []string{"bronze"})
	if err != nil || len(detail.Versions) != 2 {
		t.Fatalf("versions = %+v (%v), want both", detail.Versions, err)
	}
	validateOperatorSchema(t, operatorSchemaGET(t, f.server, f.token, "work-items"))
	validateOperatorSchema(t, operatorSchemaGET(t, f.server, f.token, "teams"))

	for name, tc := range map[string]struct {
		versionOf, team, code string
		status                int
	}{
		"nothing":             {"999999", "bronze", "version_source_not_found", 422},
		"something malformed": {"first", "bronze", "invalid_admission", 400},
	} {
		body := admissionBody("v-refused")
		body["versionOf"], body["team"] = tc.versionOf, tc.team
		w := operatorExecutionRequest(f.server, "POST", admissionPath, f.token, "alice", body)
		if w.Code != tc.status || operatorErrorCode(t, w) != tc.code {
			t.Errorf("a version of %s: %d %s, want %d %s", name, w.Code, w.Body, tc.status, tc.code)
		}
	}
	for i := 3; i <= store.MaxVersions; i++ {
		body := admissionBody("v-" + decimalID(int64(i)))
		body["versionOf"] = decimalID(first)
		f.admit(t, body, 201)
	}
	body = admissionBody("v-over")
	body["versionOf"] = decimalID(first)
	if w := operatorExecutionRequest(f.server, "POST", admissionPath, f.token, "alice", body); w.Code != 409 || operatorErrorCode(t, w) != "version_limit" {
		t.Errorf("one version too many: %d %s", w.Code, w.Body)
	}
}

type supersedingEngine struct {
	ShiftEngine
	closed [][2]int64
}

func (e *supersedingEngine) CloseSupersededPullRequest(_ context.Context, workItemID, mergedID int64) store.VersionSuperseded {
	e.closed = append(e.closed, [2]int64{workItemID, mergedID})
	return store.VersionSuperseded{WorkItemID: workItemID, MergedID: mergedID, Repository: "acme/app", PullRequest: 9, Closed: true}
}

func threeVersions(t *testing.T, externalID string) map[string]int64 {
	t.Helper()
	if _, _, err := testStore.IngestAssigned(context.Background(), work.WorkItem{
		Provider: "vikunja", ExternalID: externalID, Team: "bronze", Title: "t", Origin: work.OriginAssignment,
		Versions: []string{"acp/claude-code", "acp/opencode"},
		Target:   &work.Target{Forge: "forgejo", Owner: "acme", Repo: "app", BaseBranch: "main"},
	}); err != nil {
		t.Fatal(err)
	}
	return versionRows(t, externalID)
}

func TestAMergeStopsTheOtherVersionsAndClosesTheirPullRequests(t *testing.T) {
	ctx := context.Background()
	reset(t)
	versions := threeVersions(t, "801")
	merged := versions["acp/opencode"]
	for _, statement := range []string{
		`UPDATE work_items SET state = 'done' WHERE id = $1`,
		`INSERT INTO pull_requests (forge, repo_owner, repo_name, number, work_item_id, state) VALUES ('forgejo', 'acme', 'app', 8, $1, 'merged')`,
		`INSERT INTO audit_log (actor, action, work_item_id, detail) VALUES ('ploegd:review', 'work_item.done', $1, '{}')`,
	} {
		if _, err := testPool.Exec(ctx, statement, merged); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET state = 'awaiting_review' WHERE id = $1`, versions[""]); err != nil {
		t.Fatal(err)
	}
	engine := &supersedingEngine{}
	s := &Server{Store: testStore, Engine: engine, Log: slog.New(slog.DiscardHandler)}
	s.SettleVersions(ctx)
	s.SettleVersions(ctx)

	for harness, id := range versions {
		if want := map[bool]string{true: "done", false: "withdrawn"}[id == merged]; stateOf(t, id) != want {
			t.Errorf("the version by %q is %s, want %s", harness, stateOf(t, id), want)
		}
	}
	want := [][2]int64{{versions[""], merged}, {versions["acp/claude-code"], merged}}
	if !slices.Equal(engine.closed, want) {
		t.Errorf("closed the pull requests of %v, want %v, each once", engine.closed, want)
	}
	if n := countRows(t, `SELECT count(*) FROM audit_log WHERE action = 'work_item.version_superseded'`); n != 2 {
		t.Errorf("%d closed pull requests audited, want 2", n)
	}
}

func TestTakingATaskBackStopsEveryVersion(t *testing.T) {
	ctx := context.Background()
	reset(t)
	versions := threeVersions(t, "802")
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET state = 'awaiting_review' WHERE id = $1`, versions[""]); err != nil {
		t.Fatal(err)
	}
	engine := &supersedingEngine{}
	s := &Server{Store: testStore, Engine: engine, Log: slog.New(slog.DiscardHandler)}
	if err := s.trackerUnassigned(ctx, "vikunja", provider.TrackerEvent{Kind: provider.TrackerUnassigned, ExternalID: "802", Team: "bronze"}); err != nil {
		t.Fatal(err)
	}
	for _, harness := range []string{"acp/claude-code", "acp/opencode"} {
		if got := stateOf(t, versions[harness]); got != "withdrawn" {
			t.Errorf("the version by %s is %s after its task was taken back", harness, got)
		}
	}
	if len(engine.closed) != 0 {
		t.Errorf("taking a task back closed pull requests %v", engine.closed)
	}
}
