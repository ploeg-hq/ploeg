package shiftengine

import (
	"context"
	"fmt"
	"slices"
	"strings"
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

func TestTheItemStaysInReviewWhenAFollowUpAppearsAfterItWasRead(t *testing.T) {
	_, _, id := handedToReviewWithARedCheck(t)
	queueRebase(t, id, shiftBranch(t, id))

	moved, err := testStore.LeaveReviewForCI(context.Background(), id, reasonCINotPassed, "red")

	if err != nil || moved {
		t.Fatalf("left review = %v, %v; want it to wait for the follow-up", moved, err)
	}
	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q, want awaiting_review", got)
	}
}

func deliverAt(t *testing.T, id int64, head string) {
	t.Helper()
	if head == "" {
		return
	}
	if _, err := testPool.Exec(context.Background(), `UPDATE agent_runs
		SET delivery = jsonb_build_object('url', 'https://forgejo/o/r/pulls/1', 'number', 1, 'head', $2::text)
		WHERE work_item_id = $1 AND writes`, id, head); err != nil {
		t.Fatal(err)
	}
}

type rebaseTeller struct {
	*ciForge
	rebased bool
}

func (f rebaseTeller) SameChange(context.Context, string, int, string, []string) (bool, error) {
	return f.rebased, nil
}

func TestARedCheckNamesWhosePushItIs(t *testing.T) {
	const earlier = "2222222222222222222222222222222222222222"
	for name, tc := range map[string]struct {
		delivered string
		rebased   bool
		said      string
	}{
		"the agent's":                    {ciHead, false, "a person is asked to take over"},
		"a person's":                     {earlier, false, "failed on a commit a person pushed after the pull request was handed to review"},
		"the agent's, rebased by person": {earlier, true, "a person is asked to take over"},
		"not recorded":                   {"", false, "a person is asked to take over"},
	} {
		t.Run(name, func(t *testing.T) {
			w, tracker, id := handedToReviewWithARedCheck(t)
			deliverAt(t, id, tc.delivered)
			for name, forge := range w.Forges {
				w.Forges[name] = rebaseTeller{forge.(*ciForge), tc.rebased}
			}

			w.Reconcile(context.Background())

			if got := lastTrackerComment(t, tracker); !strings.Contains(got, tc.said) {
				t.Errorf("the tracker was told %q, want %q", got, tc.said)
			}
		})
	}
}

func TestAFollowUpThatStopsTellsTheTaskItCameFrom(t *testing.T) {
	ctx := context.Background()
	forge := newCIForge()
	e, tracker, id := ciEngine(t, 2, forge)
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
	writeAndApprove(t, e, id, work.OutcomePROpened)
	followUp := queueRebase(t, id, shiftBranch(t, id))
	item, err := testStore.WorkItem(ctx, followUp)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureShift(ctx, followUp, item); err != nil {
		t.Fatal(err)
	}

	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken,
		store.Report(work.OutcomeStuck, "blocked", "CHANGELOG.md conflicts", nil, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if err := e.EvaluateItem(ctx, followUp); err != nil {
		t.Fatal(err)
	}

	if got := itemState(t, followUp); got != "needs_human" {
		t.Fatalf("setup: follow-up state = %q, want needs_human", got)
	}
	got := lastTrackerComment(t, tracker)
	for _, want := range []string{"pull request 1 of this item", "not ready to merge", "Rebase onto main: t", "CHANGELOG.md conflicts", "take Ploeg's account off the task and assign it again"} {
		if !strings.Contains(got, want) {
			t.Errorf("the task was told %q, want it to say %q", got, want)
		}
	}
}

type rebasedForge struct {
	*ciForge
	mergeable *bool
}

func (f *rebasedForge) PullRequestMergeability(ctx context.Context, repo string, pr int) (provider.PullRequestMergeability, error) {
	facts, err := f.PullRequestFacts(ctx, repo, pr)
	return provider.PullRequestMergeability{Facts: facts, Mergeable: f.mergeable, BaseBranch: "main"}, err
}

func TestAFollowUpWithNothingLeftToRepairEndsWithoutAPerson(t *testing.T) {
	yes, no := true, false
	for name, tc := range map[string]struct {
		mergeable *bool
		check     provider.CommitState
		state     string
	}{
		"the conflict is gone":           {&yes, provider.CommitSuccess, "done"},
		"the conflict is still there":    {&no, provider.CommitSuccess, "needs_human"},
		"the forge has not computed it":  {nil, provider.CommitSuccess, "needs_human"},
		"the checks fail on this commit": {&yes, provider.CommitFailure, "needs_human"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			forge := newCIForge()
			e, tracker, id := ciEngine(t, 2, forge)
			forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
			writeAndApprove(t, e, id, work.OutcomePROpened)
			e.Forges["webgrip"] = &rebasedForge{ciForge: forge, mergeable: tc.mergeable}
			forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: tc.check, UpdatedAt: time.Now()})
			followUp := queueRebase(t, id, shiftBranch(t, id))
			item, err := testStore.WorkItem(ctx, followUp)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.EnsureShift(ctx, followUp, item); err != nil {
				t.Fatal(err)
			}
			told := len(tracker.comments)

			runRound(t, e, followUp, "builder", work.OutcomeNoChangeNeeded, "")

			if got := itemState(t, followUp); got != tc.state {
				t.Fatalf("follow-up state = %q, want %q", got, tc.state)
			}
			if tc.state == "done" {
				if len(tracker.comments) != told {
					t.Errorf("the task was told %q about work that needed nobody", lastTrackerComment(t, tracker))
				}
				return
			}
			if got := lastTrackerComment(t, tracker); !strings.Contains(got, "builder changed nothing in round 1 and reported: “builder done”") {
				t.Errorf("the task was told %q, want what the agent reported", got)
			}
		})
	}
}

func TestWorkAnAgentProposedDoesNotSpeakForTheTaskItCameFrom(t *testing.T) {
	ctx := context.Background()
	forge := newCIForge()
	e, tracker, id := ciEngine(t, 2, forge)
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
	writeAndApprove(t, e, id, work.OutcomePROpened)
	told := len(tracker.comments)
	proposed := queueRebase(t, id, shiftBranch(t, id))
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET source_pr = 0, source_branch = '' WHERE id = $1`, proposed); err != nil {
		t.Fatal(err)
	}

	e.notifyTracker(ctx, store.ShiftInfo{WorkItemID: proposed}, work.StateNeedsHuman, "stuck", "it needs a key", nil, nil)

	if len(tracker.comments) != told {
		t.Errorf("the task was told %q about a pull request it does not have", lastTrackerComment(t, tracker))
	}
}

type heardRequests struct{ calls []string }

func (h *heardRequests) HearRequestsForChanges(_ context.Context, forge, repo, branch string, pr int, head string) {
	h.calls = append(h.calls, fmt.Sprintf("%s %s %s #%d %s", forge, repo, branch, pr, head))
}

func TestReconcileAsksForRequestsForChangesOnWorkInReviewOnly(t *testing.T) {
	w, _, id := handedToReviewWithARedCheck(t)
	heard := &heardRequests{}
	w.Requests = heard

	w.Reconcile(context.Background())
	w.Reconcile(context.Background())

	want := []string{fmt.Sprintf("%s o/r %s #1 %s", w.Forges["webgrip"].Name(), shiftBranch(t, id), ciHead)}
	if !slices.Equal(heard.calls, want) {
		t.Errorf("asked for %q, want %q: once in review, and not again once a person has the work", heard.calls, want)
	}
}
