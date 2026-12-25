package shiftengine

import (
	"context"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// connectedTarget gives the Work Item a repository behind a runtime
// connection, and returns what moves that repository to another state.
func connectedTarget(t *testing.T, itemID int64) func(to, reason string) {
	t.Helper()
	ctx := context.Background()
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET target_forge = 'gitlab', target_owner = 'garden', target_repo = 'Storefront', target_base_branch = 'main' WHERE id = $1`, itemID); err != nil {
		t.Fatal(err)
	}
	audit := store.WorkTargetAudit{Actor: "test"}
	target, _, err := testStore.CreateWorkTarget(ctx, store.NewWorkTarget{Tenant: "default", Key: "garden", Connection: "gl", Forge: "gitlab",
		Repository: "garden/storefront", RepositoryID: "4", Branch: "main", Max: 10}, audit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = testPool.Exec(ctx, "DELETE FROM work_targets") })
	return func(to, reason string) {
		t.Helper()
		changed, err := testStore.SetWorkTargetState(ctx, target.ID, target, store.WorkTargetStateChange{State: to, InvalidReason: reason}, store.AuditWorkTargetInvalid, audit, nil)
		if err != nil || !changed {
			t.Fatalf("target to %s: changed %v, %v", to, changed, err)
		}
		target.State, target.InvalidReason = to, reason
	}
}

const sweepsInTwoDays = 48

func TestConnectionOutage_APlannedRoundWaitsAsLongAsItLasts(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	e := newEngine(bronzePlan(10))
	itemID, shiftID := runThroughReaders(t, e, "2710")
	turn := connectedTarget(t, itemID)

	turn(store.WorkTargetInvalid, store.WorkTargetConnectionUnusable)
	failOnTheForge(t, e, itemID, "builder")
	for range sweepsInTwoDays {
		letTimePass(t, time.Hour)
		e.EvaluateAll(ctx)
		if n := pendingRuns(t, shiftID, "builder"); n != 0 {
			t.Fatalf("pending builders = %d while the connection is broken, want none", n)
		}
	}
	if got := itemState(t, itemID); got != string(work.StateActive) {
		t.Fatalf("item state after two days = %q, want active: nobody has to start it again", got)
	}

	turn(store.WorkTargetActive, "")
	e.EvaluateAll(ctx)
	if n := pendingRuns(t, shiftID, "builder"); n != 1 {
		t.Fatalf("pending builders = %d once the connection was mended, want 1", n)
	}
}

func TestConnectionOutage_APlanlessItemWaitsAsLongAsItLasts(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	e := uniformEngine(t)
	id, _ := openUniform(t, e, "2711")
	turn := connectedTarget(t, id)
	shiftOpen := func() bool {
		t.Helper()
		si, err := testStore.LiveShiftForItem(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return si != nil
	}

	turn(store.WorkTargetInvalid, store.WorkTargetConnectionUnusable)
	failUniformRun(t, e, id, work.FailureInfraNode)
	for range sweepsInTwoDays {
		endBackoff(t, id)
		e.EvaluateAll(ctx)
		if shiftOpen() {
			t.Fatal("the sweep opened a Shift while the connection is broken")
		}
		if claimed, err := testStore.Claim(ctx, "silver", time.Minute); err == nil {
			t.Fatalf("a worker claimed %s while the connection is broken", claimed.Item.ID)
		}
	}
	if got := uniformRetryBudget(t, id); got.state != "queued" || got.infraFailures != 1 {
		t.Fatalf("after two days = %+v, want it queued with one failure", got)
	}

	turn(store.WorkTargetActive, "")
	e.EvaluateAll(ctx)
	if !shiftOpen() {
		t.Fatal("the sweep opened no Shift once the connection was mended")
	}
	failUniformRun(t, e, id, work.FailureInfraNode)
	e.EvaluateAll(ctx)
	if shiftOpen() {
		t.Fatal("a failure after the connection was mended no longer waits")
	}
}
