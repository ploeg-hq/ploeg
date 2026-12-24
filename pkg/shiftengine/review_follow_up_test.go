package shiftengine

import (
	"context"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func handedToReviewWithARedCheck(t *testing.T) (*ReviewWatch, *fakeTracker, int64) {
	t.Helper()
	forge := newCIForge()
	e, _, id := ciEngine(t, 2, forge)
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
	writeAndApprove(t, e, id, work.OutcomePROpened)
	if got := itemState(t, id); got != "awaiting_review" {
		t.Fatalf("setup: item state = %q, want awaiting_review", got)
	}
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure, UpdatedAt: time.Now()})
	tracker := &fakeTracker{}
	return ciParkedWatch(forge, tracker), tracker, id
}

func shiftBranch(t *testing.T, id int64) string {
	t.Helper()
	var branch string
	if err := testPool.QueryRow(context.Background(),
		`SELECT branch FROM shifts WHERE work_item_id = $1 ORDER BY id DESC LIMIT 1`, id).Scan(&branch); err != nil {
		t.Fatal(err)
	}
	return branch
}

func queueRebase(t *testing.T, id int64, branch string) int64 {
	t.Helper()
	followUp, _, result, err := testStore.CreateRepairFollowUp(context.Background(), store.RepairRequest{
		SourceWorkItemID: id, Provider: "webgrip", Repo: "o/r", Branch: branch, PR: 1,
		Kind: store.RepairConflict, Base: "main",
	})
	if err != nil || result != store.FollowUpCreated {
		t.Fatalf("setup: follow-up = %v, %v; want it created", result, err)
	}
	return followUp
}

func TestARedCheckWaitsForTheFollowUpThatIsWorkingOnTheBranch(t *testing.T) {
	ctx := context.Background()
	for _, state := range []work.State{work.StateQueued, work.StateActive} {
		t.Run(string(state), func(t *testing.T) {
			w, tracker, id := handedToReviewWithARedCheck(t)
			setItemState(t, queueRebase(t, id, shiftBranch(t, id)), state)

			w.Reconcile(ctx)

			if got := itemState(t, id); got != "awaiting_review" {
				t.Errorf("item state = %q while its follow-up is %s, want awaiting_review", got, state)
			}
			if len(tracker.comments) != 0 {
				t.Errorf("the tracker was told %q while the follow-up is %s, want nothing", tracker.comments, state)
			}
		})
	}
}

func TestARedCheckNeedsAPersonOnceNoFollowUpWorksOnTheBranch(t *testing.T) {
	ctx := context.Background()
	for name, arrange := range map[string]func(t *testing.T, id int64){
		"no follow-up": func(*testing.T, int64) {},
		"the follow-up ended needing a person": func(t *testing.T, id int64) {
			setItemState(t, queueRebase(t, id, shiftBranch(t, id)), work.StateNeedsHuman)
		},
		"the follow-up works on another branch": func(t *testing.T, id int64) {
			queueRebase(t, id, "ploeg/another")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, tracker, id := handedToReviewWithARedCheck(t)
			arrange(t, id)

			w.Reconcile(ctx)

			if got := itemState(t, id); got != "needs_human" {
				t.Errorf("item state = %q, want needs_human", got)
			}
			if len(tracker.comments) != 1 {
				t.Errorf("tracker comments = %q, want one", tracker.comments)
			}
		})
	}
}

func setItemState(t *testing.T, id int64, state work.State) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(), `UPDATE work_items SET state = $2 WHERE id = $1`, id, string(state)); err != nil {
		t.Fatal(err)
	}
}
