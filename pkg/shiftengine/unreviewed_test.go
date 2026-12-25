package shiftengine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	reviewedHead = "3333333333333333333333333333333333333333"
	pushedAfter  = "4444444444444444444444444444444444444444"
)

type sameChangeForge struct {
	*fakeForge
	same bool
}

func (f sameChangeForge) SameChange(context.Context, string, int, string, []string) (bool, error) {
	return f.same, nil
}

func approveAt(t *testing.T, e *Engine, id int64, read, head string) {
	t.Helper()
	ctx := context.Background()
	run, err := testStore.ClaimRole(ctx, "bronze", "reviewer", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	report := store.Report(work.OutcomeNoChangeNeeded, "looks right", "", []string{"https://forgejo/o/r/pulls/1"}, nil, nil).
		WithVerdict(harness.VerdictApprove).WithFindings("- looks right").
		WithDelivery(&harness.Delivery{Forge: "webgrip", Repository: "o/r", Branch: "agent/vik-2209", Observed: harness.DeliveryNone,
			Number: 1, URL: "https://forgejo/o/r/pulls/1", Head: head, HeadBefore: read})
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, report); err != nil {
		t.Fatal(err)
	}
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestTheTaskSaysWhichCommitsTheReviewerDidNotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		headAtEnd, headNow string
		onlyRebased        bool
		forgeErr           error
		warns              bool
	}{
		"nobody pushed":                             {headAtEnd: reviewedHead, headNow: reviewedHead},
		"a push while the reviewer read":            {headAtEnd: pushedAfter, headNow: pushedAfter, warns: true},
		"a push after the review":                   {headAtEnd: reviewedHead, headNow: pushedAfter, warns: true},
		"a push that only rebased the work":         {headAtEnd: reviewedHead, headNow: pushedAfter, onlyRebased: true},
		"a push, on a forge that does not name now": {headAtEnd: pushedAfter, warns: true},
	} {
		t.Run(name, func(t *testing.T) {
			forge := sameChangeForge{&fakeForge{prFacts: map[int]provider.PullRequestFacts{1: {HeadSHA: tc.headNow}}}, tc.onlyRebased}
			e, tracker, id := ciEngine(t, 2, forge)
			runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))

			approveAt(t, e, id, reviewedHead, tc.headAtEnd)

			if got := itemState(t, id); got != string(work.StateAwaitingReview) {
				t.Fatalf("item state = %q, want awaiting_review", got)
			}
			told := lastTrackerComment(t, tracker)
			if got := strings.Contains(told, "Not reviewed by an agent"); got != tc.warns {
				t.Errorf("the task warns = %v, want %v:\n%s", got, tc.warns, told)
			}
			if tc.warns && (!strings.Contains(told, "333333333333") || !strings.Contains(told, "444444444444")) {
				t.Errorf("the task names neither commit:\n%s", told)
			}
			if len(forge.commentsContaining("which read commit 333333333333")) != 1 {
				t.Errorf("the review on the pull request does not say what it read: %+v", forge.comments)
			}
		})
	}
}

func TestAForgeThatDoesNotAnswerStillNamesTheHeadTheReviewEndedOn(t *testing.T) {
	forge := &fakeForge{}
	e, _, id := ciEngine(t, 2, forge)
	forge.err = errors.New("the forge is down")
	si, err := testStore.LiveShiftForItem(context.Background(), id)
	if err != nil || si == nil {
		t.Fatalf("no live shift: %v", err)
	}
	review := store.RunReport{Role: "reviewer", Round: 2, Outcome: string(work.OutcomeNoChangeNeeded),
		Links:    []string{"https://forgejo/o/r/pulls/1"},
		Delivery: &harness.Delivery{Repository: "o/r", Number: 1, URL: "https://forgejo/o/r/pulls/1", Head: pushedAfter, HeadBefore: reviewedHead}}

	var n trackerNotice
	e.describeHandover(context.Background(), *si, []store.RunReport{review}, &n)

	if n.readCommit != reviewedHead || n.newerCommit != pushedAfter || n.draft {
		t.Errorf("handover = %+v, want what the worker saw", n)
	}
}

func TestTheTaskSaysThatADraftCannotBeMergedYet(t *testing.T) {
	yes, no := true, false
	for name, tc := range map[string]struct {
		draft *bool
		says  bool
	}{"a draft": {&yes, true}, "ready": {&no, false}, "a forge that does not say": {nil, false}} {
		t.Run(name, func(t *testing.T) {
			forge := &fakeForge{prFacts: map[int]provider.PullRequestFacts{1: {HeadSHA: reviewedHead, Draft: tc.draft}}}
			e, tracker, id := ciEngine(t, 2, forge)

			writeAndApprove(t, e, id, work.OutcomePROpened)

			if told := lastTrackerComment(t, tracker); strings.Contains(told, "It is a draft") != tc.says {
				t.Errorf("the task mentions a draft = %v, want %v:\n%s", !tc.says, tc.says, told)
			}
		})
	}
}
