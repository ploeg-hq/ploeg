package shiftengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const readerFirstPlan = `{"bronze": {"pool": 10, "maxFixRounds": 2, "rounds": [
	{"roles": [{"name": "tests", "writes": false, "cap": 1}]},
	{"roles": [{"name": "builder", "writes": true, "cap": 1}]},
	{"roles": [{"name": "reviewer", "writes": false, "cap": 1}]}
]}}`

func asksForChanges(t *testing.T, id int64, reviewer, body string) store.ReviewAction {
	t.Helper()
	action, err := testStore.RecordChangesRequested(context.Background(), store.ChangesRequested{
		WorkItemID: id, Provider: "gitlab", Repo: "o/r", PR: 1, Reviewer: reviewer, Body: body,
	})
	if err != nil {
		t.Fatalf("RecordChangesRequested: %v", err)
	}
	return action
}

func approvesPullRequest(t *testing.T, id int64, reviewer string) {
	t.Helper()
	owned, err := testStore.RecordPullRequestFacts(context.Background(), store.PullRequestFacts{
		Forge: "webgrip", Repo: "o/r", Number: 1, WorkItemID: id,
		Review: &store.PullRequestReview{Reviewer: reviewer, State: "approved"},
	})
	if err != nil || !owned {
		t.Fatalf("approval by %s not recorded: owned=%v err=%v", reviewer, owned, err)
	}
}

func deliveredItem(t *testing.T) (*Engine, *fakeTracker, int64) {
	t.Helper()
	e, tracker, id := ciEngine(t, 2, &fakeForge{})
	writeAndApprove(t, e, id, work.OutcomePROpened)
	if got := itemState(t, id); got != string(work.StateAwaitingReview) {
		t.Fatalf("item state = %q, want it awaiting review", got)
	}
	plans, err := plan.Parse(readerFirstPlan)
	if err != nil {
		t.Fatal(err)
	}
	e.Plans = plans
	return e, tracker, id
}

func reopened(t *testing.T, e *Engine, id int64) {
	t.Helper()
	ctx := context.Background()
	item, err := testStore.WorkItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureShift(ctx, id, item); err != nil {
		t.Fatal(err)
	}
}

func TestAnApprovalAfterARequestForChangesKeepsAgentsOffThePullRequest(t *testing.T) {
	e, tracker, id := deliveredItem(t)
	if got := asksForChanges(t, id, "dana", ""); got != store.ReviewRequeued {
		t.Fatalf("action = %q, want %q", got, store.ReviewRequeued)
	}
	reopened(t, e, id)
	approvesPullRequest(t, id, "dana")

	runRound(t, e, id, "tests", work.OutcomeNoChangeNeeded, "")

	if n, _ := testStore.PendingRuns(context.Background(), "bronze", "builder"); n != 0 {
		t.Fatal("an agent starts to change code that its reviewer approved")
	}
	if got := itemState(t, id); got != string(work.StateAwaitingReview) {
		t.Errorf("item state = %q, want it back in review", got)
	}
	if got := closeReason(t, id); got != reasonRequestWithdrawn {
		t.Errorf("close reason = %q, want %q", got, reasonRequestWithdrawn)
	}
	told := lastTrackerComment(t, tracker)
	for _, want := range []string{"dana asked for changes and then approved the pull request", "https://forgejo/o/r/pulls/1", "Please review and merge"} {
		if !strings.Contains(told, want) {
			t.Errorf("the task reads %q, want %q in it", told, want)
		}
	}
}

func TestAnApprovalLeavesOtherReasonsToWorkAlone(t *testing.T) {
	ctx := context.Background()
	for name, afterRequest := range map[string]func(t *testing.T, id int64){
		"someone else approved": func(t *testing.T, id int64) { approvesPullRequest(t, id, "sam") },
		"the same person asked again": func(t *testing.T, id int64) {
			approvesPullRequest(t, id, "dana")
			asksForChanges(t, id, "dana", "no, rename it after all")
		},
		"another person still asks": func(t *testing.T, id int64) {
			asksForChanges(t, id, "sam", "rename the flag")
			approvesPullRequest(t, id, "dana")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, id := deliveredItem(t)
			asksForChanges(t, id, "dana", "say the unit")
			reopened(t, e, id)
			afterRequest(t, id)

			runRound(t, e, id, "tests", work.OutcomeNoChangeNeeded, "")

			if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 1 {
				t.Errorf("pending builders = %d, want the rework", n)
			}
		})
	}
}

func TestATaskAssignedAgainRunsWhateverItsReviewerApproved(t *testing.T) {
	ctx := context.Background()
	e, _, id := deliveredItem(t)
	asksForChanges(t, id, "dana", "say the unit")
	approvesPullRequest(t, id, "dana")
	item, err := testStore.WorkItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET state = 'needs_human' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := testStore.IngestAssigned(ctx, item); err != nil {
		t.Fatal(err)
	}
	reopened(t, e, id)

	runRound(t, e, id, "tests", work.OutcomeNoChangeNeeded, "")

	if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 1 {
		t.Errorf("pending builders = %d, want the new attempt", n)
	}
}

func TestAWithdrawnRequestIsNotBriefedNextToOneThatStands(t *testing.T) {
	ctx := context.Background()
	e, _, id := deliveredItem(t)
	asksForChanges(t, id, "dana", "say the unit")
	asksForChanges(t, id, "sam", "rename the flag")
	reopened(t, e, id)
	approvesPullRequest(t, id, "dana")
	runRound(t, e, id, "tests", work.OutcomeNoChangeNeeded, "")

	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := testStore.ShiftReviews(ctx, run.ShiftID, run.Round)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].Reviewer != "sam" {
		t.Errorf("the writer is briefed with %+v, want sam's request alone", notes)
	}
}

func TestARequestWithdrawnWhileAgentsWorkOpensNoFixRound(t *testing.T) {
	e, _, id := ciEngine(t, 2, &fakeForge{})
	runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
	asksForChanges(t, id, "dana", "say the unit")
	approvesPullRequest(t, id, "dana")

	runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)

	if got := itemState(t, id); got != string(work.StateAwaitingReview) {
		t.Errorf("item state = %q, want it awaiting review", got)
	}
}
