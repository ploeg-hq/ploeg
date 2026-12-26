package shiftengine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type unstartedCIForge struct {
	*ciForge
	paths    provider.ChangedPaths
	pathsErr error
}

func (f *unstartedCIForge) ChangedPaths(context.Context, string, int) (provider.ChangedPaths, error) {
	return f.paths, f.pathsErr
}

func neverStartedPipeline(at time.Time) provider.CommitCheck {
	return provider.CommitCheck{Context: "pipeline", State: provider.CommitFailure, Description: "GitLab could not create any job for it",
		NeverStarted: true, UpdatedAt: at}
}

func approvedWithUnstartedCI(t *testing.T, pathsErr error, changed ...string) (*Engine, *unstartedCIForge, *fakeTracker, int64) {
	t.Helper()
	forge := &unstartedCIForge{ciForge: newCIForge(), pathsErr: pathsErr}
	for _, path := range changed {
		forge.paths.Paths = append(forge.paths.Paths, provider.ChangedPath{Path: path, Status: provider.PathModified})
	}
	e, tracker, id := ciEngine(t, 2, forge)
	forge.setCI(ciBase, provider.CommitCheck{Context: "test", State: provider.CommitSuccess})
	forge.setCI(ciHead, neverStartedPipeline(time.Now().Add(-time.Minute)))
	writeAndApprove(t, e, id, work.OutcomePROpened)
	return e, forge, tracker, id
}

func TestCIThatNeverStartedIsAPersonsToStart(t *testing.T) {
	ctx := context.Background()
	e, forge, _, id := approvedWithUnstartedCI(t, nil, "src/cart.js")

	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 0 {
		t.Errorf("CI that never started spent a fix round (pending=%d)", n)
	}
	if got := itemState(t, id); got == "awaiting_review" || got == "needs_human" {
		t.Fatalf("item state = %q while CI can still be started in the forge", got)
	}
	asks := forge.commentsMatching("Ploeg: CI on this pull request's head")
	if len(asks) != 1 || !strings.Contains(asks[0], "never started") || !strings.Contains(asks[0], "Start it here within") || strings.Contains(asks[0], "cancelled") {
		t.Errorf("the pull request was not asked once to start CI: %q", asks)
	}

	forge.setCI(ciHead, provider.CommitCheck{Context: "test", State: provider.CommitSuccess, UpdatedAt: time.Now()})
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q after a person started CI and it passed, want awaiting_review", got)
	}
}

func TestCIThatNobodyStartsNeedsAPerson(t *testing.T) {
	ctx := context.Background()
	e, _, tracker, id := approvedWithUnstartedCI(t, nil, "src/cart.js")
	if _, err := testPool.Exec(ctx, `UPDATE forge_ci_gates SET rerun_at = rerun_at - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := closeReason(t, id); itemState(t, id) != "needs_human" || got != reasonCINotPassed {
		t.Errorf("state = %q, close reason = %q, want needs_human and %q", itemState(t, id), got, reasonCINotPassed)
	}
	if msg := lastTrackerComment(t, tracker); !strings.Contains(msg, "never started and the pull request does not change the CI configuration") {
		t.Errorf("the message does not say why:\n%s", msg)
	}
}

func TestCITheChangeItselfBrokeIsTheWritersToFix(t *testing.T) {
	_, forge, _, id := approvedWithUnstartedCI(t, nil, "src/cart.js", ".gitlab-ci.yml")

	if n, _ := testStore.PendingRuns(context.Background(), "bronze", "builder"); n != 1 {
		t.Errorf("a broken CI configuration in the change opened no fix round (pending=%d, state %q)", n, itemState(t, id))
	}
	if asks := forge.commentsMatching("Ploeg: CI on this pull request's head"); len(asks) != 0 {
		t.Errorf("a person was asked to start CI that the writer broke: %q", asks)
	}
}

func TestCIThatNeverStartedWaitsWhileTheChangeIsUnreadable(t *testing.T) {
	_, _, _, id := approvedWithUnstartedCI(t, errors.New("HTTP 502"))

	if n, _ := testStore.PendingRuns(context.Background(), "bronze", "builder"); n != 0 || shiftClosed(t, id) {
		t.Errorf("pending fix rounds = %d, shift closed = %v, want the shift held", n, shiftClosed(t, id))
	}
}

type startingCIForge struct {
	*unstartedCIForge
	starts int
	err    error
}

func (f *startingCIForge) StartCI(context.Context, string, int) error {
	f.starts++
	return f.err
}

func unstartedCIWithAStarter(t *testing.T, allowed bool, refusal error, changed ...string) (*Engine, *startingCIForge, int64) {
	t.Helper()
	forge := &startingCIForge{unstartedCIForge: &unstartedCIForge{ciForge: newCIForge()}, err: refusal}
	for _, path := range changed {
		forge.paths.Paths = append(forge.paths.Paths, provider.ChangedPath{Path: path, Status: provider.PathModified})
	}
	e, _, id := ciEngine(t, 2, forge)
	e.StartsCI = allowed
	forge.setCI(ciBase, provider.CommitCheck{Context: "test", State: provider.CommitSuccess})
	forge.setCI(ciHead, neverStartedPipeline(time.Now().Add(-time.Minute)))
	writeAndApprove(t, e, id, work.OutcomePROpened)
	return e, forge, id
}

func TestPloegStartsCIThatNeverStartedOnce(t *testing.T) {
	ctx := context.Background()
	e, forge, id := unstartedCIWithAStarter(t, true, nil, "src/cart.js")
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if asks := forge.commentsMatching("Ploeg: CI on this pull request's head"); forge.starts != 1 || len(asks) != 0 {
		t.Fatalf("started %d times and asked a person %q, want one start and no question", forge.starts, asks)
	}
	forge.setCI(ciHead, provider.CommitCheck{Context: "test", State: provider.CommitSuccess, UpdatedAt: time.Now()})
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q after the CI Ploeg started passed, want awaiting_review", got)
	}
}

func TestAPersonIsAskedWhenPloegCannotStartCI(t *testing.T) {
	_, forge, _ := unstartedCIWithAStarter(t, true, errors.New("HTTP 403"), "src/cart.js")
	if asks := forge.commentsMatching("Ploeg: CI on this pull request's head"); forge.starts != 1 || len(asks) != 1 {
		t.Errorf("started %d times and asked %q, want one refused start and one question", forge.starts, asks)
	}
}

func TestPloegLeavesCIAloneUnlessAllowedAndUnchanged(t *testing.T) {
	if _, forge, _ := unstartedCIWithAStarter(t, false, nil, "src/cart.js"); forge.starts != 0 {
		t.Errorf("started CI %d times while the deployment did not allow it", forge.starts)
	}
	if _, forge, _ := unstartedCIWithAStarter(t, true, nil, "src/cart.js", ".gitlab-ci.yml"); forge.starts != 0 {
		t.Errorf("started CI %d times for a change to the CI configuration", forge.starts)
	}
}

func reviewOfUnstartedCI(t *testing.T, refusal error) (*Engine, *startingCIForge, int64) {
	t.Helper()
	forge := &startingCIForge{unstartedCIForge: &unstartedCIForge{ciForge: newCIForge()}, err: refusal}
	forge.paths.Paths = []provider.ChangedPath{{Path: "src/cart.js", Status: provider.PathModified}}
	e, _, id := ciEngine(t, 2, forge)
	e.StartsCI = true
	forge.setCI(ciBase, provider.CommitCheck{Context: "test", State: provider.CommitSuccess})
	forge.setCI(ciHead, neverStartedPipeline(time.Now().Add(-time.Minute)))
	runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
	return e, forge, id
}

func TestPloegStartsCIWhileTheReviewRuns(t *testing.T) {
	ctx := context.Background()
	e, forge, id := reviewOfUnstartedCI(t, nil)
	e.EvaluateAll(ctx)
	e.EvaluateAll(ctx)
	if readers := pendingRuns(t, liveShiftID(t, id), "reviewer"); forge.starts != 1 || readers != 1 {
		t.Fatalf("started CI %d times with %d reviews open, want one start beside the review", forge.starts, readers)
	}
}

func TestARefusedStartDuringTheReviewAsksAPersonOnce(t *testing.T) {
	ctx := context.Background()
	e, forge, _ := reviewOfUnstartedCI(t, errors.New("HTTP 403"))
	e.EvaluateAll(ctx)
	e.EvaluateAll(ctx)
	if asks := forge.commentsMatching("Ploeg: CI on this pull request's head"); forge.starts != 1 || len(asks) != 1 {
		t.Errorf("started %d times and asked %q, want one refused start and one question", forge.starts, asks)
	}
}

func TestAFixRoundTheReviewAsksForNamesTheRedCIToo(t *testing.T) {
	ctx := context.Background()
	forge := newCIForge()
	e, _, id := ciEngine(t, 2, forge)
	runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure})
	runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictRequestChanges)

	shift := liveShiftID(t, id)
	briefing, err := testStore.CIFixBriefing(ctx, shift, liveRound(t, id))
	if err != nil || len(briefing) != 1 || briefing[0].Context != "ci/test" || pendingRuns(t, shift, "builder") != 1 {
		t.Fatalf("fix round briefing = %+v, %v; want the writer to read ci/test", briefing, err)
	}

	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
	e.EvaluateAll(ctx)
	if pendingRuns(t, shift, "builder") != 1 {
		t.Error("the round the review asked for was withdrawn because CI passed")
	}
}
