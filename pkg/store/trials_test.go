package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

var triedSelection = RoleSelection{
	Harnesses: []string{"openhands", "acp/opencode"}, DefaultHarness: "openhands",
	Models: []string{"deepseek-v4", "kimi-k3"}, DefaultModel: "deepseek-v4",
}

func triedOn(role string, tasks int) work.RoleChoice {
	return work.RoleChoice{Role: role, Harness: "openhands", Model: "deepseek-v4", Agent: work.ChosenAgent{Ref: "agt_1@1", Name: "Usual"}, Instructions: "Keep it small.",
		Trial: &work.RoleTrial{Ref: "tr-1", Tasks: tasks, RoleChoice: work.RoleChoice{Role: role, Harness: "acp/opencode", Model: "kimi-k3",
			Agent: work.ChosenAgent{Ref: "agt_2@4", Name: "New"}, Instructions: "Read it twice.", Skills: []string{}, MaxBudgetUSD: 0.5, MaxMinutes: 40}}}
}

func openRoundOf(t *testing.T, shiftID int64, from int, roles ...Role) {
	t.Helper()
	if _, err := testStore.OpenRound(context.Background(), shiftID, from, roles); err != nil {
		t.Fatal(err)
	}
}

func poolOf(t *testing.T, shiftID int64) (budget float64) {
	t.Helper()
	if err := testStore.pool.QueryRow(context.Background(), `SELECT budget::float8 FROM shifts WHERE id = $1`, shiftID).Scan(&budget); err != nil {
		t.Fatal(err)
	}
	return budget
}

func rowCount(t *testing.T, sql string, args ...any) (n int) {
	t.Helper()
	if err := testStore.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func trialRuns(t *testing.T, itemID int64) int {
	t.Helper()
	return rowCount(t, `SELECT count(*) FROM agent_runs WHERE work_item_id = $1 AND shadow AND trial = 'tr-1'`, itemID)
}

func TestAReadingAgentIsTriedBesideTheOneThatStandsOnTheRole(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	item := versionedItem("970")
	item.RoleChoices = work.RoleChoices{triedOn("reviewer", 5)}
	itemID, shiftID := chosenItem(t, item)
	if got := choicesOf(t, itemID); !got.Equal(item.RoleChoices) {
		t.Fatalf("stored %+v, want %+v", got, item.RoleChoices)
	}
	reviewer := Role{Name: "reviewer", Cap: 1, Selection: triedSelection}
	openRoundOf(t, shiftID, 0, reviewer, Role{Name: "security", Cap: 1, Selection: triedSelection})
	if got := poolOf(t, shiftID); got != 20.5 {
		t.Fatalf("the Shift may spend %v, want its 20 and the 0.50 of the trial", got)
	}
	if n, err := testStore.ReselectWaitingRuns(ctx, func(string, string) RoleSelection {
		return RoleSelection{Harnesses: []string{"claude-code"}, DefaultHarness: "claude-code", Models: []string{"opus"}, DefaultModel: "opus"}
	}); err != nil || n != 1 {
		t.Fatalf("reselected %d (%v), want only the Role nobody chose for", n, err)
	}

	acting, err := testStore.ClaimRole(ctx, "bronze", "reviewer", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	tried, err := testStore.ClaimRole(ctx, "bronze", "reviewer", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	if acting.Choice.Agent.Name != "Usual" || acting.Authorized != 1 || acting.Model != "deepseek-v4" {
		t.Errorf("the Role's own Run is %+v, want the agent that stands on it", acting)
	}
	if want := item.RoleChoices[0].Trial.RoleChoice; !tried.Choice.Equal(want) || tried.Authorized != 0.5 || tried.Model != "kimi-k3" {
		t.Errorf("the other Run is %+v, want the agent on trial", tried)
	}
	if got, err := testStore.RunChoice(ctx, tried.RunToken); err != nil || got.Instructions != "Read it twice." {
		t.Errorf("the tried Run reads %+v (%v), want its own instructions", got, err)
	}
	runs, _, err := testStore.OperatorRuns(ctx, OperatorRunFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range runs {
		if run.Role != "reviewer" {
			continue
		}
		if run.Shadow != (run.Trial != nil) || run.Shadow != (str(run.Agent.Ref) == "agt_2@4") {
			t.Errorf("Run %s reads shadow %v, trial %v, agent %v", run.ID, run.Shadow, run.Trial, str(run.Agent.Ref))
		}
	}
	if n := rowCount(t, `SELECT count(*) FROM audit_log WHERE action = $1 AND work_item_id = $2 AND detail->'agent'->>'name' = 'New'`, AuditTrialStarted, itemID); n != 1 {
		t.Errorf("%d audit entries for the trial, want one", n)
	}
	if n := rowCount(t, `SELECT count(*) FROM audit_log WHERE detail::text LIKE '%Read it twice%'`); n != 0 {
		t.Errorf("%d audit entries repeat a person's instructions", n)
	}
}

func TestATaskIsTriedOnce(t *testing.T) {
	resetTables(t)
	item := versionedItem("971")
	item.RoleChoices = work.RoleChoices{triedOn("reviewer", 5)}
	itemID, shiftID := chosenItem(t, item)
	reviewer := Role{Name: "reviewer", Cap: 1, Selection: triedSelection}
	openRoundOf(t, shiftID, 0, reviewer)
	if _, ok, err := testStore.ReplaceUnclaimedRound(context.Background(), shiftID, 1, []Role{{Name: "builder", Writes: true, Cap: 1}}, "the checks are red"); err != nil || !ok {
		t.Fatalf("replace the Round nobody claimed: %v %v", ok, err)
	}
	finishRuns(t, shiftID, "pr_opened")
	openRoundOf(t, shiftID, 2, reviewer)
	if n := trialRuns(t, itemID); n != 2 {
		t.Fatalf("%d tried Runs, want a new one after the first was withdrawn before it started", n)
	}
	if got := poolOf(t, shiftID); got != 20.5 {
		t.Errorf("the Shift may spend %v, want the trial paid for once", got)
	}
	mustExec(t, `UPDATE agent_runs SET started_at = now() WHERE shift_id = $1`, shiftID)
	finishRuns(t, shiftID, "no_change_needed")
	openRoundOf(t, shiftID, 3, reviewer)
	if n := trialRuns(t, itemID); n != 2 {
		t.Errorf("%d tried Runs after a second review, want no more", n)
	}
}

func TestATrialTakesNoMoreThanItsTasks(t *testing.T) {
	resetTables(t)
	var tried []int
	for _, ref := range []string{"972", "973", "974"} {
		item := versionedItem(ref)
		item.RoleChoices = work.RoleChoices{triedOn("reviewer", 2)}
		itemID, shiftID := chosenItem(t, item)
		openRoundOf(t, shiftID, 0, Role{Name: "reviewer", Cap: 1, Selection: triedSelection})
		tried = append(tried, trialRuns(t, itemID))
	}
	if tried[0] != 1 || tried[1] != 1 || tried[2] != 0 {
		t.Fatalf("tried Runs per task = %v, want the first two", tried)
	}
}

func TestATrialNeverFallsBackToAnotherAgent(t *testing.T) {
	resetTables(t)
	with := func(change func(*RoleSelection)) RoleSelection { s := triedSelection; change(&s); return s }
	for name, role := range map[string]Role{
		"a Harness the Role no longer offers": {Name: "reviewer", Cap: 1, Selection: with(func(s *RoleSelection) { s.Harnesses = []string{"openhands"} })},
		"a model the Role no longer offers":   {Name: "reviewer", Cap: 1, Selection: with(func(s *RoleSelection) { s.Models = []string{"deepseek-v4"} })},
		"a Harness a person's client runs":    {Name: "reviewer", Cap: 1, Selection: with(func(s *RoleSelection) { s.ClientCarried = []string{"acp/opencode"} })},
		"a Role without a cap":                {Name: "reviewer", Selection: triedSelection},
	} {
		item := versionedItem("975-" + strings.ReplaceAll(name, " ", "-"))
		item.RoleChoices = work.RoleChoices{triedOn("reviewer", 5)}
		itemID, shiftID := chosenItem(t, item)
		openRoundOf(t, shiftID, 0, role)
		if n := trialRuns(t, itemID); n != 0 {
			t.Errorf("%s: %d tried Runs, want none", name, n)
		}
		if n := rowCount(t, `SELECT count(*) FROM agent_runs WHERE shift_id = $1 AND NOT shadow`, shiftID); n != 1 {
			t.Errorf("%s: %d Runs of the Role itself, want one", name, n)
		}
	}
}

func TestAWritingAgentIsTriedAsAnotherVersion(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	reviewer := work.RoleChoice{Role: "reviewer", Instructions: "Watch for missing tests."}
	item := versionedItem("976")
	item.RoleChoices = work.RoleChoices{triedOn("builder", 5), reviewer}
	first, shiftID := chosenItem(t, item)
	mustExec(t, `UPDATE work_items SET budget_usd = 7, acts_for = 'rosa', harness_requested = 'openhands' WHERE id = $1`, first)
	notes, _, err := testStore.AddWorkItemContext(ctx, contextUpload(first, "# notes\n"))
	if err != nil {
		t.Fatal(err)
	}
	builder := Role{Name: "builder", Writes: true, Selection: triedSelection}
	openRoundOf(t, shiftID, 0, builder)
	finishRuns(t, shiftID, "pr_opened")
	openRoundOf(t, shiftID, 1, builder)
	finishRuns(t, shiftID, "pr_opened")

	detail, err := testStore.OperatorItem(ctx, first, nil)
	if err != nil || len(detail.Versions) != 2 {
		t.Fatalf("versions = %+v (%v), want the task and the one version of the trial", detail.Versions, err)
	}
	if detail.Versions[0].Trial != nil || str(detail.Versions[1].Trial) != "tr-1" {
		t.Errorf("trials = %v and %v, want only the second", detail.Versions[0].Trial, detail.Versions[1].Trial)
	}
	version := versionsOf(t, first)["openhands"]
	want := work.RoleChoices{item.RoleChoices[0].Trial.RoleChoice, reviewer}
	if got := choicesOf(t, version); !got.Equal(want) {
		t.Fatalf("the version works with %+v, want %+v", got, want)
	}
	var budget float64
	var state, title, actsFor string
	if err := testStore.pool.QueryRow(ctx, `SELECT budget_usd::float8, state, title, acts_for FROM work_items WHERE id = $1`, version).Scan(&budget, &state, &title, &actsFor); err != nil {
		t.Fatal(err)
	}
	if budget != 7 || state != "queued" || title != item.Title || actsFor != "rosa" {
		t.Errorf("the version is %q for %s, %s with %v, want the task as it was given", title, actsFor, state, budget)
	}

	versionShift := openShiftFor(t, version)
	openRoundOf(t, versionShift, 0, builder)
	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 0)
	if err != nil || run.ShiftID != versionShift || run.Choice.Agent.Name != "New" || run.Model != "kimi-k3" {
		t.Fatalf("the version's builder is %+v (%v), want the agent on trial", run, err)
	}
	if given, err := testStore.RunContext(ctx, run.RunToken); err != nil || len(given) != 1 || given[0].ID != notes.ID {
		t.Fatalf("the version's builder is given %+v (%v), want the file of the task", given, err)
	}
	if got, err := testStore.RunContextItem(ctx, run.RunToken, notes.ID); err != nil || string(got.Content) != "# notes\n" {
		t.Fatalf("the version's builder reads %q (%v), want the file of the task", got.Content, err)
	}
	runs, err := testStore.OperatorItem(ctx, version, nil)
	if err != nil || len(runs.Runs) != 1 || str(runs.Runs[0].Trial) != "tr-1" || runs.Runs[0].Shadow {
		t.Fatalf("the version's Runs read %+v (%v), want one that acts and names the trial", runs.Runs, err)
	}
	if n := rowCount(t, `SELECT count(*) FROM work_items`); n != 2 {
		t.Errorf("%d Work Items, want no version of a version", n)
	}
	mustExec(t, `UPDATE work_items SET trial = NULL WHERE id = $1`, version)
	if given, err := testStore.RunContext(ctx, run.RunToken); err != nil || len(given) != 0 {
		t.Errorf("a version a person asked for is given %+v (%v), want only the files added to itself", given, err)
	}
}

func TestOnlyTheTaskAPersonGaveIsTried(t *testing.T) {
	for name, change := range map[string]string{
		"a version somebody asked for": `UPDATE work_items SET version_of = (SELECT id FROM work_items WHERE id <> $1) WHERE id = $1`,
		"a follow-up":                  `UPDATE work_items SET origin = 'follow_up' WHERE id = $1`,
		"a repair of a pull request":   `UPDATE work_items SET origin = 'pull_request' WHERE id = $1`,
		"the preparation of a target":  "",
	} {
		t.Run(name, func(t *testing.T) {
			resetTables(t)
			chosenItem(t, versionedItem("981"))
			item := versionedItem("982")
			item.RoleChoices = work.RoleChoices{triedOn("reviewer", 5)}
			itemID, shiftID := chosenItem(t, item)
			if change == "" {
				mustExec(t, `ALTER TABLE work_items DISABLE TRIGGER USER`)
				change = `UPDATE work_items SET kind = 'prepare_repository' WHERE id = $1`
				defer mustExec(t, `ALTER TABLE work_items ENABLE TRIGGER USER`)
			}
			mustExec(t, change, itemID)
			openRoundOf(t, shiftID, 0, Role{Name: "reviewer", Cap: 1, Selection: triedSelection})
			if n := trialRuns(t, itemID); n != 0 {
				t.Errorf("%d tried Runs, want none", n)
			}
		})
	}
}

func TestATaskWithEnoughVersionsIsNotTried(t *testing.T) {
	resetTables(t)
	item := versionedItem("977", "a", "b", "c", "d", "e")
	item.RoleChoices = work.RoleChoices{triedOn("builder", 5)}
	first, shiftID := chosenItem(t, item)
	openRoundOf(t, shiftID, 0, Role{Name: "builder", Writes: true, Cap: 1, Selection: triedSelection})
	if n := rowCount(t, `SELECT count(*) FROM work_items WHERE version_of = $1`, first); n != MaxVersions-1 {
		t.Errorf("%d versions beside the first, want the %d it had", n, MaxVersions-1)
	}
	if n := rowCount(t, `SELECT count(*) FROM audit_log WHERE action = $1`, AuditTrialStarted); n != 0 {
		t.Errorf("%d trials in the audit log, want none", n)
	}
}

func TestAFailedTriedRunDoesNotHideTheFailureOfTheRole(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	item := versionedItem("978")
	item.RoleChoices = work.RoleChoices{triedOn("reviewer", 5)}
	_, shiftID := chosenItem(t, item)
	openRoundOf(t, shiftID, 0, Role{Name: "reviewer", Cap: 1, Selection: triedSelection})
	mustExec(t, `UPDATE agent_runs SET state = 'finished', started_at = now(), finished_at = now(), outcome = CASE WHEN shadow THEN 'no_change_needed' ELSE 'failed' END WHERE shift_id = $1`, shiftID)
	failed, err := testStore.FailedRunsInRound(ctx, shiftID, 1)
	if err != nil || len(failed) != 1 || failed[0].Shadow || failed[0].Attempts != 1 {
		t.Fatalf("failed Runs = %+v (%v), want the Role's own", failed, err)
	}
	mustExec(t, `UPDATE agent_runs SET outcome = CASE WHEN shadow THEN 'no_change_needed' ELSE 'stuck' END WHERE shift_id = $1`, shiftID)
	reports, err := testStore.RoundReports(ctx, shiftID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reports {
		if r.HandedOver {
			raw, _ := json.Marshal(r)
			t.Errorf("a Run beside it reads as the one that took over: %s", raw)
		}
	}
}

func TestAStuckTriedRunIsNoAttemptOfTheRole(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	item := versionedItem("979")
	item.RoleChoices = work.RoleChoices{triedOn("reviewer", 5)}
	_, shiftID := chosenItem(t, item)
	openRoundOf(t, shiftID, 0, Role{Name: "reviewer", Cap: 1, Selection: triedSelection})
	mustExec(t, `UPDATE agent_runs SET state = 'finished', started_at = now(), finished_at = now(), outcome = CASE WHEN shadow THEN 'stuck' ELSE 'failed' END WHERE shift_id = $1`, shiftID)
	if attempt, err := testStore.ReopenRound(ctx, shiftID, 1, []Role{{Name: "reviewer", Cap: 1, Selection: triedSelection}}); err != nil || attempt != 2 {
		t.Fatalf("attempt %d (%v), want the second of the Role itself", attempt, err)
	}
	mustExec(t, `UPDATE agent_runs SET state = 'finished', started_at = now(), finished_at = now(), outcome = 'failed' WHERE shift_id = $1 AND NOT shadow`, shiftID)
	if failed, err := testStore.FailedRunsInRound(ctx, shiftID, 1); err != nil || len(failed) != 1 || failed[0].Attempts != 2 {
		t.Fatalf("failed Runs = %+v (%v), want both attempts of the Role and no hand-over", failed, err)
	}
}
