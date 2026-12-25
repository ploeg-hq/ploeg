package shiftengine

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func requestChanges(t *testing.T, id int64, body string) store.ReviewAction {
	t.Helper()
	action, err := testStore.RecordChangesRequested(context.Background(), store.ChangesRequested{
		WorkItemID: id, Provider: "forgejo", Repo: "webgrip/ploeg", PR: 1, Reviewer: "ryan", Body: body,
	})
	if err != nil {
		t.Fatalf("RecordChangesRequested: %v", err)
	}
	return action
}

func TestHumanReview_OnALiveShiftOpensAFixRoundEvenWhenTheReviewerApproves(t *testing.T) {
	ctx := context.Background()
	e := loopEngine(t, 10, 2)
	id := startLoopShift(t, e, "980")

	runRound(t, e, id, "builder", work.OutcomePROpened, "")
	if got := requestChanges(t, id, "rename the flag"); got != store.ReviewLiveShift {
		t.Fatalf("action = %q, want %q", got, store.ReviewLiveShift)
	}
	runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)

	if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 1 {
		t.Fatalf("a pending human review did not open a fix round (pending builders=%d)", n)
	}
	if n, _ := testStore.PendingReviews(ctx, id); n != 0 {
		t.Errorf("the fix round did not take the review (pending=%d)", n)
	}
	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := testStore.ShiftReviews(ctx, run.ShiftID, run.Round)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].Body != "rename the flag" || notes[0].Reviewer != "ryan" {
		t.Errorf("fix round briefing = %+v, want the human review", notes)
	}
}

func TestHumanReview_AnEvaluatorThatReadTheShiftBeforeTheFixRoundDoesNotCloseIt(t *testing.T) {
	ctx := context.Background()
	e := loopEngine(t, 10, 2)
	id := startLoopShift(t, e, "986")
	runRound(t, e, id, "builder", work.OutcomePROpened, "")
	requestChanges(t, id, "rename the flag")
	beforeTheFixRound, err := testStore.LiveShiftForItem(ctx, id)
	if err != nil || beforeTheFixRound == nil {
		t.Fatalf("no live shift: %v", err)
	}
	runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)

	err = e.close(ctx, *beforeTheFixRound, reasonApproved, "approved", false, nil)
	if err != nil {
		t.Fatal(err)
	}

	if si, err := testStore.LiveShiftForItem(ctx, id); err != nil || si == nil || si.Round != beforeTheFixRound.Round+1 {
		t.Fatalf("the shift with a fix round for the person was closed: %+v, %v", si, err)
	}
	if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 1 {
		t.Errorf("pending builders = %d, want the one that answers the person", n)
	}
}

func TestHumanReview_WhenTheShiftClosesAwaitingReviewItOpensANewShift(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e := &Engine{Store: testStore, Plans: plan.Plans{}, Uniform: true,
		Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))}
	id, item := ingest(t, "bronze", "981")
	if err := e.EnsureShift(ctx, id, item); err != nil {
		t.Fatal(err)
	}
	first, _ := testStore.LiveShiftForItem(ctx, id)

	run, err := testStore.ClaimRole(ctx, "bronze", "", time.Minute, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := requestChanges(t, id, "the retry loop is unbounded"); got != store.ReviewLiveShift {
		t.Fatalf("action = %q, want %q", got, store.ReviewLiveShift)
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken,
		store.Report(work.OutcomePROpened, "opened", "", []string{"https://forgejo/o/r/pulls/1"}, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}

	second, err := testStore.LiveShiftForItem(ctx, id)
	if err != nil || second == nil {
		t.Fatalf("no new shift after the review: %v", err)
	}
	if second.ID == first.ID {
		t.Fatal("the review reused the closed shift")
	}
	if got := itemState(t, id); got != string(work.StateActive) && got != string(work.StateQueued) {
		t.Errorf("item state = %q, want it queued for the new shift", got)
	}
	notes, err := testStore.ShiftReviews(ctx, second.ID, second.Round)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].Body != "the retry loop is unbounded" {
		t.Errorf("new shift briefing = %+v, want the human review", notes)
	}
}

func TestHumanReview_AShiftClosingAtTheReworkCapQueuesNothing(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e := &Engine{Store: testStore, Plans: plan.Plans{}, Uniform: true,
		ReworkCaps: func(string) int { return 1 },
		Log:        slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))}
	id, item := ingest(t, "bronze", "982")
	if err := e.EnsureShift(ctx, id, item); err != nil {
		t.Fatal(err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET review_requeues = 1 WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	run, err := testStore.ClaimRole(ctx, "bronze", "", time.Minute, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := requestChanges(t, id, "one more time"); got != store.ReviewLiveShift {
		t.Fatalf("action = %q, want %q", got, store.ReviewLiveShift)
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken,
		store.Report(work.OutcomePROpened, "opened", "", []string{"https://forgejo/o/r/pulls/1"}, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if si, _ := testStore.LiveShiftForItem(ctx, id); si != nil {
		t.Fatalf("a review past the rework cap opened shift %d", si.ID)
	}
	if got := itemState(t, id); got != string(work.StateAwaitingReview) {
		t.Errorf("item state = %q, want it left awaiting review", got)
	}
}

func reworkEngine(t *testing.T) *Engine {
	t.Helper()
	plans, err := plan.Parse(`{"bronze": {"pool": 10, "rounds": [
		{"roles": [{"name": "tests", "writes": false, "cap": 1}]},
		{"roles": [{"name": "builder", "writes": true, "cap": 1}]}
	]}}`)
	if err != nil {
		t.Fatal(err)
	}
	return newEngine(plans)
}

func briefedReviews(t *testing.T, id int64) []string {
	t.Helper()
	ctx := context.Background()
	si, err := testStore.LiveShiftForItem(ctx, id)
	if err != nil || si == nil {
		t.Fatalf("no live shift: %v", err)
	}
	notes, err := testStore.ShiftReviews(ctx, si.ID, si.Round)
	if err != nil {
		t.Fatal(err)
	}
	bodies := make([]string, 0, len(notes))
	for _, n := range notes {
		bodies = append(bodies, n.Body)
	}
	return bodies
}

func finishBuilder(t *testing.T, e *Engine, id int64, outcome work.Outcome) {
	t.Helper()
	ctx := context.Background()
	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	var stuckReason string
	if outcome == work.OutcomeStuck {
		stuckReason = "the rebase conflicts"
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken,
		store.Report(outcome, "builder done", stuckReason, []string{"https://forgejo/o/r/pulls/1"}, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func assignAgain(t *testing.T, e *Engine, id int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET state = 'queued', attempts = 0 WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	item, err := testStore.WorkItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureShift(ctx, id, item); err != nil {
		t.Fatal(err)
	}
}

func TestHumanReview_EveryRunOfTheReworkShiftIsBriefedOnIt(t *testing.T) {
	e := reworkEngine(t)
	id := startLoopShift(t, e, "983")
	runRound(t, e, id, "tests", work.OutcomeNoChangeNeeded, "")
	runRound(t, e, id, "builder", work.OutcomePROpened, "")
	if got := requestChanges(t, id, "rename the flag"); got != store.ReviewRequeued {
		t.Fatalf("setup: action = %q, want %q", got, store.ReviewRequeued)
	}
	assignAgain(t, e, id)

	for _, role := range []string{"tests", "builder"} {
		if got := briefedReviews(t, id); !slices.Equal(got, []string{"rename the flag"}) {
			t.Errorf("%s is briefed with reviews %q, want the request for changes", role, got)
		}
		runRound(t, e, id, role, work.OutcomeNoChangeNeeded, "")
	}
}

func TestHumanReview_StaysOpenUntilAWriterFinishedOnIt(t *testing.T) {
	for _, tt := range []struct {
		outcome work.Outcome
		want    []string
	}{
		{work.OutcomeStuck, []string{"rename the flag"}},
		{work.OutcomePRUpdated, []string{}},
		{work.OutcomeNoChangeNeeded, []string{}},
	} {
		t.Run(string(tt.outcome), func(t *testing.T) {
			e := reworkEngine(t)
			id := startLoopShift(t, e, "984")
			runRound(t, e, id, "tests", work.OutcomeNoChangeNeeded, "")
			runRound(t, e, id, "builder", work.OutcomePROpened, "")
			requestChanges(t, id, "rename the flag")
			assignAgain(t, e, id)
			runRound(t, e, id, "tests", work.OutcomeNoChangeNeeded, "")
			finishBuilder(t, e, id, tt.outcome)

			assignAgain(t, e, id)

			if got := briefedReviews(t, id); !slices.Equal(got, tt.want) {
				t.Errorf("after a writer ended %s the next Shift is briefed with reviews %q, want %q", tt.outcome, got, tt.want)
			}
		})
	}
}

func commentOnPullRequest(t *testing.T, id int64, body string) {
	t.Helper()
	if err := testStore.RecordReviewComment(context.Background(), store.ReviewComment{
		WorkItemID: id, Provider: "forgejo", Repo: "webgrip/ploeg", PR: 7, Author: "ryan", Body: body,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAPersonsComment_WaitsForTheNextWriterAndStartsNothing(t *testing.T) {
	e := reworkEngine(t)
	id := startLoopShift(t, e, "985")
	runRound(t, e, id, "tests", work.OutcomeNoChangeNeeded, "")
	runRound(t, e, id, "builder", work.OutcomePROpened, "")

	commentOnPullRequest(t, id, "count in whole cents")
	commentOnPullRequest(t, id, "count in whole cents")

	if again, err := testStore.RequeueForPendingReview(context.Background(), id, nil); err != nil || again {
		t.Fatalf("a comment queued the work again: %v, %v", again, err)
	}
	if n, err := testStore.PendingReviews(context.Background(), id); err != nil || n != 0 {
		t.Errorf("a comment counts as %d requests for changes, err %v", n, err)
	}

	assignAgain(t, e, id)
	if got := briefedReviews(t, id); !slices.Equal(got, []string{"count in whole cents"}) {
		t.Errorf("the next Shift is briefed with %q, want the comment once", got)
	}
	runRound(t, e, id, "tests", work.OutcomeNoChangeNeeded, "")
	if got := briefedReviews(t, id); !slices.Equal(got, []string{"count in whole cents"}) {
		t.Errorf("the writer is briefed with %q, want the comment", got)
	}
	finishBuilder(t, e, id, work.OutcomePRUpdated)

	assignAgain(t, e, id)
	if got := briefedReviews(t, id); len(got) != 0 {
		t.Errorf("a comment a writer finished on is briefed again: %q", got)
	}
}
