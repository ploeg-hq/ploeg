package store

import (
	"context"
	"errors"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func stoppedShift(t *testing.T, externalID, closeReason string) int64 {
	t.Helper()
	id := stoppedItem(t, externalID, "queued")
	shift, err := testStore.OpenShift(context.Background(), id, "bronze", "agent/vik-"+externalID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.CloseShift(context.Background(), shift, closeReason); err != nil {
		t.Fatal(err)
	}
	forceItemState(t, id, "needs_human", 1)
	return id
}

func awaitsAnswerTaken(t *testing.T, id int64) bool {
	t.Helper()
	detail, err := testStore.OperatorItem(context.Background(), id, nil)
	if err != nil {
		t.Fatal(err)
	}
	return detail.Item.AwaitsAnswerTaken
}

func TestAPersonTakesAnAnswerAndTheWorkIsDone(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	id := stoppedShift(t, "61", CloseReasonNothingChanged)
	if !awaitsAnswerTaken(t, id) {
		t.Fatal("an answer waits, and the Work Item does not say so")
	}

	taken, err := testStore.TakeAnswer(ctx, TakeAnswer{WorkItemID: id, By: "robin", AuditActor: "operator:workbench:robin"})

	if err != nil || taken.State != work.StateDone || taken.Replayed {
		t.Fatalf("TakeAnswer = %+v, %v", taken, err)
	}
	var person, before string
	if err := testStore.pool.QueryRow(ctx, `SELECT detail->>'person', detail->>'previous_state' FROM audit_log
		WHERE work_item_id = $1 AND action = 'work_item.done' AND detail->>'reason' = $2`, id, DoneAnswerTaken).Scan(&person, &before); err != nil || person != "robin" || before != "needs_human" {
		t.Errorf("audit = %q, %q, %v", person, before, err)
	}
	if awaitsAnswerTaken(t, id) {
		t.Error("the answer still waits after it was taken")
	}
	if again, err := testStore.TakeAnswer(ctx, TakeAnswer{WorkItemID: id, By: "sam"}); err != nil || !again.Replayed {
		t.Errorf("taking it twice = %+v, %v", again, err)
	}
}

func TestOnlyAnAnswerThatWaitsIsTaken(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	refused := func(name string, id int64, teams []string, want error) {
		t.Helper()
		if _, err := testStore.TakeAnswer(ctx, TakeAnswer{WorkItemID: id, Teams: teams, By: "robin"}); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	answered := stoppedShift(t, "61", CloseReasonNothingChanged)

	refused("another Team's work", answered, []string{"gold"}, ErrWorkItemNotFound)
	refused("work that stopped for another reason", stoppedShift(t, "62", "plan_exhausted"), nil, ErrNoAnswerToTake)
	refused("work that never ran", stoppedItem(t, "63", "queued"), nil, ErrNoAnswerToTake)
	merged := stoppedShift(t, "64", CloseReasonNothingChanged)
	forceItemState(t, merged, "done", 1)
	refused("work that is done another way", merged, nil, ErrNoAnswerToTake)

	if _, err := testStore.StartOwnWork(ctx, StartOwnWork{Consumer: "workbench", RequestID: "r1", Person: "robin", WorkItemID: answered}); err != nil {
		t.Fatal(err)
	}
	refused("work a person does themselves since", answered, nil, ErrNoAnswerToTake)
}

func TestClosingAnAnsweredTaskTakesTheAnswer(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	for reason, want := range map[string]work.State{CloseReasonNothingChanged: work.StateDone, "plan_exhausted": work.StateWithdrawn} {
		id := stoppedShift(t, "task-"+reason, reason)
		settled, err := testStore.SettleClosedInTracker(ctx, id, "webhook:vikunja")
		if err != nil || !settled.Withdrawn || settled.State != want {
			t.Errorf("closing a task that ended %s = %+v, %v; want %s", reason, settled, err, want)
		}
	}
}
