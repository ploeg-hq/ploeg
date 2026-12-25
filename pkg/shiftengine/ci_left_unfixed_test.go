package shiftengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const shopAPIDown = "The test job could not reach the shop API. Nothing in the change causes it."

func redOnceTheWorkWasApproved(t *testing.T) (*Engine, *ciForge, *fakeTracker, int64) {
	t.Helper()
	forge := newCIForge()
	e, tracker, id := ciEngine(t, 2, forge)
	forge.setCI(ciBase, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure})
	writeAndApprove(t, e, id, work.OutcomePROpened)
	return e, forge, tracker, id
}

func reportStuck(t *testing.T, e *Engine, id int64, role, reason string) {
	t.Helper()
	reportRun(t, e, id, role, work.OutcomeStuck, "cannot be done", reason)
}

func reportRun(t *testing.T, e *Engine, id int64, role string, outcome work.Outcome, summary, stuckReason string) {
	t.Helper()
	ctx := context.Background()
	run, err := testStore.ClaimRole(ctx, "bronze", role, time.Minute, 1)
	if err != nil {
		t.Fatalf("claim %s: %v", role, err)
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(outcome, summary, stuckReason, nil, nil, nil)); err != nil {
		t.Fatalf("report %s: %v", role, err)
	}
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatalf("evaluate after %s: %v", role, err)
	}
}

func TestCITheWriterCannotFixLeavesTheItemFollowingItsPullRequest(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		outcome              work.Outcome
		summary, stuckReason string
	}{
		"it reports stuck":            {outcome: work.OutcomeStuck, summary: "cannot be done", stuckReason: shopAPIDown},
		"it says no change is needed": {outcome: work.OutcomeNoChangeNeeded, summary: shopAPIDown},
	} {
		t.Run(name, func(t *testing.T) {
			e, forge, tracker, id := redOnceTheWorkWasApproved(t)

			reportRun(t, e, id, "builder", tc.outcome, tc.summary, tc.stuckReason)

			if got, reason := itemState(t, id), closeReason(t, id); got != "needs_human" || reason != reasonCINotPassed {
				t.Fatalf("item %s with close reason %q, want needs_human with %q", got, reason, reasonCINotPassed)
			}
			said := lastTrackerComment(t, tracker)
			for _, want := range []string{`"ci/test"`, "“" + strings.TrimSuffix(shopAPIDown, ".") + "”. When", "run CI on this head again"} {
				if !strings.Contains(said, want) {
					t.Errorf("the task does not say %q:\n%s", want, said)
				}
			}
			if strings.Contains(said, "partial work") {
				t.Errorf("the task calls approved work partial:\n%s", said)
			}

			forge.prStates = map[int]provider.PullRequestState{}
			forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess, UpdatedAt: time.Now()})
			ciParkedWatch(forge, tracker).Reconcile(ctx)

			if got := itemState(t, id); got != "awaiting_review" {
				t.Errorf("item state = %q after a person ran CI again and it passed, want awaiting_review", got)
			}
		})
	}
}

func TestCIThatPassesWhileTheWriterReadsItNeedsNoPerson(t *testing.T) {
	e, forge, _, id := redOnceTheWorkWasApproved(t)
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess, UpdatedAt: time.Now()})

	reportRun(t, e, id, "builder", work.OutcomeNoChangeNeeded, "CI passes now", "")
	runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)

	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q, want awaiting_review", got)
	}
}

func TestAStuckWriterOutsideACIFixRoundIsStuck(t *testing.T) {
	for name, stuckIn := range map[string]func(t *testing.T) int64{
		"the first writing Round": func(t *testing.T) int64 {
			e, _, id := ciEngine(t, 2, newCIForge())
			reportStuck(t, e, id, "builder", "the ticket contradicts itself")
			return id
		},
		"a reader after a CI fix round": func(t *testing.T) int64 {
			e, _, _, id := redOnceTheWorkWasApproved(t)
			runWriterRound(t, e, id, "bronze", "builder", work.OutcomePRUpdated, passedOn(realCommit))
			reportStuck(t, e, id, "reviewer", "the diff cannot be read")
			return id
		},
		"a fix round the reviewer asked for": func(t *testing.T) int64 {
			forge := newCIForge()
			e, _, id := ciEngine(t, 2, forge)
			forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure})
			runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
			runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictRequestChanges)
			reportStuck(t, e, id, "builder", "the reviewer asks for the opposite of the ticket")
			return id
		},
	} {
		t.Run(name, func(t *testing.T) {
			id := stuckIn(t)
			if got, reason := itemState(t, id), closeReason(t, id); got != "needs_human" || !strings.HasPrefix(reason, "run stuck") {
				t.Errorf("item %s with close reason %q, want needs_human because a Run was stuck", got, reason)
			}
		})
	}
}
