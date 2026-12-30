package shiftengine

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func (f *fakeForge) setState(pr int, state provider.PullRequestState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.prStates == nil {
		f.prStates = map[int]provider.PullRequestState{}
	}
	f.prStates[pr] = state
}

func TestAPullRequestAPersonSettledDuringTheReviewIsNotOfferedAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		state       provider.PullRequestState
		verdict     string
		doneOnMerge bool
		wantState   work.State
		wantReason  string
		wantComment string
		wantStatus  []work.State
	}{
		"merged": {state: provider.PullRequestMerged, wantState: work.StateDone, wantReason: reasonPullRequestMerged,
			wantComment: "The pull request for this item was merged, and the last agent review of it still asks for changes.\n\n**The review says:** reviewer done\n**Pull request:** ",
			wantStatus:  []work.State{work.StateActive}},
		"merged, and the review approves": {state: provider.PullRequestMerged, verdict: harness.VerdictApprove, wantState: work.StateDone,
			wantReason: reasonPullRequestMerged, wantComment: "The pull request for this item was merged.\n\n**Pull request:** ", wantStatus: []work.State{work.StateActive}},
		"merged, on a board a merge finishes": {state: provider.PullRequestMerged, doneOnMerge: true, wantState: work.StateDone,
			wantReason: reasonPullRequestMerged, wantComment: "Ploeg marked the item done. If something is still missing, say so in a comment, take Ploeg's account off the task and assign it again.", wantStatus: []work.State{work.StateActive, work.StateDone}},
		"closed": {state: provider.PullRequestClosed, wantState: work.StateNeedsHuman, wantReason: store.CloseReasonPullRequestClosed,
			wantComment: "The pull request for this item was closed without merging.", wantStatus: []work.State{work.StateActive, work.StateNeedsHuman}},
	} {
		t.Run(name, func(t *testing.T) {
			forge := &fakeForge{}
			e, tracker, id := ciEngine(t, 2, forge)
			e.TrackerDoneOnMerge = tc.doneOnMerge
			runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
			forge.setState(1, tc.state)

			runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, cmp.Or(tc.verdict, harness.VerdictRequestChanges))

			if n, _ := testStore.PendingRuns(context.Background(), "bronze", "builder"); n != 0 {
				t.Fatal("the writer runs again and would open a second pull request")
			}
			if got := itemState(t, id); got != string(tc.wantState) {
				t.Errorf("item state = %q, want %q", got, tc.wantState)
			}
			if got := closeReason(t, id); got != tc.wantReason {
				t.Errorf("close reason = %q, want %q", got, tc.wantReason)
			}
			var recorded string
			if err := testPool.QueryRow(context.Background(), `SELECT state FROM pull_requests WHERE work_item_id = $1`, id).Scan(&recorded); err != nil || recorded != string(tc.state) {
				t.Errorf("the pull request is on record as %q (%v), want %q", recorded, err, tc.state)
			}
			if got := lastTrackerComment(t, tracker); !strings.Contains(got, tc.wantComment) {
				t.Errorf("the tracker reads %q, want %q", got, tc.wantComment)
			}
			if got := lastTrackerComment(t, tracker); strings.Contains(got, "needs_human") {
				t.Errorf("the tracker names one of Ploeg's own states to a person: %q", got)
			}
			if !slices.Equal(tracker.statuses, tc.wantStatus) {
				t.Errorf("the task was moved to %v, want %v", tracker.statuses, tc.wantStatus)
			}
		})
	}
}

func TestAnOpenPullRequestStillGetsItsFixRound(t *testing.T) {
	e, _, id := ciEngine(t, 2, &fakeForge{})
	runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
	runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictRequestChanges)

	if n, _ := testStore.PendingRuns(context.Background(), "bronze", "builder"); n != 1 {
		t.Fatalf("pending builders = %d, want the fix round", n)
	}
}

func TestAPullRequestSettledBeforeTheWritersTurnEndsTheShift(t *testing.T) {
	for name, tc := range map[string]struct {
		branch      string
		beforeShift bool
		stateNow    provider.PullRequestState
		wantGoesOn  bool
	}{
		"during the Shift":                {stateNow: provider.PullRequestClosed},
		"during the Shift, opened again":  {stateNow: provider.PullRequestOpen, wantGoesOn: true},
		"before the work was handed over": {beforeShift: true, stateNow: provider.PullRequestClosed, wantGoesOn: true},
		"another branch":                  {branch: "agent/vik-1", stateNow: provider.PullRequestClosed, wantGoesOn: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			forge := &fakeForge{}
			e, _, id := ciEngine(t, 2, forge)
			si, err := testStore.LiveShiftForItem(ctx, id)
			if err != nil || si == nil {
				t.Fatalf("no live shift: %v", err)
			}
			branch := tc.branch
			if branch == "" {
				branch = si.Branch
			}
			if err := testStore.AuditForgeEvent(ctx, "webgrip", store.ForgeEventAudit{
				Kind: string(provider.ForgePRClosed), Repo: "o/r", Branch: branch, PR: 7}); err != nil {
				t.Fatal(err)
			}
			if tc.beforeShift {
				if _, err := testPool.Exec(ctx, `UPDATE audit_log SET at = at - interval '1 hour' WHERE action = 'forge.pr_closed'`); err != nil {
					t.Fatal(err)
				}
			}
			forge.setState(7, tc.stateNow)

			closed, err := e.closeForSettledPullRequest(ctx, *si, nil)
			if err != nil {
				t.Fatal(err)
			}
			if closed == tc.wantGoesOn {
				t.Errorf("shift closed = %v, want %v", closed, !tc.wantGoesOn)
			}
		})
	}
}
