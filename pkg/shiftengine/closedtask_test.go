package shiftengine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type closableTracker struct {
	*fakeTracker
	closed, deleted bool
}

func (t *closableTracker) FetchItem(context.Context, string) (work.WorkItem, error) {
	if t.deleted {
		return work.WorkItem{}, provider.NotFound(errors.New("task not found, deleted"))
	}
	return work.WorkItem{Closed: t.closed}, nil
}

func TestATaskClosedWhileAgentsWork(t *testing.T) {
	for name, tc := range map[string]struct {
		closedNow, closedDuringShift bool
		wantState                    work.State
		wantReview                   bool
	}{
		"stops after the Run that was working":      {closedNow: true, closedDuringShift: true, wantState: work.StateWithdrawn},
		"goes on when the person opened it again":   {closedDuringShift: true, wantState: work.StateActive, wantReview: true},
		"goes on when it was handed over like that": {closedNow: true, wantState: work.StateActive, wantReview: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			resetTables(t)
			e, comments := trackedEngine(reviewPlan())
			tracker := &closableTracker{fakeTracker: comments}
			e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
			itemID, shiftID := openShift(t, e, "987")
			writer := claim(t, "builder")
			tracker.closed = tc.closedNow
			if tc.closedDuringShift {
				if err := testStore.NoteTaskClosed(ctx, itemID, "webhook:vikunja"); err != nil {
					t.Fatal(err)
				}
			}
			report(t, writer, work.OutcomePROpened, "", prLink)
			evaluate(t, e, itemID)

			if got := itemState(t, itemID); got != string(tc.wantState) {
				t.Fatalf("item state = %q, want %q", got, tc.wantState)
			}
			if reviews := pendingRuns(t, shiftID, "reviewer"); (reviews > 0) != tc.wantReview {
				t.Fatalf("%d reviews wait to be paid for, want one = %v", reviews, tc.wantReview)
			}
			if tc.wantReview {
				return
			}
			if !slices.Equal(comments.statuses, []work.State{work.StateActive}) {
				t.Errorf("the task was moved to %v; want no move after the person closed it", comments.statuses)
			}
			if len(comments.comments) != 1 || !strings.HasPrefix(comments.comments[0], "You closed this task") || !strings.Contains(comments.comments[0], prLink) {
				t.Errorf("the person reads %q", comments.comments)
			}
		})
	}
}

func TestATaskClosedDuringTheLastRunIsNotReopened(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e, comments := trackedEngine(reviewPlan())
	tracker := &closableTracker{fakeTracker: comments}
	e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
	itemID, _ := openShift(t, e, "988")
	writerOpensThePullRequest(t, e, itemID)
	reviewer := claim(t, "reviewer")
	tracker.closed = true
	if err := testStore.NoteTaskClosed(ctx, itemID, "webhook:vikunja"); err != nil {
		t.Fatal(err)
	}
	report(t, reviewer, work.OutcomeNoChangeNeeded, "approve")
	evaluate(t, e, itemID)

	if got := itemState(t, itemID); got != string(work.StateWithdrawn) || !slices.Equal(comments.statuses, []work.State{work.StateActive}) {
		t.Fatalf("item state = %q, statuses written = %v; want the task left closed", got, comments.statuses)
	}
}

func TestADeletedTaskEndsTheWorkWithoutAComment(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e, comments := trackedEngine(reviewPlan())
	tracker := &closableTracker{fakeTracker: comments}
	e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
	itemID, shiftID := openShift(t, e, "989")
	writer := claim(t, "builder")
	said := len(comments.comments)
	tracker.deleted = true
	if err := testStore.NoteTaskClosed(ctx, itemID, "webhook:vikunja"); err != nil {
		t.Fatal(err)
	}
	report(t, writer, work.OutcomePROpened, "", prLink)
	evaluate(t, e, itemID)

	if got := itemState(t, itemID); got != string(work.StateWithdrawn) || pendingRuns(t, shiftID, "reviewer") != 0 {
		t.Fatalf("item state = %q with %d reviews waiting; want it withdrawn", got, pendingRuns(t, shiftID, "reviewer"))
	}
	if len(comments.comments) != said || !slices.Equal(comments.statuses, []work.State{work.StateActive}) {
		t.Fatalf("the deleted task was written to: %q, statuses %v", comments.comments[said:], comments.statuses)
	}
}
