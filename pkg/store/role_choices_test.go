package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func chosenItem(t *testing.T, item work.WorkItem) (itemID, shiftID int64) {
	t.Helper()
	itemID = ingestVersioned(t, item)
	return itemID, openShiftFor(t, itemID)
}

func openShiftFor(t *testing.T, itemID int64) int64 {
	t.Helper()
	shiftID, err := testStore.OpenShift(context.Background(), itemID, "bronze", "agent/"+itoa(itemID), 20)
	if err != nil {
		t.Fatal(err)
	}
	return shiftID
}

func choicesOf(t *testing.T, itemID int64) work.RoleChoices {
	t.Helper()
	item, err := testStore.WorkItem(context.Background(), itemID)
	if err != nil {
		t.Fatal(err)
	}
	return item.RoleChoices
}

func TestAChoiceForOneRoleGoesBeforeTheWorkItemsOwnRequest(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	item := versionedItem("950")
	item.Harness = "acp/opencode"
	item.RoleChoices = work.RoleChoices{{Role: "builder", Model: "kimi-k3"}, {Role: "reviewer", Harness: "acp/opencode", Model: "glm-4.7"}, {Role: "tester", Harness: "openhands"}}
	id, shiftID := chosenItem(t, item)
	anyHarness := RoleSelection{Harnesses: []string{"openhands", "acp/opencode"}, DefaultHarness: "openhands", Models: []string{"deepseek-v4", "kimi-k3"}, DefaultModel: "deepseek-v4"}

	round := []Role{
		{Name: "builder", Writes: true, Cap: 1, Selection: anyHarness},
	}
	if _, err := testStore.OpenRound(ctx, shiftID, 0, round); err != nil {
		t.Fatal(err)
	}
	harness, model := storedSelection(t, shiftID, "builder")
	wantStored(t, "builder harness", harness, "acp/opencode")
	wantStored(t, "builder model", model, "kimi-k3")
	finishRuns(t, shiftID, "failed")
	if _, err := testStore.ReopenRound(ctx, shiftID, 1, round); err != nil {
		t.Fatal(err)
	}
	_, model = storedSelection(t, shiftID, "builder")
	wantStored(t, "retried builder model", model, "kimi-k3")
	finishRuns(t, shiftID, "pr_opened")

	if _, err := testStore.OpenRound(ctx, shiftID, 1, []Role{
		{Name: "reviewer", Cap: 1, Selection: reviewerSelection},
		{Name: "tester", Cap: 1, Selection: anyHarness},
	}); err != nil {
		t.Fatal(err)
	}
	harness, _ = storedSelection(t, shiftID, "reviewer")
	wantStored(t, "reviewer harness its Role no longer admits", harness, "openhands")
	harness, model = storedSelection(t, shiftID, "tester")
	wantStored(t, "tester harness", harness, "openhands")
	wantStored(t, "tester model", model, "deepseek-v4")

	detail, err := testStore.OperatorItem(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Versions) != 0 {
		t.Fatalf("versions = %+v, want none for a task with one", detail.Versions)
	}
}

func TestAWaitingRunKeepsWhatAPersonChoseForItsRole(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	item := versionedItem("951")
	item.RoleChoices = work.RoleChoices{{Role: "builder", Harness: "acp/opencode", Model: "kimi-k3"}}
	_, shiftID := chosenItem(t, item)
	if _, err := testStore.OpenRound(ctx, shiftID, 0, []Role{{Name: "builder", Writes: true, Cap: 1, Selection: builderSelection}}); err != nil {
		t.Fatal(err)
	}
	moved := RoleSelection{Harnesses: []string{"claude-code"}, DefaultHarness: "claude-code", Models: []string{"opus"}, DefaultModel: "opus"}
	if n, err := testStore.ReselectWaitingRuns(ctx, func(string, string) RoleSelection { return moved }); err != nil || n != 0 {
		t.Fatalf("reselected %d (%v), want the chosen Run left alone", n, err)
	}
	harness, model := storedSelection(t, shiftID, "builder")
	wantStored(t, "harness", harness, "acp/opencode")
	wantStored(t, "model", model, "kimi-k3")
}

func TestEveryVersionOfATaskKeepsTheChoicesForItsRoles(t *testing.T) {
	resetTables(t)
	item := versionedItem("952", "acp/opencode")
	chosen := work.RoleChoices{{Role: "reviewer", Harness: "openhands"}}
	item.RoleChoices = chosen
	first := ingestVersioned(t, item)
	second := versionsOf(t, first)["acp/opencode"]
	for _, id := range []int64{first, second} {
		if got := choicesOf(t, id); !got.Equal(chosen) {
			t.Errorf("Work Item %d keeps %v, want %v", id, got, chosen)
		}
	}
	detail, err := testStore.OperatorItem(context.Background(), first, nil)
	if err != nil || len(detail.Versions) != 2 {
		t.Fatalf("versions = %+v (%v), want both", detail.Versions, err)
	}
	for _, v := range detail.Versions {
		if len(v.Roles) != 1 || v.Roles[0].Role != "reviewer" || v.Roles[0].Harness == nil || *v.Roles[0].Harness != "openhands" || v.Roles[0].Model != nil {
			t.Errorf("version %s reads roles %+v, want the reviewer's harness", v.WorkItemID, v.Roles)
		}
	}

	item.RoleChoices = nil
	ingestVersioned(t, item)
	for _, id := range []int64{first, second} {
		if got := choicesOf(t, id); len(got) != 0 {
			t.Errorf("Work Item %d keeps %v after a new Assignment without choices", id, got)
		}
	}
}

func TestARepairKeepsTheChoicesOfTheWorkItRepairs(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	item := versionedItem("953")
	chosen := work.RoleChoices{{Role: "builder", Harness: "acp/opencode", Model: "kimi-k3"}}
	item.RoleChoices = chosen
	source := ingestVersioned(t, item)
	if _, err := testStore.pool.Exec(ctx, `UPDATE work_items SET state = 'awaiting_review' WHERE id = $1`, source); err != nil {
		t.Fatal(err)
	}
	id, _, result, err := testStore.CreateRepairFollowUp(ctx, RepairRequest{Provider: "forgejo", SourceWorkItemID: source, Repo: "acme/app", Branch: "agent/953", PR: 7, HeadSHA: "abc", Kind: RepairFailedCheck, Detail: "tests failed"})
	if err != nil || result != FollowUpCreated {
		t.Fatalf("repair = %s (%v), want one created", result, err)
	}
	if got := choicesOf(t, id); !got.Equal(chosen) {
		t.Fatalf("repair keeps %v, want %v", got, chosen)
	}
}

func TestAClaimAppliesEveryPartOfTheChoiceForItsRole(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	chosen := work.RoleChoice{Role: "reviewer", Agent: work.ChosenAgent{Ref: "agt_1@2", Name: "Rosa"}, Instructions: "Watch for missing tests.",
		Skills: []string{"skl_a"}, Tools: []string{}, MaxBudgetUSD: 0.4, MaxMinutes: 20}
	item := versionedItem("954")
	item.RoleChoices = work.RoleChoices{chosen, {Role: "tester", MaxBudgetUSD: 5}}
	_, shiftID := chosenItem(t, item)
	round := []Role{{Name: "builder", Cap: 1}, {Name: "reviewer", Cap: 1}, {Name: "tester", Cap: 1}}
	if _, err := testStore.OpenRound(ctx, shiftID, 0, round); err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]struct {
		cap    float64
		choice work.RoleChoice
	}{
		"reviewer": {0.4, chosen},
		"tester":   {1, work.RoleChoice{Role: "tester", MaxBudgetUSD: 5}},
		"builder":  {1, work.RoleChoice{Role: "builder"}},
	} {
		run, err := testStore.ClaimRole(ctx, "bronze", role, time.Minute, 1)
		if err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		if run.Authorized != want.cap || !run.Choice.Equal(want.choice) {
			t.Errorf("%s may spend %v with %+v, want %v with %+v", role, run.Authorized, run.Choice, want.cap, want.choice)
		}
		if got, err := testStore.RunChoice(ctx, run.RunToken); err != nil || !got.Equal(want.choice) {
			t.Errorf("%s's Run reads %+v (%v), want %+v", role, got, err, want.choice)
		}
	}
	if _, err := testStore.RunChoice(ctx, "no-such-run"); !errors.Is(err, ErrUnknownRun) {
		t.Errorf("an unknown Run reads %v, want ErrUnknownRun", err)
	}
}

func TestARunKeepsTheAgentItWasStartedWith(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	item := versionedItem("955")
	item.RoleChoices = work.RoleChoices{{Role: "reviewer", Harness: "claude-code", Agent: work.ChosenAgent{Ref: "agt_1@2", Name: "Rosa"}}}
	itemID, shiftID := chosenItem(t, item)
	if _, err := testStore.OpenRound(ctx, shiftID, 0, []Role{{Name: "builder", Cap: 1}, {Name: "reviewer", Cap: 1}}); err != nil {
		t.Fatal(err)
	}
	agents := func() map[string]*OperatorChosenAgent {
		t.Helper()
		runs, _, err := testStore.OperatorRuns(ctx, OperatorRunFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]*OperatorChosenAgent{}
		for _, run := range runs {
			out[run.Role] = run.Agent
		}
		return out
	}
	if got := agents(); len(got) != 2 || got["reviewer"] != nil {
		t.Fatalf("waiting Runs name %+v, want nobody before a Run starts", got)
	}
	for _, role := range []string{"builder", "reviewer"} {
		if _, err := testStore.ClaimRole(ctx, "bronze", role, time.Minute, 1); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
	}
	mustExec(t, `UPDATE work_items SET role_choices = '{"reviewer": {"agent": {"ref": "agt_1@3", "name": "Rosa the second"}}}' WHERE id = $1`, itemID)

	got := agents()
	if got["builder"] != nil {
		t.Errorf("the builder names %+v, want nobody", got["builder"])
	}
	if a := got["reviewer"]; a == nil || str(a.Ref) != "agt_1@2" || str(a.Name) != "Rosa" {
		t.Errorf("the reviewer names %+v, want the agent it was started with", a)
	}
}
