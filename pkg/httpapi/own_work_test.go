package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/forgejo"
	"github.com/ploeg-hq/ploeg/pkg/shiftengine"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const ownWorkPath = "/api/v1/operator/own-work"

// peoplesForge is Forgejo as far as its webhooks go, with the pull requests
// a test says people opened on it.
type peoplesForge struct {
	*forgejo.Provider
	mu     sync.Mutex
	pulls  map[int]provider.PullRequestSummary
	states map[int]provider.PullRequestState
	down   bool
}

func (f *peoplesForge) ListOpenPullRequests(context.Context, string) ([]provider.PullRequestSummary, error) {
	return nil, errors.New("the webhook must not need the list")
}

func (f *peoplesForge) PullRequestSummary(_ context.Context, _ string, number int) (provider.PullRequestSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return provider.PullRequestSummary{}, errors.New("HTTP 502")
	}
	pr, ok := f.pulls[number]
	if !ok {
		return provider.PullRequestSummary{}, provider.NotFound(errors.New("HTTP 404"))
	}
	return pr, nil
}

func (f *peoplesForge) PullRequestState(_ context.Context, _ string, number int) (provider.PullRequestState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if state, ok := f.states[number]; ok {
		return state, nil
	}
	return provider.PullRequestOpen, nil
}

// movingTracker holds one task and remembers where it was moved to.
type movingTracker struct {
	scopeReadingTracker
	moved     []work.State
	commented int
}

func (t *movingTracker) SetStatus(_ context.Context, _ string, state work.State) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.moved = append(t.moved, state)
	return nil
}

func (t *movingTracker) Comment(context.Context, string, string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.commented++
	return nil
}

func (t *movingTracker) movedTo() []work.State {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.moved)
}

type ownWorkFixture struct {
	admissionFixture
	forge   *peoplesForge
	tracker *movingTracker
}

func newOwnWorkFixture(t *testing.T) ownWorkFixture {
	t.Helper()
	f := ownWorkFixture{admissionFixture: newAdmissionFixture(t)}
	if _, err := testPool.Exec(context.Background(), "DELETE FROM forge_deliveries"); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	f.forge = &peoplesForge{Provider: &forgejo.Provider{Secret: "shh", Log: log}, states: map[int]provider.PullRequestState{},
		pulls: map[int]provider.PullRequestSummary{}}
	f.tracker = &movingTracker{scopeReadingTracker: scopeReadingTracker{items: map[string]work.WorkItem{
		"open":   {Provider: "clickup", ExternalID: "open", Title: "Sort orders by date", Description: "Newest first.", URL: "https://tracker.example/open"},
		"closed": {Provider: "clickup", ExternalID: "closed", Title: "Old", Closed: true},
	}}}
	f.server.Trackers["clickup"] = f.tracker
	f.server.OperatorConfig.Consumers[0].Principal.ReadTrackers = []string{"clickup"}
	f.server.Forges = map[string]provider.ForgeProvider{"forgejo": f.forge}
	f.engine.Forges, f.engine.DefaultForge = f.server.Forges, "forgejo"
	f.server.OwnWork = &shiftengine.OwnWorkWatch{Store: testStore, Forges: f.server.Forges, DefaultForge: "forgejo",
		Trackers: f.server.Trackers, MarkTrackerDone: true, Engine: f.engine, Log: log}
	return f
}

type ownWorkAnswer struct {
	OwnWork struct {
		WorkItemID        string                       `json:"workItemId"`
		Team              string                       `json:"team"`
		State             string                       `json:"state"`
		By                string                       `json:"by"`
		Branch            string                       `json:"branch"`
		Target            store.OperatorTarget         `json:"target"`
		PullRequest       store.OperatorOwnPullRequest `json:"pullRequest"`
		ReviewRequestedAt *time.Time                   `json:"reviewRequestedAt"`
		HandedOverAt      *time.Time                   `json:"handedOverAt"`
		CanReview         bool                         `json:"canReview"`
	} `json:"ownWork"`
	Created  bool `json:"created"`
	Replayed bool `json:"replayed"`
}

func (f ownWorkFixture) post(t *testing.T, path, person string, body any) *httptest.ResponseRecorder {
	t.Helper()
	w := operatorExecutionRequest(f.server, "POST", path, f.token, person, body)
	validOperatorResponse(t, w)
	return w
}

func (f ownWorkFixture) does(t *testing.T, path, person string, body any, want int) ownWorkAnswer {
	t.Helper()
	w := f.post(t, path, person, body)
	if w.Code != want {
		t.Fatalf("%s: %d %s, want %d", path, w.Code, w.Body, want)
	}
	var got ownWorkAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func (f ownWorkFixture) refuses(t *testing.T, path, person string, body any, status int, code string) {
	t.Helper()
	w := f.post(t, path, person, body)
	var got struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if w.Code != status || got.Error.Code != code {
		t.Errorf("%s with %v: %d %s, want %d %s", path, body, w.Code, w.Body, status, code)
	}
}

func ownItemPath(id, command string) string {
	return "/api/v1/operator/work-items/" + id + "/own-work/" + command
}

func titledOwnWork(requestID string) map[string]any {
	return map[string]any{"requestId": requestID, "team": "bronze", "target": "app", "title": "Sort orders", "description": "Newest first."}
}

func TestAPersonDoesATaskThemselves(t *testing.T) {
	f := newOwnWorkFixture(t)
	body := map[string]any{"requestId": "r1", "team": "bronze", "target": "homelab-cluster", "task": map[string]any{"connection": "clickup", "externalId": "open"}}

	own := f.does(t, ownWorkPath, "robin", body, http.StatusCreated)

	if !own.Created || own.Replayed || own.OwnWork.By != "robin" || own.OwnWork.State != "needs_human" || own.OwnWork.Branch == "" ||
		own.OwnWork.Target.Repo != "homelab-cluster" || !own.OwnWork.CanReview {
		t.Fatalf("own work = %+v", own)
	}
	if n := countRows(t, `SELECT count(*) FROM shifts`) + countRows(t, `SELECT count(*) FROM agent_runs`); n != 0 {
		t.Fatalf("%d shifts and runs; the person does this work", n)
	}
	if moved := f.tracker.movedTo(); !slices.Equal(moved, []work.State{work.StateActive}) || f.tracker.commented != 0 {
		t.Errorf("the task moved to %v with %d comments, want only that somebody works on it", moved, f.tracker.commented)
	}
	if again := f.does(t, ownWorkPath, "robin", body, http.StatusOK); !again.Replayed || again.Created || again.OwnWork.WorkItemID != own.OwnWork.WorkItemID {
		t.Errorf("the same request again = %+v", again)
	}
	if len(f.tracker.movedTo()) != 1 {
		t.Error("a repeated request moved the task again")
	}

	var detail struct {
		Item struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			OwnWork     *struct {
				By          string `json:"by"`
				CanReview   bool   `json:"canReview"`
				PullRequest any    `json:"pullRequest"`
			} `json:"ownWork"`
		} `json:"item"`
	}
	raw := operatorSchemaGET(t, f.server, f.token, "work-items/"+own.OwnWork.WorkItemID)
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Item.Title != "Sort orders by date" || detail.Item.Description != "Newest first." || detail.Item.OwnWork == nil ||
		detail.Item.OwnWork.By != "robin" || !detail.Item.OwnWork.CanReview || detail.Item.OwnWork.PullRequest != nil {
		t.Errorf("the work item = %s", raw)
	}
	var list struct {
		Items []struct {
			OwnWork *struct {
				CanReview bool `json:"canReview"`
			} `json:"ownWork"`
		} `json:"items"`
	}
	raw = operatorSchemaGET(t, f.server, f.token, "work-items")
	if err := json.Unmarshal(raw, &list); err != nil || len(list.Items) != 1 || list.Items[0].OwnWork == nil || !list.Items[0].OwnWork.CanReview {
		t.Errorf("the list = %s, %v", raw, err)
	}
}

func TestOwnWorkIsRefusedWithAReason(t *testing.T) {
	f := newOwnWorkFixture(t)
	with := func(change map[string]any) map[string]any {
		body := titledOwnWork("r")
		for key, value := range change {
			if value == nil {
				delete(body, key)
				continue
			}
			body[key] = value
		}
		return body
	}
	task := func(connection, id string) map[string]any {
		return with(map[string]any{"title": nil, "description": nil, "task": map[string]any{"connection": connection, "externalId": id}})
	}
	for name, c := range map[string]struct {
		body   map[string]any
		status int
		code   string
	}{
		"nothing to do":           {with(map[string]any{"title": nil}), 400, "invalid_own_work"},
		"a task and a title":      {with(map[string]any{"task": map[string]any{"connection": "clickup", "externalId": "open"}}), 400, "invalid_own_work"},
		"a branch git refuses":    {with(map[string]any{"branch": "-rf"}), 400, "invalid_own_work"},
		"an item and a title":     {map[string]any{"requestId": "r", "workItemId": "1", "title": "x"}, 400, "invalid_own_work"},
		"no request id":           {with(map[string]any{"requestId": nil}), 400, "invalid_own_work"},
		"a target nobody knows":   {with(map[string]any{"target": "nowhere"}), 422, "unknown_target"},
		"a team out of scope":     {with(map[string]any{"team": "gold"}), 403, "team_forbidden"},
		"a tracker out of scope":  {task("vikunja", "open"), 404, "unknown_connection"},
		"a task that is closed":   {task("clickup", "closed"), 409, "task_closed"},
		"a task that is gone":     {task("clickup", "gone"), 404, "not_found"},
		"an item that is gone":    {map[string]any{"requestId": "r", "workItemId": "999999"}, 404, "not_found"},
		"an item no number names": {map[string]any{"requestId": "r", "workItemId": "0"}, 400, "invalid_own_work"},
	} {
		t.Run(name, func(t *testing.T) { f.refuses(t, ownWorkPath, "robin", c.body, c.status, c.code) })
	}
	if n := countRows(t, `SELECT count(*) FROM work_items`); n != 0 {
		t.Fatalf("%d work items came out of refused requests", n)
	}
	if w := operatorExecutionRequest(f.server, "POST", ownWorkPath, f.readOnly, "robin", titledOwnWork("r")); w.Code != http.StatusForbidden {
		t.Errorf("a consumer that only reads: %d %s", w.Code, w.Body)
	}
	if w := operatorExecutionRequest(f.server, "POST", ownWorkPath, f.token, "", titledOwnWork("r")); w.Code != http.StatusBadRequest {
		t.Errorf("nobody named: %d %s", w.Code, w.Body)
	}
}

func TestAWebhookBringsThePullRequestAndItsReview(t *testing.T) {
	f := newOwnWorkFixture(t)
	body := titledOwnWork("r1")
	body["branch"], body["reviewWhenOpened"] = "sort-orders", true
	own := f.does(t, ownWorkPath, "robin", body, http.StatusCreated)
	f.forge.pulls[18] = provider.PullRequestSummary{Number: 18, HeadBranch: "sort-orders", HeadSHA: "h1", URL: "https://forge.example/webgrip/app/pulls/18", Author: "robin", Title: "Sort"}
	event := pullRequestEvent("opened", "h1")
	event["repository"] = map[string]any{"full_name": "webgrip/app"}
	event["sender"] = map[string]any{"login": "robin"}

	if code := forgePostEvent(t, f.server.Handler(), "shh", "pull_request", "own-1", event); code != http.StatusAccepted {
		t.Fatalf("webhook returned %d", code)
	}

	run, err := testStore.ClaimRole(context.Background(), "bronze", "reviewer", time.Minute, 1)
	if err != nil || run == nil || run.Branch != "sort-orders" || run.Writes {
		t.Fatalf("run = %+v, %v; want the reviewer on the person's branch", run, err)
	}
	if n := countRows(t, `SELECT count(*) FROM agent_runs WHERE role = 'builder'`); n != 0 {
		t.Fatal("a builder was planned on a person's branch")
	}
	review := f.does(t, ownItemPath(own.OwnWork.WorkItemID, "review"), "robin", nil, http.StatusOK)
	if !review.Replayed || review.OwnWork.PullRequest.Number != 18 || review.OwnWork.ReviewRequestedAt == nil {
		t.Errorf("asking for the review that runs = %+v, want it answered as running", review)
	}
	f.refuses(t, ownItemPath(own.OwnWork.WorkItemID, "finish"), "robin", nil, 409, "review_running")
	f.refuses(t, ownItemPath(own.OwnWork.WorkItemID, "hand-over"), "robin", nil, 409, "review_running")
}

func TestAPersonNamesTheirPullRequestAndAsksForAReview(t *testing.T) {
	f := newOwnWorkFixture(t)
	own := f.does(t, ownWorkPath, "robin", titledOwnWork("r1"), http.StatusCreated)
	id := own.OwnWork.WorkItemID
	f.forge.pulls[5] = provider.PullRequestSummary{Number: 5, HeadBranch: "mine", HeadSHA: "h"}
	f.forge.pulls[6] = provider.PullRequestSummary{Number: 6, HeadBranch: "theirs", FromFork: true}
	f.forge.pulls[7] = provider.PullRequestSummary{Number: 7, HeadBranch: "merged"}
	f.forge.states[7] = provider.PullRequestMerged

	f.refuses(t, ownItemPath(id, "review"), "robin", nil, 409, "no_pull_request")
	named := ownItemPath(id, "pull-request")
	f.refuses(t, named, "robin", map[string]any{"number": 0}, 400, "invalid_pull_request")
	f.refuses(t, named, "robin", map[string]any{"number": 6}, 422, "pull_request_from_fork")
	f.refuses(t, named, "robin", map[string]any{"number": 7}, 409, "pull_request_not_open")
	f.refuses(t, named, "robin", map[string]any{"number": 8}, 404, "pull_request_not_found")
	f.refuses(t, named, "sam", map[string]any{"number": 5}, 409, "another_persons_work")
	if got := f.does(t, named, "robin", map[string]any{"number": 5}, http.StatusOK); got.OwnWork.State != "awaiting_review" || got.OwnWork.Branch != "mine" {
		t.Fatalf("after naming the pull request = %+v", got)
	}
	f.forge.down = true
	f.refuses(t, named, "robin", map[string]any{"number": 5}, 502, "forge_unavailable")

	review := ownItemPath(id, "review")
	f.refuses(t, review, "robin", map[string]any{"budgetUsd": -1}, 400, "invalid_budget")
	f.refuses(t, review, "robin", map[string]any{"budgetUsd": 26}, 400, "budget_above_limit")
	if got := f.does(t, review, "robin", map[string]any{"budgetUsd": 0.5}, http.StatusOK); got.Replayed || got.OwnWork.State != "queued" || got.OwnWork.ReviewRequestedAt == nil {
		t.Fatalf("after asking for a review = %+v", got)
	}
	var pool float64
	if err := testPool.QueryRow(context.Background(), `SELECT budget::float8 FROM shifts`).Scan(&pool); err != nil || pool != 0.5 {
		t.Errorf("the review may spend %v, %v; want the 0.5 that was asked for", pool, err)
	}
}

func TestATeamWithoutAReaderIsNotAskedForAReview(t *testing.T) {
	f := newOwnWorkFixture(t)
	f.engine.Plans = mustPlans(t, `{"bronze": {"rounds": [{"roles": [{"name": "builder", "writes": true, "cap": 2}]}]}}`)
	own := f.does(t, ownWorkPath, "robin", titledOwnWork("r1"), http.StatusCreated)
	if own.OwnWork.CanReview {
		t.Error("the answer offers a review the Team cannot do")
	}
	f.refuses(t, ownItemPath(own.OwnWork.WorkItemID, "review"), "robin", nil, 422, "team_cannot_review")
}

func TestPloegFinishesWhatAPersonStarted(t *testing.T) {
	f := newOwnWorkFixture(t)
	own := f.does(t, ownWorkPath, "robin", titledOwnWork("r1"), http.StatusCreated)
	id := own.OwnWork.WorkItemID
	f.refuses(t, "/api/v1/operator/work-items/"+id+"/requeue", "robin", map[string]any{"commandId": "c", "poolUsd": 1}, 409, "own_work")

	got := f.does(t, ownItemPath(id, "hand-over"), "robin", map[string]any{"budgetUsd": 4}, http.StatusOK)

	if got.OwnWork.HandedOverAt == nil || got.OwnWork.State != "queued" {
		t.Fatalf("after the hand-over = %+v", got)
	}
	run, err := testStore.ClaimRole(context.Background(), "bronze", "builder", time.Minute, 3)
	if err != nil || run == nil || run.Item.OwnWork {
		t.Fatalf("run = %+v, %v; want the builder", run, err)
	}
	var facts struct {
		Facts struct {
			WorkItem store.FactsWorkItem `json:"workItem"`
		} `json:"facts"`
	}
	raw := operatorSchemaGET(t, f.server, f.token, "work-items/"+id+"/facts")
	if err := json.Unmarshal(raw, &facts); err != nil || facts.Facts.WorkItem.OwnWork == nil || facts.Facts.WorkItem.OwnWork.HandedOverAt == nil || bytes.Contains(raw, []byte("robin")) {
		t.Errorf("facts = %s, %v; want when the person did it, and not who", raw, err)
	}
	f.refuses(t, ownItemPath(id, "review"), "robin", nil, 409, "not_own_work")
	f.refuses(t, ownWorkPath, "robin", map[string]any{"requestId": "r2", "workItemId": id}, 409, "agents_work_on_it")
}

func TestAPersonHandsNothingToAgentsWhoCannotStart(t *testing.T) {
	f := newOwnWorkFixture(t)
	body := titledOwnWork("r1")
	body["target"] = "homelab-cluster"
	own := f.does(t, ownWorkPath, "robin", body, http.StatusCreated)
	f.refuses(t, ownItemPath(own.OwnWork.WorkItemID, "hand-over"), "robin", nil, 422, "target_not_ready")
}

func TestAPersonSaysTheirWorkIsDone(t *testing.T) {
	f := newOwnWorkFixture(t)
	own := f.does(t, ownWorkPath, "robin", map[string]any{"requestId": "r1", "team": "bronze", "target": "app",
		"task": map[string]any{"connection": "clickup", "externalId": "open"}}, http.StatusCreated)
	finish := ownItemPath(own.OwnWork.WorkItemID, "finish")
	f.refuses(t, finish, "sam", nil, 409, "another_persons_work")

	if got := f.does(t, finish, "robin", nil, http.StatusOK); got.OwnWork.State != "done" || got.Replayed {
		t.Fatalf("after finishing = %+v", got)
	}
	if again := f.does(t, finish, "robin", nil, http.StatusOK); !again.Replayed {
		t.Errorf("finishing twice = %+v", again)
	}
	if moved := f.tracker.movedTo(); !slices.Equal(moved, []work.State{work.StateActive, work.StateDone}) {
		t.Errorf("the task moved to %v", moved)
	}
}
