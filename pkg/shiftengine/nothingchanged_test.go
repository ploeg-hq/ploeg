package shiftengine

import (
	"context"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func openRuns(t *testing.T, id int64) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM agent_runs WHERE work_item_id = $1 AND state <> 'finished'`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAWriterThatChangedNothingEndsTheShiftWithItsReason(t *testing.T) {
	e := newEngine(reviewPlan())
	id := startLoopShift(t, e, "9101")
	tracker := &fakeTracker{}
	e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}

	runRound(t, e, id, "builder", work.OutcomeNoChangeNeeded, "")

	if n := openRuns(t, id); n != 0 {
		t.Errorf("%d Run(s) opened to review a branch nobody wrote", n)
	}
	if _, closed, reason := shiftRowForItem(t, id); !closed || reason != reasonNothingChanged {
		t.Errorf("shift closed=%v reason=%q, want %q", closed, reason, reasonNothingChanged)
	}
	if got := itemState(t, id); got != "needs_human" {
		t.Errorf("item state = %q, want needs_human", got)
	}
	if len(tracker.comments) != 1 || !strings.Contains(tracker.comments[0], "The builder says:\n\n> builder done") {
		t.Errorf("the task does not say why nothing changed: %q", tracker.comments)
	}
}

func TestAnAnswerWithoutAChangeReachesTheTaskWhole(t *testing.T) {
	answer := "We store four things about a visitor.\n\n- the session cookie\n- `theme`\n\n" + strings.Repeat("The cart is kept for a day. ", 60) + "\n\nNothing leaves our own servers."
	body := trackerMessage(trackerNotice{settled: work.StateNeedsHuman, runs: 2, rounds: 2,
		answer: answeringRun(reasonNothingChanged, []store.RunReport{
			{Round: 1, Role: "tests", Summary: "the tests pass"},
			{Round: 2, Role: "builder", Writes: true, Summary: answer},
		})})
	for _, want := range []string{"finished this item without a change", "The builder says:", "> - the session cookie\n> - `theme`", "> Nothing leaves our own servers.",
		"say in a comment what is missing, take Ploeg's account off the task and assign it again", "2 agent run(s) across 2 round(s)"} {
		if !strings.Contains(body, want) {
			t.Errorf("the comment misses %q:\n%s", want, body)
		}
	}
	for _, unwanted := range []string{"stopped working", "the tests pass", "…"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("the comment has %q:\n%s", unwanted, body)
		}
	}
	if got := answeringRun("review_approved", []store.RunReport{{Role: "builder", Writes: true, Summary: answer}}); got != nil {
		t.Errorf("a Shift that ended another way is told as an answer: %+v", got)
	}
}

func TestAWriterThatChangedNothingIsReviewedOnlyWhenThereIsSomethingToRead(t *testing.T) {
	t.Run("an earlier Shift delivered", func(t *testing.T) {
		e := newEngine(reviewPlan())
		id := startLoopShift(t, e, "9102")
		runRound(t, e, id, "builder", work.OutcomePROpened, "")
		runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)
		again := work.WorkItem{Provider: "vikunja", ExternalID: "9102", Team: "bronze", Title: "t"}
		if _, _, err := testStore.IngestAssigned(context.Background(), again); err != nil {
			t.Fatal(err)
		}
		if err := e.EnsureShift(context.Background(), id, again); err != nil {
			t.Fatal(err)
		}
		runRound(t, e, id, "builder", work.OutcomeNoChangeNeeded, "")
		if n := openRuns(t, id); n != 1 {
			t.Errorf("open Runs = %d, want the reviewer of the pull request that exists", n)
		}
	})
	t.Run("the earlier Shift's pull request was merged", func(t *testing.T) {
		ctx := context.Background()
		e := newEngine(reviewPlan())
		id := startLoopShift(t, e, "9104")
		runRound(t, e, id, "builder", work.OutcomePROpened, "")
		runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)
		if _, err := testStore.RecordPullRequestFacts(ctx, store.PullRequestFacts{Forge: "forgejo", Repo: "webgrip/ploeg", Number: 7,
			WorkItemID: id, State: "merged"}); err != nil {
			t.Fatal(err)
		}
		again := work.WorkItem{Provider: "vikunja", ExternalID: "9104", Team: "bronze", Title: "t"}
		if _, _, err := testStore.IngestAssigned(ctx, again); err != nil {
			t.Fatal(err)
		}
		if err := e.EnsureShift(ctx, id, again); err != nil {
			t.Fatal(err)
		}
		runRound(t, e, id, "builder", work.OutcomeNoChangeNeeded, "")
		if _, closed, reason := shiftRowForItem(t, id); !closed || reason != reasonNothingChanged {
			t.Errorf("shift closed=%v reason=%q, want %q: the merged pull request is not up for review", closed, reason, reasonNothingChanged)
		}
	})
	t.Run("another writer follows", func(t *testing.T) {
		plans, err := plan.Parse(`{"bronze": {"pool": 10, "rounds": [
			{"roles": [{"name": "builder", "writes": true, "cap": 3}]},
			{"roles": [{"name": "docs", "writes": true, "cap": 1}]}
		]}}`)
		if err != nil {
			t.Fatal(err)
		}
		e := newEngine(plans)
		id := startLoopShift(t, e, "9103")
		runRound(t, e, id, "builder", work.OutcomeNoChangeNeeded, "")
		if n := openRuns(t, id); n != 1 {
			t.Errorf("open Runs = %d, want the second writer", n)
		}
	})
}
