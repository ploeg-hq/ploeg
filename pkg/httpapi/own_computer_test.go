package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/shiftengine"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/team"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// branchForge is a forge a person pushes branches to and Ploeg opens pull
// requests at.
type branchForge struct {
	provider.ForgeProvider
	heads  map[string]string
	open   map[string]int
	opened []provider.NewPullRequest
	down   bool
}

func (f *branchForge) Name() string { return "forgejo" }

func (f *branchForge) Comment(context.Context, string, int, string) error            { return nil }
func (f *branchForge) EditComment(context.Context, string, int, int64, string) error { return nil }
func (f *branchForge) ClosePullRequest(context.Context, string, int) error           { return nil }
func (f *branchForge) Comments(context.Context, string, int) ([]provider.Comment, error) {
	return nil, nil
}

func (f *branchForge) PullRequestState(context.Context, string, int) (provider.PullRequestState, error) {
	return provider.PullRequestOpen, nil
}

func (f *branchForge) PullRequestFacts(_ context.Context, _ string, pr int) (provider.PullRequestFacts, error) {
	for branch, number := range f.open {
		if number == pr {
			return provider.PullRequestFacts{State: provider.PullRequestOpen, HeadSHA: f.heads[branch]}, nil
		}
	}
	return provider.PullRequestFacts{}, fmt.Errorf("no pull request %d", pr)
}

func (f *branchForge) OpenPullRequests(_ context.Context, _, branch string) ([]int, error) {
	if f.down {
		return nil, fmt.Errorf("the forge answers 502")
	}
	if number, ok := f.open[branch]; ok {
		return []int{number}, nil
	}
	return nil, nil
}

func (f *branchForge) IsAncestor(_ context.Context, _, ancestor, _ string) (bool, error) {
	if f.heads[ancestor] == "" {
		return false, fmt.Errorf("compare: %w", provider.ErrNoSuchRef)
	}
	return f.heads[ancestor] == "base", nil
}

func (f *branchForge) PullRequestURL(_ context.Context, repo string, pr int) (string, error) {
	return fmt.Sprintf("https://forge.example/%s/pulls/%d", repo, pr), nil
}

func (f *branchForge) OpenPullRequest(ctx context.Context, repo string, pr provider.NewPullRequest) (string, error) {
	f.opened = append(f.opened, pr)
	f.open[pr.Branch] = 40 + len(f.opened)
	return f.PullRequestURL(ctx, repo, f.open[pr.Branch])
}

type ownComputerFixture struct {
	selectionFixture
	forge *branchForge
}

func newOwnComputerFixture(t *testing.T) ownComputerFixture {
	t.Helper()
	f := ownComputerFixture{selectionFixture: newSelectionFixture(t), forge: &branchForge{heads: map[string]string{}, open: map[string]int{}}}
	f.server.OperatorConfig.OwnComputer = OwnComputer{Teams: []string{"bronze"}}
	f.engine.Selections = f.server.selections()
	f.engine.Forges = map[string]provider.ForgeProvider{"forgejo": f.forge}
	return f
}

func (f ownComputerFixture) admit(t *testing.T, requestID string) int64 {
	t.Helper()
	body := admissionBody(requestID)
	body["roles"] = []map[string]any{{"role": "builder", "harness": store.HarnessOwnComputer}}
	_, id := f.admitSelection(t, body, http.StatusCreated)
	return id
}

func (f ownComputerFixture) post(t *testing.T, person string, id int64, action string, body any, status int) *httptest.ResponseRecorder {
	t.Helper()
	w := operatorExecutionRequest(f.server, "POST", fmt.Sprintf("/api/v1/operator/work-items/%d/%s", id, action), f.token, person, body)
	if w.Code != status {
		t.Fatalf("%s: %d %s, want %d", action, w.Code, w.Body, status)
	}
	validOperatorResponse(t, w)
	return w
}

func (f ownComputerFixture) refused(t *testing.T, person string, id int64, action string, body any, status int, code string) {
	t.Helper()
	if got := operatorErrorCode(t, f.post(t, person, id, action, body, status)); got != code {
		t.Fatalf("%s refused with %q, want %q", action, got, code)
	}
}

func (f ownComputerFixture) take(t *testing.T, id int64) takeResponse {
	t.Helper()
	var out takeResponse
	if err := json.Unmarshal(f.post(t, "alice", id, "take", nil, http.StatusOK).Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

type handedIn struct {
	Outcome     string  `json:"outcome"`
	Summary     *string `json:"summary"`
	StuckReason *string `json:"stuckReason"`
	PullRequest *string `json:"pullRequest"`
}

func (f ownComputerFixture) handIn(t *testing.T, id int64, taken takeResponse, report any) handedIn {
	t.Helper()
	var out handedIn
	if err := json.Unmarshal(f.post(t, "alice", id, "hand-in", map[string]any{"runId": taken.Run.ID, "report": report}, http.StatusOK).Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f ownComputerFixture) waiting(t *testing.T, id int64) *store.OperatorClientWait {
	t.Helper()
	var detail struct {
		Item store.OperatorItem `json:"item"`
	}
	if err := json.Unmarshal(operatorSchemaGET(t, f.server, f.token, fmt.Sprintf("work-items/%d", id)), &detail); err != nil {
		t.Fatal(err)
	}
	return detail.Item.WaitingForClient
}

func TestOnlyAWritingRoleOfATeamThatOffersItCanBeDoneOnAPersonsOwnComputer(t *testing.T) {
	f := newOwnComputerFixture(t)
	offers := func(role string) []string {
		var keys []string
		for _, h := range selectionTeamsRole(t, f.selectionFixture, role)["harnesses"].([]any) {
			entry := h.(map[string]any)
			if entry["key"] == store.HarnessOwnComputer && (entry["default"] != false || entry["qualification"] != "qualified") {
				t.Errorf("the own computer is offered as %v, want qualified and never the default", entry)
			}
			keys = append(keys, entry["key"].(string))
		}
		return keys
	}
	if got := offers("builder"); !slices.Contains(got, store.HarnessOwnComputer) {
		t.Errorf("builder offers %v, want a person's own computer too", got)
	}
	if got := offers("reviewer"); slices.Contains(got, store.HarnessOwnComputer) {
		t.Errorf("reviewer offers %v; a person would review their own work", got)
	}

	body := admissionBody("req-reviewer")
	body["roles"] = []map[string]any{{"role": "reviewer", "harness": store.HarnessOwnComputer}}
	w, _ := f.admitSelection(t, body, http.StatusUnprocessableEntity)
	if got := operatorErrorCode(t, w); got != "harness_not_allowed" {
		t.Errorf("a reviewer on a person's computer is refused with %q", got)
	}

	f.server.OperatorConfig.OwnComputer = OwnComputer{}
	w, _ = f.admitSelection(t, selectionBody("req-not-offered", store.HarnessOwnComputer, ""), http.StatusUnprocessableEntity)
	if !strings.Contains(w.Body.String(), "PLOEG_OWN_COMPUTER_TEAMS") {
		t.Errorf("a Team that does not offer it answers %s, want the setting that does", w.Body)
	}
}

func TestATaskOnAPersonsOwnComputerWaitsForThemAndIsClaimedByNobodyElse(t *testing.T) {
	f := newOwnComputerFixture(t)
	w, id := f.admitSelection(t, selectionBody("req-own", store.HarnessOwnComputer, "kimi-k3"), http.StatusCreated)
	if r := admissionRoles(t, w)["builder"]; r.Harness == nil || *r.Harness != store.HarnessOwnComputer || r.Model != nil {
		t.Errorf("builder resolves to %+v, want the own computer and no model", r)
	}
	wait := f.waiting(t, id)
	if wait == nil || wait.Harness == nil || *wait.Harness != store.HarnessOwnComputer || wait.ActsFor == nil || *wait.ActsFor != "alice" {
		t.Fatalf("waitingForClient = %+v, want alice's own computer", wait)
	}
	if want := store.ClientWaitMessage(store.HarnessOwnComputer, store.CarrierClient, "alice", ""); wait.Message != want || !strings.Contains(want, "own computer") {
		t.Errorf("message = %q, want %q", wait.Message, want)
	}
	for _, harness := range []string{"openhands", store.HarnessOwnComputer} {
		if code, _ := f.claim(t, harness, ""); code == http.StatusOK {
			t.Errorf("a worker reporting %s claimed a person's Run", harness)
		}
		if n, err := testStore.PendingRunsFor(context.Background(), "bronze", "builder", harness); err != nil || n != 0 {
			t.Errorf("PendingRunsFor(%q) = %d, %v; KEDA must start no worker", harness, n, err)
		}
	}
	f.refused(t, "alice", id, "claim", nil, http.StatusConflict, "no_client_run")
	f.refused(t, "bob", id, "take", nil, http.StatusForbidden, "not_your_run")
	f.refused(t, "alice", id, "hand-in", map[string]any{}, http.StatusConflict, "not_taken")
	if got := runStates(t, id); got != "pending" {
		t.Fatalf("runs = %q after the refusals, want pending", got)
	}
}

func TestAPersonTakesATaskHandsItInAndTheReviewerStarts(t *testing.T) {
	f := newOwnComputerFixture(t)
	id := f.admit(t, "req-happy")
	taken := f.take(t, id)
	if taken.AlreadyTaken || taken.Run.ActsFor != "alice" || taken.Run.Role != "builder" || !taken.Run.Writes {
		t.Fatalf("take = %+v", taken.Run)
	}
	if taken.Work.Ref != taken.Work.BaseBranch || taken.Work.BranchExists || taken.Work.Branch == "" || time.Until(taken.Work.HeldUntil) < 6*24*time.Hour {
		t.Errorf("work = %+v, want a week on a new branch from the base", taken.Work)
	}
	for _, want := range []string{"git push -u origin " + taken.Work.Branch, "ploeg-outcome.json", taken.Work.Title} {
		if !strings.Contains(taken.Work.Prompt, want) {
			t.Errorf("the prompt does not say %q", want)
		}
	}
	if again := f.take(t, id); !again.AlreadyTaken || again.Run != taken.Run || again.Work.Branch != taken.Work.Branch || again.Work.Prompt != taken.Work.Prompt {
		t.Errorf("a second take answers %+v, want the same Run and work", again.Run)
	}
	var spent, held, configured string
	if err := testPool.QueryRow(context.Background(), `SELECT s.spent::text, r.authorized::text, COALESCE(r.configured_model, '')
		FROM agent_runs r JOIN shifts s ON s.id = r.shift_id WHERE r.id = $1`, taken.Run.ID).Scan(&spent, &held, &configured); err != nil {
		t.Fatal(err)
	}
	if held != "0" && !strings.HasPrefix(held, "0.0") {
		t.Errorf("the Run holds %s of the pool (spent %s), want nothing", held, spent)
	}
	if configured != "" {
		t.Errorf("configured_model = %q; Ploeg does not know the model on a person's computer", configured)
	}

	f.refused(t, "alice", id, "hand-in", map[string]any{"runId": taken.Run.ID}, http.StatusConflict, "nothing_pushed")
	f.forge.heads[taken.Work.Branch] = "base"
	f.refused(t, "alice", id, "hand-in", map[string]any{"runId": taken.Run.ID, "report": map[string]any{"outcome": "pr_opened", "summary": "done"}},
		http.StatusConflict, "nothing_pushed")
	f.forge.heads[taken.Work.Branch] = "c0ffee1"
	f.forge.down = true
	f.refused(t, "alice", id, "hand-in", map[string]any{"runId": taken.Run.ID}, http.StatusServiceUnavailable, "forge_unavailable")
	f.forge.down = false
	f.refused(t, "bob", id, "hand-in", map[string]any{"runId": taken.Run.ID}, http.StatusForbidden, "not_your_run")
	if got := runStates(t, id); got != "running" {
		t.Fatalf("runs = %q after the refusals, want the Run still alice's", got)
	}

	got := f.handIn(t, id, taken, map[string]any{"outcome": "pr_opened", "title": "feat: add a health check", "description": "## Problem\n\nNobody knew.",
		"problem": "Nobody knew.", "solution": "A route answers 200.", "usage": map[string]any{"costUsd": 12.5}})
	if got.Outcome != "pr_opened" || got.PullRequest == nil || !strings.HasSuffix(*got.PullRequest, "/pulls/41") {
		t.Fatalf("hand-in = %+v", got)
	}
	if len(f.forge.opened) != 1 {
		t.Fatalf("opened %d pull requests, want one", len(f.forge.opened))
	}
	if pr := f.forge.opened[0]; pr.Title != "feat: add a health check" || pr.Branch != taken.Work.Branch || pr.Base != taken.Work.BaseBranch ||
		!strings.HasPrefix(pr.Body, "## Problem\n\nNobody knew.") || !strings.HasSuffix(pr.Body, taken.Work.Reference) {
		t.Errorf("opened %+v, want the agent's title and description and the reference", pr)
	}
	var outcome, head, usage string
	var poolSpent float64
	if err := testPool.QueryRow(context.Background(), `SELECT r.outcome, r.delivery->>'head', COALESCE(r.usage::text, ''), s.spent
		FROM agent_runs r JOIN shifts s ON s.id = r.shift_id WHERE r.id = $1`, taken.Run.ID).Scan(&outcome, &head, &usage, &poolSpent); err != nil {
		t.Fatal(err)
	}
	if outcome != "pr_opened" || head != "c0ffee1" || usage != "" || poolSpent != 0 {
		t.Errorf("run ended %s at %s with usage %q and %v spent", outcome, head, usage, poolSpent)
	}
	if got := runStates(t, id); got != "finished,pending" {
		t.Errorf("runs = %q, want the reviewer waiting for a worker", got)
	}
	f.refused(t, "alice", id, "hand-in", map[string]any{"runId": taken.Run.ID}, http.StatusConflict, "already_handed_in")
	var audited int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE work_item_id = $1 AND action = 'run.handed_in'
		AND actor = 'operator:workbench:alice' AND detail->>'outcome' = 'pr_opened'`, id).Scan(&audited); err != nil || audited != 1 {
		t.Errorf("run.handed_in events = %d, %v, want one of alice", audited, err)
	}
}

func TestAFixRoundComesBackToThePersonAndUpdatesTheirPullRequest(t *testing.T) {
	f := newOwnComputerFixture(t)
	f.engine.Plans = mustPlans(t, `{"bronze": {"pool": 10, "maxFixRounds": 2, "rounds": [
		{"roles": [{"name": "builder", "writes": true, "cap": 3}]},
		{"roles": [{"name": "reviewer", "writes": false, "cap": 1}]}]}}`)
	id := f.admit(t, "req-fix")
	first := f.take(t, id)
	f.forge.heads[first.Work.Branch] = "c0ffee1"
	f.handIn(t, id, first, nil)
	review, err := testStore.ClaimRole(context.Background(), "bronze", "reviewer", time.Minute, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.ReportOutcome(context.Background(), review.RunToken,
		store.Report(work.OutcomeNoChangeNeeded, "read it", "", nil, nil, nil).WithFindings("The route answers 500.").WithVerdict("request_changes")); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.EvaluateItem(context.Background(), id); err != nil {
		t.Fatal(err)
	}

	second := f.take(t, id)
	if second.AlreadyTaken || second.Run.ID == first.Run.ID || !second.Work.BranchExists || second.Work.Ref != first.Work.Branch {
		t.Fatalf("the fix Round = %+v on %+v, want a new Run on the same branch", second.Run, second.Work)
	}
	if !strings.Contains(second.Work.Prompt, "The route answers 500.") {
		t.Error("the fix Round's prompt leaves out what the reviewer found")
	}
	f.refused(t, "alice", id, "hand-in", map[string]any{"runId": second.Run.ID}, http.StatusConflict, "nothing_pushed")
	f.forge.heads[first.Work.Branch] = "c0ffee2"
	got := f.handIn(t, id, second, `{"outcome": "pr_updated", "solution": "It answers 200
now."}`)
	if got.Outcome != "pr_updated" || len(f.forge.opened) != 1 {
		t.Fatalf("hand-in = %+v with %d pull requests opened, want the first one updated", got, len(f.forge.opened))
	}
	var before, solution string
	if err := testPool.QueryRow(context.Background(), `SELECT delivery->>'headBefore', solution FROM agent_runs WHERE id = $1`, second.Run.ID).Scan(&before, &solution); err != nil {
		t.Fatal(err)
	}
	if before != "c0ffee1" || !strings.HasPrefix(solution, "It answers 200") {
		t.Errorf("the update starts at %q with solution %q", before, solution)
	}
}

func TestAPersonsReportWithoutACommitSaysWhyNothingChangedOrWhyItIsStuck(t *testing.T) {
	f := newOwnComputerFixture(t)
	id := f.admit(t, "req-no-change")
	got := f.handIn(t, id, f.take(t, id), map[string]any{"outcome": "no_change_needed", "summary": "The route is there already."})
	if got.Outcome != "no_change_needed" || got.PullRequest != nil || got.Summary == nil || *got.Summary != "The route is there already." {
		t.Errorf("hand-in = %+v, want no change with the agent's reason", got)
	}

	stuck := f.admit(t, "req-stuck")
	taken := f.take(t, stuck)
	f.refused(t, "alice", stuck, "hand-in", map[string]any{"runId": taken.Run.ID, "report": "I am done."}, http.StatusBadRequest, "invalid_report")
	f.refused(t, "alice", stuck, "hand-in", map[string]any{"runId": taken.Run.ID, "report": 7}, http.StatusBadRequest, "invalid_command")
	f.forge.heads[taken.Work.Branch] = "c0ffee9"
	got = f.handIn(t, stuck, taken, map[string]any{"outcome": "stuck", "stuckReason": "The service has no sandbox."})
	if got.Outcome != "stuck" || got.StuckReason == nil || *got.StuckReason != "The service has no sandbox." || len(f.forge.opened) != 0 {
		t.Errorf("hand-in = %+v with %d pull requests, want stuck and none", got, len(f.forge.opened))
	}
	if state := workItemState(t, stuck); state != string(work.StateNeedsHuman) {
		t.Errorf("a stuck task is %q, want needs_human", state)
	}
}

func TestAPersonHandsATaskBackToWaitOrToTheAgent(t *testing.T) {
	f := newOwnComputerFixture(t)
	id := f.admit(t, "req-back")
	taken := f.take(t, id)
	f.refused(t, "bob", id, "hand-back", map[string]any{}, http.StatusForbidden, "not_your_run")
	f.post(t, "alice", id, "hand-back", map[string]any{"runId": taken.Run.ID}, http.StatusOK)
	if f.waiting(t, id) == nil || runStates(t, id) != "pending" {
		t.Fatalf("after handing back: %q, waiting %+v", runStates(t, id), f.waiting(t, id))
	}
	f.refused(t, "alice", id, "hand-back", map[string]any{}, http.StatusConflict, "not_taken")
	if again := f.take(t, id); again.AlreadyTaken || again.Run.ID != taken.Run.ID {
		t.Fatalf("taking it again = %+v", again)
	}

	f.post(t, "alice", id, "hand-back", map[string]any{"toAgent": true}, http.StatusOK)
	if wait := f.waiting(t, id); wait != nil {
		t.Errorf("the task still waits for a person: %+v", wait)
	}
	if harness, model := pendingBuilder(t, id); harness != "openhands" || model != "deepseek-v4" {
		t.Errorf("the Run stores %s and %s, want the Role's own agent", harness, model)
	}
	if code, claimed := f.claim(t, "openhands", ""); code != http.StatusOK || claimed["workItem"] == nil {
		t.Fatalf("a worker's claim = %d %v, want the Run", code, claimed)
	}
	f.refused(t, "alice", id, "take", nil, http.StatusConflict, "no_own_computer_run")
	var attempts int
	var choices string
	if err := testPool.QueryRow(context.Background(), `SELECT attempts, COALESCE(role_choices::text, '') FROM work_items WHERE id = $1`, id).Scan(&attempts, &choices); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || strings.Contains(choices, store.HarnessOwnComputer) {
		t.Errorf("attempts = %d and choices = %s, want one attempt and no own computer in later Rounds", attempts, choices)
	}
}

func TestATaskWhosePersonPloegDoesNotKnowCanGoToTheAgent(t *testing.T) {
	f := newOwnComputerFixture(t)
	id := f.admit(t, "req-nobody")
	if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET acts_for = '' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	f.refused(t, "alice", id, "take", nil, http.StatusConflict, "person_unknown")
	f.refused(t, "alice", id, "hand-back", map[string]any{}, http.StatusConflict, "person_unknown")
	f.post(t, "alice", id, "hand-back", map[string]any{"toAgent": true}, http.StatusOK)
	if harness, _ := pendingBuilder(t, id); harness != "openhands" {
		t.Errorf("the Run stores %q, want the Role's own agent", harness)
	}
}

func TestATakenRunLeavesTheTeamsCapacityToWorkers(t *testing.T) {
	f := newOwnComputerFixture(t)
	f.take(t, f.admit(t, "req-capacity"))
	f.admitSelection(t, selectionBody("req-worker", "", ""), http.StatusCreated)
	run, err := testStore.ClaimRoleFor(context.Background(), "bronze", "builder", "openhands", time.Minute, 1, 1)
	if err != nil || run == nil {
		t.Fatalf("a Team of one worker claims %v, %v while a person works on their own computer", run, err)
	}
}

func TestAnExpiredTakeWaitsForThePersonAgainAndKeepsWhatTheyPushed(t *testing.T) {
	f := newOwnComputerFixture(t)
	id := f.admit(t, "req-expired")
	taken := f.take(t, id)
	f.forge.heads[taken.Work.Branch] = "c0ffee1"
	for _, q := range []string{`UPDATE agent_runs SET expires_at = now() - interval '1 minute' WHERE id = $1`,
		`UPDATE leases SET expires_at = now() - interval '1 minute' WHERE run_token = (SELECT run_token FROM agent_runs WHERE id = $1)`} {
		if _, err := testPool.Exec(context.Background(), q, taken.Run.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := testStore.ExpireLeases(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.ExpireRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.EvaluateItem(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.refused(t, "alice", id, "hand-in", map[string]any{"runId": taken.Run.ID}, http.StatusConflict, "not_taken")
	if wait := f.waiting(t, id); wait == nil || wait.RunID == taken.Run.ID {
		t.Fatalf("waitingForClient = %+v, want a new Run", wait)
	}
	again := f.take(t, id)
	if got := f.handIn(t, id, again, nil); got.Outcome != "pr_opened" || again.Work.Branch != taken.Work.Branch {
		t.Errorf("hand-in after the expiry = %+v on %s", got, again.Work.Branch)
	}
}

func TestARuntimeTeamOffersAPersonsOwnComputerToo(t *testing.T) {
	rig := newRuntimeE2E(t, team.RuntimeIntake{Admissions: true, Targets: []string{"example"}})
	rig.server.OperatorConfig.OwnComputer = OwnComputer{Teams: []string{allTeams}}
	rig.server.Engine.(*shiftengine.Engine).Selections = rig.server.selections()

	var teams struct {
		Teams []struct {
			ID    string `json:"id"`
			Roles []struct {
				Harnesses []store.OperatorAllowedHarness `json:"harnesses"`
			} `json:"roles"`
		} `json:"teams"`
	}
	if err := json.Unmarshal(operatorSchemaGET(t, rig.server, rig.token, "teams"), &teams); err != nil {
		t.Fatal(err)
	}
	if len(teams.Teams) != 1 || len(teams.Teams[0].Roles) != 1 {
		t.Fatalf("teams = %+v", teams.Teams)
	}
	if offered := teams.Teams[0].Roles[0].Harnesses; len(offered) != 2 || offered[0].Key != "exec" || !offered[0].Default || offered[1].Key != store.HarnessOwnComputer {
		t.Errorf("the Role offers %+v, want exec and the own computer", offered)
	}

	body := runtimeAdmission("rt-own", rig.teamID)
	body["harness"] = store.HarnessOwnComputer
	_, id := admissionFixture{server: rig.server, token: rig.token}.admit(t, body, http.StatusCreated)
	if n := countRows(t, `SELECT count(*) FROM agent_runs WHERE work_item_id = $1 AND harness_requested = $2 AND carrier = 'client'`, id, store.HarnessOwnComputer); n != 1 {
		t.Errorf("Runs for the person's own computer = %d, want 1", n)
	}
}

func TestParseOwnComputer(t *testing.T) {
	plans, err := plan.Parse(`{"strict": {"independentReview": {"model": true}, "rounds": [{"roles": [{"name": "builder", "writes": true}]}, {"roles": [{"name": "reviewer", "writes": false}]}]},
		"bronze": {"rounds": [{"roles": [{"name": "builder", "writes": true}]}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ teams, timeout, names string }{
		{"strict", "", "independentReview"}, {"*, strict", "", "independentReview"}, {"bronze", "soon", "PLOEG_OWN_COMPUTER_TIMEOUT"}, {"bronze", "-1h", "PLOEG_OWN_COMPUTER_TIMEOUT"},
	} {
		if _, err := ParseOwnComputer(c.teams, c.timeout, plans); err == nil || !strings.Contains(err.Error(), c.names) {
			t.Errorf("ParseOwnComputer(%q, %q) = %v, want an error naming %s", c.teams, c.timeout, err, c.names)
		}
	}
	facts := func(team string) []plan.RoleFacts { return plans[team].RoleFacts() }
	all, err := ParseOwnComputer(" * ", "36h", plans)
	if err != nil || all.hold() != 36*time.Hour {
		t.Fatalf("every Team: %+v, %v", all, err)
	}
	if offered := all.Offered(facts); !offered("bronze", "builder") || offered("strict", "builder") {
		t.Error("every Team must leave out the one whose reviewer needs another model")
	}
	none, err := ParseOwnComputer("", "", plans)
	if err != nil || none.Offered(facts)("bronze", "builder") {
		t.Errorf("nothing configured offers it: %+v, %v", none, err)
	}
}
