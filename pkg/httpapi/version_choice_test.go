package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type choosingEngine struct {
	supersedingEngine
	reopened, handedOver, told []int64
	reopenErr                  error
	notReady                   bool
}

func (e *choosingEngine) ReopenVersion(_ context.Context, id int64) error {
	e.reopened = append(e.reopened, id)
	return e.reopenErr
}

func (e *choosingEngine) HandVersionOver(_ context.Context, id int64) store.ChosenPullRequest {
	e.handedOver = append(e.handedOver, id)
	return store.ChosenPullRequest{Repository: "acme/app", Number: int(id), URL: fmt.Sprintf("https://forge.example.org/acme/app/pulls/%d", id), Ready: !e.notReady}
}

func (e *choosingEngine) TellTaskOfChoice(_ context.Context, id int64, by string, _ store.ChosenPullRequest) {
	if by == "alice" {
		e.told = append(e.told, id)
	}
}

type choiceFixture struct {
	server                  *Server
	engine                  *choosingEngine
	token                   string
	first, claude, opencode int64
}

func choosePath(id int64) string {
	return fmt.Sprintf("/api/v1/operator/work-items/%d/choose", id)
}

func newChoiceFixture(t *testing.T, externalID string) choiceFixture {
	t.Helper()
	reset(t)
	versions := threeVersions(t, externalID)
	f := choiceFixture{engine: &choosingEngine{}, first: versions[""], claude: versions["acp/claude-code"], opencode: versions["acp/opencode"]}
	for _, id := range versions {
		for _, statement := range []string{
			`UPDATE work_items SET state = 'awaiting_review' WHERE id = $1`,
			`INSERT INTO pull_requests (forge, repo_owner, repo_name, number, work_item_id, state) VALUES ('forgejo', 'acme', 'app', $1::bigint::int, $1::bigint, 'open')`,
		} {
			if _, err := testPool.Exec(context.Background(), statement, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	consumers, token := operatorTestConsumers(t, []string{"bronze"}, true)
	f.token = token
	f.server = &Server{Store: testStore, LeaseTTL: time.Minute, Engine: f.engine, Log: slog.New(slog.DiscardHandler), OperatorConfig: OperatorConfig{Consumers: consumers}}
	return f
}

type choiceAnswer struct {
	Choice struct {
		WorkItemID  string  `json:"workItemId"`
		State       string  `json:"state"`
		InsteadOf   *string `json:"insteadOf"`
		By          string  `json:"by"`
		Replayed    bool    `json:"replayed"`
		PullRequest struct {
			Number int     `json:"number"`
			URL    *string `json:"url"`
			Ready  bool    `json:"ready"`
		} `json:"pullRequest"`
	} `json:"choice"`
}

func (f choiceFixture) choose(t *testing.T, id int64, command string) choiceAnswer {
	t.Helper()
	w := operatorExecutionRequest(f.server, "POST", choosePath(id), f.token, "alice", map[string]any{"commandId": command})
	if w.Code != 200 {
		t.Fatalf("choose %d: %d %s", id, w.Code, w.Body)
	}
	validOperatorResponse(t, w)
	var answer choiceAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

func oneVersion(t *testing.T, externalID string) int64 {
	t.Helper()
	id, _, err := testStore.IngestAssigned(context.Background(), work.WorkItem{Provider: "vikunja", ExternalID: externalID, Team: "bronze", Title: "t",
		Target: &work.Target{Forge: "forgejo", Owner: "acme", Repo: "app", BaseBranch: "main"}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f choiceFixture) refused(t *testing.T, id int64, command string, status int, code string) {
	t.Helper()
	w := operatorExecutionRequest(f.server, "POST", choosePath(id), f.token, "alice", map[string]any{"commandId": command})
	if w.Code != status || errorCode(t, w) != code {
		t.Errorf("choose %d with %s = %d %s, want %d %s", id, command, w.Code, w.Body, status, code)
	}
	validOperatorResponse(t, w)
}

func TestAPersonChoosesTheVersionToGoOnWith(t *testing.T) {
	f := newChoiceFixture(t, "901")
	awaiting := func() int {
		t.Helper()
		w := operatorGet(f.server, f.token, "/api/v1/operator/work-items")
		validOperatorResponse(t, w)
		return strings.Count(w.Body.String(), `"awaitsChoice":true`)
	}
	if n := awaiting(); n != 3 {
		t.Errorf("%d Work Items await a choice, want all three versions", n)
	}
	answer := f.choose(t, f.opencode, "c-1")
	if n := awaiting(); n != 0 {
		t.Errorf("%d Work Items still await a choice after it was made", n)
	}
	got := answer.Choice
	if got.WorkItemID != decimalID(f.opencode) || got.State != "awaiting_review" || got.InsteadOf == nil || *got.InsteadOf != decimalID(f.first) || got.By != "alice" || got.Replayed {
		t.Errorf("choice = %+v", got)
	}
	if got.PullRequest.Number != int(f.opencode) || !got.PullRequest.Ready || got.PullRequest.URL == nil {
		t.Errorf("pull request = %+v", got.PullRequest)
	}
	if want := [][2]int64{{f.first, f.opencode}, {f.claude, f.opencode}}; !slices.Equal(f.engine.closed, want) {
		t.Errorf("closed the pull requests of %v, want %v", f.engine.closed, want)
	}
	for id, want := range map[int64]string{f.first: "withdrawn", f.claude: "withdrawn", f.opencode: "awaiting_review"} {
		if state := stateOf(t, id); state != want {
			t.Errorf("version %d is %s, want %s", id, state, want)
		}
	}
	if !slices.Equal(f.engine.told, []int64{f.opencode}) || !slices.Equal(f.engine.handedOver, []int64{f.opencode}) {
		t.Errorf("told the task of %v and handed over %v, want the chosen version once", f.engine.told, f.engine.handedOver)
	}
	detail := itemDetail(t, f.server, f.token, f.opencode)
	listed, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(listed), `"chosenBy":"alice"`); n != 1 {
		t.Errorf("%d versions are shown as chosen by alice, want one: %s", n, listed)
	}

	if again := f.choose(t, f.opencode, "c-1"); !again.Choice.Replayed {
		t.Errorf("a repeated command = %+v, want replayed", again.Choice)
	}
	if again := f.choose(t, f.opencode, "c-2"); again.Choice.Replayed || again.Choice.InsteadOf != nil {
		t.Errorf("choosing the chosen version = %+v", again.Choice)
	}
	if !slices.Equal(f.engine.told, []int64{f.opencode}) {
		t.Errorf("the task was told %d times of one choice", len(f.engine.told))
	}
	if !slices.Equal(f.engine.handedOver, []int64{f.opencode, f.opencode, f.opencode}) {
		t.Errorf("handed over %v, want the draft mark tried again on every repeat", f.engine.handedOver)
	}
}

func TestAPersonChangesTheirMindAboutAVersion(t *testing.T) {
	f := newChoiceFixture(t, "902")
	f.choose(t, f.opencode, "c-1")
	f.engine.closed, f.engine.reopened = nil, nil
	got := f.choose(t, f.claude, "c-2").Choice
	if got.State != "awaiting_review" || got.InsteadOf == nil || *got.InsteadOf != decimalID(f.opencode) {
		t.Errorf("choice = %+v", got)
	}
	if !slices.Equal(f.engine.reopened, []int64{f.claude}) || !slices.Equal(f.engine.closed, [][2]int64{{f.opencode, f.claude}}) {
		t.Errorf("reopened %v and closed %v", f.engine.reopened, f.engine.closed)
	}
	f.refused(t, f.opencode, "c-1", 409, "choice_replaced")
	f.refused(t, f.opencode, "c-2", 409, "command_conflict")
	if stateOf(t, f.claude) != "awaiting_review" || stateOf(t, f.opencode) != "withdrawn" {
		t.Errorf("a repeated command of the earlier choice changed the versions: %s and %s", stateOf(t, f.claude), stateOf(t, f.opencode))
	}
}

func TestAForgeThatRefusesLeavesTheVersionsAsTheyWere(t *testing.T) {
	f := newChoiceFixture(t, "903")
	f.engine.reopenErr = errors.New("the source branch is gone")
	f.refused(t, f.opencode, "c-1", 502, "pull_request_not_open")
	f.engine.reopenErr = store.ErrVersionMerged
	f.refused(t, f.opencode, "c-1", 409, "version_merged")
	for _, id := range []int64{f.first, f.claude, f.opencode} {
		if state := stateOf(t, id); state != "awaiting_review" {
			t.Errorf("version %d is %s after a refusal", id, state)
		}
	}
	if len(f.engine.closed)+len(f.engine.handedOver)+len(f.engine.told) != 0 {
		t.Errorf("a refused choice closed %v, handed over %v and told the task %v", f.engine.closed, f.engine.handedOver, f.engine.told)
	}
	if n := countRows(t, `SELECT count(*) FROM audit_log WHERE action = $1`, store.ActionVersionChosen); n != 0 {
		t.Errorf("%d refused choices audited as made", n)
	}
}

func TestWhatCannotBeChosen(t *testing.T) {
	f := newChoiceFixture(t, "904")
	path := choosePath(f.opencode)
	if w := operatorExecutionRequest(f.server, "POST", path, f.token, "alice", map[string]any{}); w.Code != 400 || errorCode(t, w) != "command_required" {
		t.Errorf("a choice without a commandId: %d %s", w.Code, w.Body)
	}
	if w := operatorExecutionRequest(f.server, "POST", path, f.token, "", map[string]any{"commandId": "c-1"}); w.Code != 400 || errorCode(t, w) != "actor_required" {
		t.Errorf("a choice by nobody: %d %s", w.Code, w.Body)
	}
	readers, readToken := operatorTestConsumers(t, []string{"bronze"}, false)
	outsiders, otherTeam := operatorTestConsumers(t, []string{"silver"}, true)
	readers[0].Principal.Name, outsiders[0].Principal.Name = "reader", "outsider"
	f.server.OperatorConfig.Consumers = append(append(f.server.OperatorConfig.Consumers, readers...), outsiders...)
	if w := operatorExecutionRequest(f.server, "POST", path, readToken, "alice", map[string]any{"commandId": "c-1"}); w.Code != 403 {
		t.Errorf("a choice from a read-only consumer: %d %s", w.Code, w.Body)
	}
	if w := operatorExecutionRequest(f.server, "POST", path, otherTeam, "alice", map[string]any{"commandId": "c-1"}); w.Code != 404 {
		t.Errorf("a choice outside the consumer's Teams: %d %s", w.Code, w.Body)
	}
	if _, err := testPool.Exec(context.Background(), `DELETE FROM pull_requests WHERE work_item_id = $1`, f.claude); err != nil {
		t.Fatal(err)
	}
	f.refused(t, f.claude, "c-1", 409, "version_without_pull_request")
	single := oneVersion(t, "905")
	f.refused(t, single, "c-1", 409, "nothing_to_choose")
	if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET operator_owned = true WHERE id = $1`, single); err != nil {
		t.Fatal(err)
	}
	f.refused(t, single, "c-1", 409, "operator_owned")
	if len(f.engine.reopened) != 0 {
		t.Errorf("the forge was asked to reopen %v for a choice Ploeg refuses", f.engine.reopened)
	}
}

func TestATeamSaysThatItsVersionsCanBeChosen(t *testing.T) {
	f := newChoiceFixture(t, "906")
	teams := func(engine ShiftEngine) string {
		f.server.Engine = engine
		w := operatorGet(f.server, f.token, "/api/v1/operator/teams")
		if w.Code != 200 {
			t.Fatalf("teams: %d %s", w.Code, w.Body)
		}
		validOperatorResponse(t, w)
		return w.Body.String()
	}
	if got := teams(f.engine); !strings.Contains(got, `"chooseVersion":true`) {
		t.Errorf("Teams do not say a version can be chosen: %s", got)
	}
	if got := teams(&f.engine.supersedingEngine); strings.Contains(got, "chooseVersion") {
		t.Errorf("Teams promise a choice without a forge: %s", got)
	}
	w := operatorExecutionRequest(f.server, "POST", choosePath(f.opencode), f.token, "alice", map[string]any{"commandId": "c-1"})
	if w.Code != 503 {
		t.Errorf("a choice without a forge: %d %s", w.Code, w.Body)
	}
}

func TestAWriterOfAVersionIsToldToOpenADraft(t *testing.T) {
	reset(t)
	versions := threeVersions(t, "907")
	claims := map[int64]bool{}
	open := func(id int64) claimResponse {
		t.Helper()
		ctx := context.Background()
		if _, err := testPool.Exec(ctx, `UPDATE work_items SET state = 'queued' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		shift, err := testStore.OpenShift(ctx, id, "bronze", fmt.Sprintf("agents/%d", id), 5)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := testStore.OpenRound(ctx, shift, 0, []store.Role{{Name: "builder", Writes: true, Cap: 1}}); err != nil {
			t.Fatal(err)
		}
		status, claim := postClaim(t, apiServer(t, nil), `{"team":"bronze","role":"builder","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
		if status != 200 {
			t.Fatalf("claim: %d", status)
		}
		return claim
	}
	for _, id := range []int64{versions[""], versions["acp/opencode"]} {
		if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET harness_requested = NULL WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		claims[id] = open(id).OpenAsDraft
	}
	if !claims[versions[""]] || !claims[versions["acp/opencode"]] {
		t.Errorf("open as a draft = %v, want every version", claims)
	}
	if single := oneVersion(t, "908"); open(single).OpenAsDraft {
		t.Error("work with one version is told to open a draft")
	}
}
