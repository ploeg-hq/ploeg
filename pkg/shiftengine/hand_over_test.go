package shiftengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func nextAgent(role string) *work.RoleChoice {
	return &work.RoleChoice{Role: role, Agent: work.ChosenAgent{Name: "Strong"}, Instructions: "Read the whole module first."}
}

func handOverFixture(t *testing.T, choices ...work.RoleChoice) (*Engine, *fakeTracker, int64) {
	t.Helper()
	resetTables(t)
	plans, err := plan.Parse(`{"bronze": {"pool": 10, "maxFixRounds": 1, "rounds": [
		{"roles": [{"name": "builder", "writes": true, "cap": 3}]},
		{"roles": [{"name": "reviewer", "writes": false, "cap": 1}, {"name": "security", "writes": false, "cap": 1}]}
	]}}`)
	if err != nil {
		t.Fatal(err)
	}
	tracker := &fakeTracker{}
	e := newEngine(plans)
	e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
	ctx := context.Background()
	id, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: "4100", Team: "bronze", Title: "t", RoleChoices: choices,
		Target: &work.Target{Forge: "webgrip", Owner: "webgrip", Repo: "ploeg", BaseBranch: "development"}})
	if err != nil {
		t.Fatal(err)
	}
	item, err := testStore.WorkItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureShift(ctx, id, item); err != nil {
		t.Fatal(err)
	}
	return e, tracker, id
}

type ending struct {
	outcome                           work.Outcome
	summary, stuck, verdict, findings string
	links                             []string
}

func endRun(t *testing.T, e *Engine, itemID int64, role string, end ending, agentWorked bool) store.ClaimedRun {
	t.Helper()
	ctx := context.Background()
	run, err := testStore.ClaimRole(ctx, "bronze", role, time.Minute, 0)
	if err != nil || run == nil {
		t.Fatalf("claim %s: %v", role, err)
	}
	if agentWorked {
		if err := testStore.RecordRunConfig(ctx, run.RunToken, store.RunConfig{Harness: "openhands", HarnessVersion: "1.2.3"}); err != nil {
			t.Fatal(err)
		}
	}
	report := store.Report(end.outcome, end.summary, end.stuck, end.links, nil, nil).WithVerdict(end.verdict).WithFindings(end.findings)
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, report); err != nil {
		t.Fatal(err)
	}
	if err := e.EvaluateItem(ctx, itemID); err != nil {
		t.Fatal(err)
	}
	return *run
}

func stuckBecause(why string) ending {
	return ending{outcome: work.OutcomeStuck, summary: "got half way", stuck: why}
}

var (
	delivered = ending{outcome: work.OutcomePROpened, summary: "done", links: []string{partialPullRequest}}
	approved  = ending{outcome: work.OutcomeNoChangeNeeded, summary: "fine", verdict: harness.VerdictApprove}
	rejected  = ending{outcome: work.OutcomeNoChangeNeeded, summary: "wrong", verdict: harness.VerdictRequestChanges, findings: "The total is wrong."}
)

func TestAStuckWriterIsHandedOverAndTheWorkGoesOn(t *testing.T) {
	e, tracker, id := handOverFixture(t, work.RoleChoice{Role: "builder", Agent: work.ChosenAgent{Name: "Quick"}, WhenStuck: nextAgent("builder")})
	first := endRun(t, e, id, "builder", stuckBecause("I keep breaking the tests."), true)
	if round, closed, _ := shiftRowForItem(t, id); closed || round != 1 || len(tracker.comments) != 0 {
		t.Fatalf("round %d closed %v with comments %q, want the same Round open and nobody bothered", round, closed, tracker.comments)
	}
	second := endRun(t, e, id, "builder", delivered, true)
	if second.Round != first.Round || second.Branch != first.Branch || second.Choice.Agent.Name != "Strong" || second.Choice.Instructions == "" {
		t.Fatalf("the next Run is %+v, want the agent that goes on, on the same branch", second)
	}
	endRun(t, e, id, "reviewer", approved, true)
	endRun(t, e, id, "security", approved, true)
	if got := itemState(t, id); got != string(work.StateAwaitingReview) {
		t.Fatalf("item state = %q, want awaiting_review: the stuck Run no longer counts", got)
	}
	if last := tracker.comments[len(tracker.comments)-1]; strings.Contains(last, "stuck") || strings.Contains(last, "breaking the tests") {
		t.Errorf("the task still hears that the work is stuck:\n%s", last)
	}
}

func TestAStuckWriterIsHandedOverOnce(t *testing.T) {
	e, tracker, id := handOverFixture(t, work.RoleChoice{Role: "builder", WhenStuck: nextAgent("builder")})
	endRun(t, e, id, "builder", stuckBecause("I keep breaking the tests."), true)
	endRun(t, e, id, "builder", stuckBecause("The import module is missing."), true)
	if got := itemState(t, id); got != string(work.StateNeedsHuman) {
		t.Fatalf("item state = %q, want needs_human after the second agent is stuck too", got)
	}
	if last := tracker.comments[len(tracker.comments)-1]; !strings.Contains(last, "import module is missing") {
		t.Errorf("the person does not read why the second agent stopped:\n%s", last)
	}
}

func TestOnlyTheStuckReaderIsHandedOver(t *testing.T) {
	e, _, id := handOverFixture(t, work.RoleChoice{Role: "reviewer", WhenStuck: nextAgent("reviewer")})
	endRun(t, e, id, "builder", delivered, true)
	endRun(t, e, id, "reviewer", stuckBecause("I cannot read the diff."), true)
	endRun(t, e, id, "security", approved, true)
	if run, err := testStore.ClaimRole(context.Background(), "bronze", "security", time.Minute, 0); err == nil && run != nil {
		t.Fatal("a reader that finished its review runs again")
	}
	endRun(t, e, id, "reviewer", rejected, true)
	if round, _, _ := shiftRowForItem(t, id); round != 3 {
		t.Fatalf("round = %d, want a fix round for what the reviewer that took over found", round)
	}
}

func TestAStuckRunNobodyCanHelpGoesToAPerson(t *testing.T) {
	builder := work.RoleChoice{Role: "builder", WhenStuck: nextAgent("builder")}
	for name, tc := range map[string]struct {
		choice      work.RoleChoice
		agentWorked bool
	}{
		"nobody was chosen to go on":                {work.RoleChoice{Role: "builder", Agent: work.ChosenAgent{Name: "Quick"}}, true},
		"Ploeg stopped the Run before an agent ran": {builder, false},
	} {
		e, _, id := handOverFixture(t, tc.choice)
		endRun(t, e, id, "builder", stuckBecause("target not ready"), tc.agentWorked)
		if got := itemState(t, id); got != string(work.StateNeedsHuman) {
			t.Errorf("%s: item state = %q, want needs_human", name, got)
		}
	}
}
