package shiftengine

import (
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func triedReviewer() work.RoleChoice {
	return work.RoleChoice{Role: "reviewer", Agent: work.ChosenAgent{Name: "Usual"},
		Trial: &work.RoleTrial{Ref: "tr-1", Tasks: 5, RoleChoice: work.RoleChoice{Role: "reviewer", Agent: work.ChosenAgent{Name: "New"}}}}
}

func TestTheVerdictOfATriedReviewerDoesNotCount(t *testing.T) {
	failed := ending{outcome: work.OutcomeFailed, summary: "the pod is gone"}
	for name, end := range map[string]ending{"it sends the work back": rejected, "it is stuck": stuckBecause("I cannot read the diff."), "it fails": failed} {
		e, tracker, id := handOverFixture(t, triedReviewer())
		endRun(t, e, id, "builder", delivered, true)
		usual := endRun(t, e, id, "reviewer", approved, true)
		tried := endRun(t, e, id, "reviewer", end, true)
		if usual.Choice.Agent.Name != "Usual" || tried.Choice.Agent.Name != "New" {
			t.Fatalf("%s: the reviewers are %q and %q", name, usual.Choice.Agent.Name, tried.Choice.Agent.Name)
		}
		if got := itemState(t, id); got != string(work.StateActive) {
			t.Fatalf("%s: item state = %q while a reviewer still reads", name, got)
		}
		endRun(t, e, id, "security", approved, true)
		if round, closed, _ := shiftRowForItem(t, id); !closed || round != 2 || itemState(t, id) != string(work.StateAwaitingReview) {
			t.Errorf("%s: round %d, closed %v, item %q; want the work ready for a person", name, round, closed, itemState(t, id))
		}
		if all := strings.Join(tracker.comments, "\n"); strings.Contains(all, "total is wrong") || strings.Contains(all, "cannot read the diff") {
			t.Errorf("%s: the task hears of it:\n%s", name, all)
		}
	}
}

func TestAReviewerThatFailedRunsAgainWhateverTheTriedOneSaid(t *testing.T) {
	e, _, id := handOverFixture(t, triedReviewer())
	endRun(t, e, id, "builder", delivered, true)
	endRun(t, e, id, "reviewer", ending{outcome: work.OutcomeFailed, summary: "the pod is gone"}, true)
	endRun(t, e, id, "reviewer", approved, true)
	endRun(t, e, id, "security", approved, true)
	again := endRun(t, e, id, "reviewer", rejected, true)
	if again.Round != 2 || again.Choice.Agent.Name != "Usual" {
		t.Fatalf("Round %d is read again by %q, want the reviewer that stands on the Role in Round 2", again.Round, again.Choice.Agent.Name)
	}
	if round, _, _ := shiftRowForItem(t, id); round != 3 {
		t.Errorf("round = %d, want a fix round for what the reviewer found", round)
	}
}

func TestATriedBuilderMakesItsOwnPullRequestForTheTask(t *testing.T) {
	builder := work.RoleChoice{Role: "builder", Agent: work.ChosenAgent{Name: "Usual"},
		Trial: &work.RoleTrial{Ref: "tr-1", Tasks: 5, RoleChoice: work.RoleChoice{Role: "builder", Agent: work.ChosenAgent{Name: "New"}}}}
	e, _, id := handOverFixture(t, builder)
	ctx := t.Context()
	versions, err := testStore.UnfinishedVersions(ctx, id)
	if err != nil || len(versions) != 1 {
		t.Fatalf("versions = %v (%v), want one for the trial", versions, err)
	}
	item, err := testStore.WorkItem(ctx, versions[0])
	if err != nil {
		t.Fatal(err)
	}
	usual := endRun(t, e, id, "builder", delivered, true)
	if err := e.EnsureShift(ctx, versions[0], item); err != nil {
		t.Fatal(err)
	}
	tried := endRun(t, e, versions[0], "builder", delivered, true)
	if usual.Choice.Agent.Name != "Usual" || tried.Choice.Agent.Name != "New" || usual.Branch == tried.Branch {
		t.Fatalf("%q builds on %s and %q on %s, want both agents on branches of their own", usual.Choice.Agent.Name, usual.Branch, tried.Choice.Agent.Name, tried.Branch)
	}
}
