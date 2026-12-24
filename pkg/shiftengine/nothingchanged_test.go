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
	if len(tracker.comments) != 1 || !strings.Contains(tracker.comments[0], "builder changed nothing in round 1") || !strings.Contains(tracker.comments[0], "builder done") {
		t.Errorf("the task does not say why nothing changed: %q", tracker.comments)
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
