package shiftengine

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// A pull request is ready for review only when the forge's CI passed on its
// head (ADR-0119). The worker's checks pass in every test here, so whatever
// holds the item back is the forge's CI.

const (
	ciHead = "1111111111111111111111111111111111111111"
	ciBase = "2222222222222222222222222222222222222222"
)

type ciForge struct {
	*fakeForge
	mu       sync.Mutex
	statuses map[string]provider.CommitStatus
	reRuns   int
}

func newCIForge() *ciForge {
	return &ciForge{
		fakeForge: &fakeForge{prFacts: map[int]provider.PullRequestFacts{1: {HeadSHA: ciHead, BaseSHA: ciBase}}},
		statuses:  map[string]provider.CommitStatus{},
	}
}

func (f *ciForge) CommitStatus(_ context.Context, _, sha string) (provider.CommitStatus, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.statuses[sha]
	return s, ok, nil
}

func (f *ciForge) setCI(sha string, checks ...provider.CommitCheck) {
	f.mu.Lock()
	defer f.mu.Unlock()
	states := make([]provider.CommitState, 0, len(checks))
	for _, c := range checks {
		states = append(states, c.State)
	}
	combined, _ := provider.CombineCommitStates(states)
	f.statuses[sha] = provider.CommitStatus{SHA: sha, State: combined, Checks: checks}
}

type reRunningForge struct{ *ciForge }

func (f reRunningForge) ReRunCI(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reRuns++
	return nil
}

func ciEngine(t *testing.T, maxFix int, fp provider.ForgeProvider) (*Engine, *fakeTracker, int64) {
	t.Helper()
	ctx := context.Background()
	resetTables(t)
	e := loopEngine(t, 10, maxFix)
	tracker := &fakeTracker{}
	e.Forges = map[string]provider.ForgeProvider{"webgrip": fp}
	e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
	id, _, err := testStore.IngestAssigned(ctx, work.WorkItem{
		Provider: "vikunja", ExternalID: "2209", Team: "bronze", Title: "t",
		ExternalScope: "11", RouteRule: "11/bronze",
		Target: &work.Target{Forge: "webgrip", Owner: "o", Repo: "r", BaseBranch: "main"},
	})
	if err != nil {
		t.Fatal(err)
	}
	item, _ := testStore.WorkItem(ctx, id)
	if err := e.EnsureShift(ctx, id, item); err != nil {
		t.Fatal(err)
	}
	return e, tracker, id
}

func writeAndApprove(t *testing.T, e *Engine, id int64, outcome work.Outcome) {
	t.Helper()
	runWriterRound(t, e, id, "bronze", "builder", outcome, passedOn(realCommit))
	runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)
}

func liveShiftID(t *testing.T, id int64) int64 {
	t.Helper()
	si, err := testStore.LiveShiftForItem(context.Background(), id)
	if err != nil || si == nil {
		t.Fatalf("no live shift: %v", err)
	}
	return si.ID
}

func liveRound(t *testing.T, id int64) int {
	t.Helper()
	si, err := testStore.LiveShiftForItem(context.Background(), id)
	if err != nil || si == nil {
		t.Fatalf("no live shift: %v", err)
	}
	return si.Round
}

func shiftClosed(t *testing.T, id int64) bool {
	t.Helper()
	var closed bool
	if err := testPool.QueryRow(context.Background(),
		"SELECT closed_at IS NOT NULL FROM shifts WHERE work_item_id = $1 ORDER BY id DESC LIMIT 1", id).Scan(&closed); err != nil {
		t.Fatalf("read shift of item %d: %v", id, err)
	}
	return closed
}

func lastTrackerComment(t *testing.T, tr *fakeTracker) string {
	t.Helper()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.comments) == 0 {
		t.Fatal("the tracker was not told")
	}
	return tr.comments[len(tr.comments)-1]
}

func TestRedForgeCIOpensAFixRound(t *testing.T) {
	ctx := context.Background()
	forge := newCIForge()
	e, _, id := ciEngine(t, 2, forge)
	forge.setCI(ciBase, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure,
		Description: "Failing after 2m", TargetURL: "https://forgejo/o/r/actions/runs/9/jobs/0"})

	writeAndApprove(t, e, id, work.OutcomePROpened)

	if got := itemState(t, id); got == "awaiting_review" {
		t.Fatal("a pull request whose forge CI failed is awaiting review although the reviewer approved")
	}
	if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 1 {
		t.Fatalf("red forge CI did not re-open the writer (pending=%d)", n)
	}
	shift := liveShiftID(t, id)
	briefing, err := testStore.CIFixBriefing(ctx, shift, liveRound(t, id))
	if err != nil || len(briefing) != 1 || briefing[0].Context != "ci/test" || !strings.Contains(briefing[0].TargetURL, "/actions/runs/9") {
		t.Fatalf("fix round briefing = %+v, %v; want ci/test with its target URL", briefing, err)
	}

	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
	writeAndApprove(t, e, id, work.OutcomePRUpdated)

	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q after the forge CI went green, want awaiting_review", got)
	}

	t.Run("the fix loop ran out", func(t *testing.T) {
		forge := newCIForge()
		e, tracker, id := ciEngine(t, 0, forge)
		forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure})

		writeAndApprove(t, e, id, work.OutcomePROpened)

		if got := itemState(t, id); got != "needs_human" {
			t.Errorf("item state = %q, want needs_human", got)
		}
		if got := closeReason(t, id); got != reasonFixCap {
			t.Errorf("close reason = %q, want %q", got, reasonFixCap)
		}
		if msg := lastTrackerComment(t, tracker); !strings.Contains(msg, `"ci/test"`) {
			t.Errorf("the message does not name the failing context:\n%s", msg)
		}
	})
}

func TestRedForgeCIOnAPersonsCommitOpensNoFixRound(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		head    string
		byOther bool
		repairs bool
	}{
		"the Run pushed it":                 {head: ciHead, repairs: true},
		"a person pushed it during the Run": {head: ciHead, byOther: true},
		"a person pushed it after the Run":  {head: "0123456789abcdef0123456789abcdef01234567"},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newCIForge()
			e, tracker, id := ciEngine(t, 2, forge)
			forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure})
			runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
			if _, err := testPool.Exec(ctx, `UPDATE agent_runs SET delivery = jsonb_build_object('head', $2::text, 'headByOther', $3::bool, 'observed', 'opened')
				WHERE work_item_id = $1 AND writes`, id, tc.head, tc.byOther); err != nil {
				t.Fatal(err)
			}

			runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)

			pending, err := testStore.PendingRuns(ctx, "bronze", "builder")
			if err != nil || (pending == 1) != tc.repairs {
				t.Fatalf("pending builders = %d, %v; want a fix round: %v", pending, err, tc.repairs)
			}
			if tc.repairs {
				return
			}
			if got := itemState(t, id); got != "needs_human" {
				t.Errorf("item state = %q, want needs_human", got)
			}
			if msg := lastTrackerComment(t, tracker); !strings.Contains(msg, `on a commit a person pushed while the agents worked: "ci/test"`) {
				t.Errorf("the ticket does not say whose commit failed:\n%s", msg)
			}
		})
	}
}

func TestCancelledForgeCIReRunsOnceThenNeedsAPerson(t *testing.T) {
	ctx := context.Background()
	forge := reRunningForge{newCIForge()}
	e, tracker, id := ciEngine(t, 2, forge)
	cancelled := provider.CommitCheck{Context: "ci/e2e", State: provider.CommitFailure, Description: "Has been cancelled", Cancelled: true}
	forge.setCI(ciHead, cancelled)

	writeAndApprove(t, e, id, work.OutcomePROpened)

	if forge.reRuns != 1 {
		t.Fatalf("re-runs = %d after cancelled CI, want 1", forge.reRuns)
	}
	if shiftClosed(t, id) {
		t.Fatal("the shift settled while the re-run had not reported")
	}
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if closed := shiftClosed(t, id); closed || forge.reRuns != 1 {
		t.Fatalf("the shift settled on the result from before the re-run (closed=%v, re-runs=%d)", closed, forge.reRuns)
	}

	cancelled.UpdatedAt = time.Now().Add(time.Hour)
	forge.setCI(ciHead, cancelled)
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}

	if forge.reRuns != 1 {
		t.Errorf("re-runs = %d, want exactly 1", forge.reRuns)
	}
	if got := itemState(t, id); got != "needs_human" {
		t.Errorf("item state = %q, want needs_human", got)
	}
	if got := closeReason(t, id); got != reasonCINotPassed {
		t.Errorf("close reason = %q, want %q", got, reasonCINotPassed)
	}
	if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 0 {
		t.Errorf("a cancelled CI run spent a fix round (pending=%d)", n)
	}
	if msg := lastTrackerComment(t, tracker); !strings.Contains(msg, `"ci/e2e"`) || !strings.Contains(msg, "cancelled") {
		t.Errorf("the message does not name the cancelled context and why:\n%s", msg)
	}

	t.Run("a forge that cannot re-run", func(t *testing.T) {
		forge := newCIForge()
		e, _, id := ciEngine(t, 2, forge)
		forge.setCI(ciHead, provider.CommitCheck{Context: "ci/e2e", State: provider.CommitFailure, Cancelled: true})

		writeAndApprove(t, e, id, work.OutcomePROpened)

		if shiftClosed(t, id) {
			t.Errorf("the shift settled at once on a forge that cannot re-run (close reason %q)", closeReason(t, id))
		}
	})
}

func TestFailingBaseContextIsNotTheWritersToFix(t *testing.T) {
	ctx := context.Background()
	forge := newCIForge()
	e, tracker, id := ciEngine(t, 2, forge)
	forge.setCI(ciBase, provider.CommitCheck{Context: "ci/lint", State: provider.CommitFailure})
	forge.setCI(ciHead,
		provider.CommitCheck{Context: "ci/lint", State: provider.CommitFailure},
		provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})

	writeAndApprove(t, e, id, work.OutcomePROpened)

	if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 0 {
		t.Fatalf("a context that also fails on the base opened a fix round (pending=%d)", n)
	}
	if got := itemState(t, id); got != "needs_human" {
		t.Errorf("item state = %q, want needs_human", got)
	}
	if got := closeReason(t, id); got != reasonCINotPassed {
		t.Errorf("close reason = %q, want %q", got, reasonCINotPassed)
	}
	if msg := lastTrackerComment(t, tracker); !strings.Contains(msg, `"ci/lint"`) || !strings.Contains(msg, "base commit") {
		t.Errorf("the message does not say the context fails on the base:\n%s", msg)
	}
}

func TestPendingForgeCIHoldsTheShiftUntilTheTimeout(t *testing.T) {
	ctx := context.Background()
	forge := newCIForge()
	e, tracker, id := ciEngine(t, 2, forge)
	e.CIWaits = CIWaits{CIRoute("webgrip", "o/r"): 30 * time.Minute}
	forge.setCI(ciHead,
		provider.CommitCheck{Context: "ci/build", State: provider.CommitPending},
		provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})

	writeAndApprove(t, e, id, work.OutcomePROpened)
	e.EvaluateAll(ctx)
	e.EvaluateAll(ctx)

	if n := len(forge.commentsContaining("### reviewer")); n != 1 {
		t.Errorf("the reviewer's findings were published %d times while the shift waited, want once", n)
	}
	if shiftClosed(t, id) {
		t.Fatal("the shift settled while the forge's CI was still running")
	}
	if got := itemState(t, id); got == "awaiting_review" {
		t.Fatal("the item awaits review while the forge's CI is still running")
	}

	if _, err := testPool.Exec(ctx, `UPDATE forge_ci_gates SET waiting_since = now() - interval '31 minutes'`); err != nil {
		t.Fatal(err)
	}
	e.EvaluateAll(ctx)

	if got := itemState(t, id); got != "needs_human" {
		t.Errorf("item state = %q after the wait timed out, want needs_human", got)
	}
	if got := closeReason(t, id); got != reasonCINotFinished {
		t.Errorf("close reason = %q, want %q", got, reasonCINotFinished)
	}
	if msg := lastTrackerComment(t, tracker); !strings.Contains(msg, `"ci/build"`) || strings.Contains(msg, `"ci/test"`) {
		t.Errorf("the message does not name exactly the pending context:\n%s", msg)
	}
}

func TestGreenForgeCIAwaitsReview(t *testing.T) {
	forge := newCIForge()
	e, _, id := ciEngine(t, 2, forge)
	forge.setCI(ciHead,
		provider.CommitCheck{Context: "ci/build", State: provider.CommitSuccess},
		provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})

	writeAndApprove(t, e, id, work.OutcomePROpened)

	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q, want awaiting_review", got)
	}
	if got := closeReason(t, id); got != reasonApproved {
		t.Errorf("close reason = %q, want %q", got, reasonApproved)
	}
}

func TestACheckAllowedToFailIsNeverTheReasonForAFixRoundOrAWait(t *testing.T) {
	allowed := provider.CommitCheck{Context: "spelling", State: provider.CommitFailure, AllowedToFail: true}
	red := provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure}
	forge := newCIForge()
	forge.setCI(ciHead, allowed, red)
	reading, err := readForgeCI(context.Background(), forge, "acme/app", 1)
	if err != nil {
		t.Fatal(err)
	}
	if reading.verdict != ciWritersToFix || len(reading.failing) != 1 || reading.failing[0].Context != "ci/test" || len(reading.excused) != 0 {
		t.Errorf("reading = %+v, want only ci/test for the writer", reading)
	}
}

func TestNoForgeStatusesAwaitReview(t *testing.T) {
	forge := newCIForge()
	e, _, id := ciEngine(t, 2, forge)

	writeAndApprove(t, e, id, work.OutcomePROpened)

	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q for a repository without CI, want awaiting_review", got)
	}
}

// A forge that cannot re-run CI on Ploeg's request (Forgejo) waits for
// someone to re-run the cancelled checks in the forge (ADR-0189).
func cancelledOnAForgeWithoutReRun(t *testing.T) (*Engine, *ciForge, *fakeTracker, int64) {
	t.Helper()
	forge := newCIForge()
	e, tracker, id := ciEngine(t, 2, forge)
	forge.setCI(ciBase, provider.CommitCheck{Context: "ci/e2e", State: provider.CommitSuccess})
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/e2e", State: provider.CommitFailure,
		Description: "Has been cancelled", Cancelled: true, UpdatedAt: time.Now().Add(-time.Minute)})
	writeAndApprove(t, e, id, work.OutcomePROpened)
	return e, forge, tracker, id
}

func ageCIWait(t *testing.T, by time.Duration) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(),
		`UPDATE forge_ci_gates SET waiting_since = waiting_since - $1::interval`, by); err != nil {
		t.Fatal(err)
	}
}

func TestCancelledForgeCIWithoutReRunWaitsForARerunInTheForge(t *testing.T) {
	ctx := context.Background()
	e, forge, _, id := cancelledOnAForgeWithoutReRun(t)

	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if shiftClosed(t, id) {
		t.Fatalf("the shift settled while nobody had re-run the cancelled CI yet (close reason %q)", closeReason(t, id))
	}
	if got := itemState(t, id); got == "awaiting_review" || got == "needs_human" {
		t.Fatalf("item state = %q while waiting for a re-run in the forge", got)
	}
	asks := forge.commentsMatching("Ploeg: CI on this pull request's head")
	if len(asks) != 1 || !strings.Contains(asks[0], `"ci/e2e"`) || !strings.Contains(asks[0], "cannot re-run") {
		t.Errorf("the pull request was not asked once for a re-run in the forge: %q", asks)
	}
	if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 0 {
		t.Errorf("cancelled CI spent a fix round (pending=%d)", n)
	}
}

func TestCancelledForgeCIRerunInTheForgeThatPassesAwaitsReview(t *testing.T) {
	ctx := context.Background()
	e, forge, _, id := cancelledOnAForgeWithoutReRun(t)

	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/e2e", State: provider.CommitPending, UpdatedAt: time.Now().Add(time.Minute)})
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if shiftClosed(t, id) {
		t.Fatal("the shift settled while the re-run was still running")
	}
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/e2e", State: provider.CommitSuccess, UpdatedAt: time.Now().Add(2 * time.Minute)})
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}

	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q after the re-run in the forge passed, want awaiting_review", got)
	}
	if got := closeReason(t, id); got != reasonApproved {
		t.Errorf("close reason = %q, want %q", got, reasonApproved)
	}
}

func TestCancelledForgeCIRerunInTheForgeThatFailsFollowsTheNormalRules(t *testing.T) {
	ctx := context.Background()
	e, forge, _, id := cancelledOnAForgeWithoutReRun(t)

	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/e2e", State: provider.CommitFailure,
		Description: "Failing after 3m", UpdatedAt: time.Now().Add(time.Minute)})
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}

	if n, _ := testStore.PendingRuns(ctx, "bronze", "builder"); n != 1 {
		t.Errorf("a re-run that failed for real did not open a fix round (pending=%d)", n)
	}

	t.Run("cancelled again", func(t *testing.T) {
		e, forge, tracker, id := cancelledOnAForgeWithoutReRun(t)
		forge.setCI(ciHead, provider.CommitCheck{Context: "ci/e2e", State: provider.CommitFailure,
			Description: "Has been cancelled", Cancelled: true, UpdatedAt: time.Now().Add(time.Minute)})
		if err := e.EvaluateItem(ctx, id); err != nil {
			t.Fatal(err)
		}
		if got := closeReason(t, id); got != reasonCINotPassed {
			t.Errorf("close reason = %q, want %q", got, reasonCINotPassed)
		}
		if msg := lastTrackerComment(t, tracker); !strings.Contains(msg, "re-run in the forge") {
			t.Errorf("the message does not say CI was re-run in the forge:\n%s", msg)
		}
	})
}

func TestCancelledForgeCINobodyReRanParksAfterTheTimeout(t *testing.T) {
	ctx := context.Background()
	e, _, tracker, id := cancelledOnAForgeWithoutReRun(t)

	ageCIWait(t, 61*time.Minute)
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}

	if got := itemState(t, id); got != "needs_human" {
		t.Errorf("item state = %q, want needs_human", got)
	}
	if got := closeReason(t, id); got != reasonCINotPassed {
		t.Errorf("close reason = %q, want %q", got, reasonCINotPassed)
	}
	if msg := lastTrackerComment(t, tracker); !strings.Contains(msg, "cannot re-run CI and nobody re-ran") || !strings.Contains(msg, `"ci/e2e"`) {
		t.Errorf("the message does not say nobody re-ran the cancelled check:\n%s", msg)
	}
}

func TestForgeCIThatFailedBeforeTheReviewStartedIsRepairedFirst(t *testing.T) {
	ctx := context.Background()
	forge := newCIForge()
	e, _, id := ciEngine(t, 2, forge)
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitPending})
	runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))

	e.EvaluateAll(ctx)
	if pendingRuns(t, liveShiftID(t, id), "reviewer") != 1 {
		t.Fatal("the review did not wait for a worker while CI was still running")
	}
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure, TargetURL: "https://forgejo/o/r/actions/runs/9"})
	e.EvaluateAll(ctx)

	if readers, writers := pendingRuns(t, liveShiftID(t, id), "reviewer"), pendingRuns(t, liveShiftID(t, id), "builder"); readers != 0 || writers != 1 {
		t.Fatalf("pending = %d reviewers and %d builders after CI failed, want the builder alone", readers, writers)
	}
	shift := liveShiftID(t, id)
	briefing, err := testStore.CIFixBriefing(ctx, shift, liveRound(t, id))
	if err != nil || len(briefing) != 1 || briefing[0].Context != "ci/test" {
		t.Fatalf("fix round briefing = %+v, %v; want ci/test", briefing, err)
	}
	reports, err := testStore.RoundReports(ctx, shift)
	if err != nil || len(reports) != 2 || !strings.Contains(reports[1].Summary, "CI failed on the commit to review") {
		t.Fatalf("reports = %+v, %v; want the review that did not start to say why", reports, err)
	}

	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
	writeAndApprove(t, e, id, work.OutcomePRUpdated)

	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q after the repair was reviewed, want awaiting_review", got)
	}
}

func TestAReviewGoesOnWhenItsRedCIIsNotForTheWriterNow(t *testing.T) {
	ctx := context.Background()
	red := provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure}
	for name, tc := range map[string]struct {
		fixRounds int
		arrange   func(t *testing.T, forge *ciForge, id int64)
	}{
		"the fix loop ran out": {arrange: func(*testing.T, *ciForge, int64) {}},
		"the base fails too":   {fixRounds: 2, arrange: func(_ *testing.T, forge *ciForge, _ int64) { forge.setCI(ciBase, red) }},
		"a person pushed the head": {fixRounds: 2, arrange: func(t *testing.T, _ *ciForge, id int64) {
			if _, err := testPool.Exec(ctx, `UPDATE agent_runs SET delivery = jsonb_build_object('head', '0123456789abcdef0123456789abcdef01234567', 'observed', 'opened')
				WHERE work_item_id = $1 AND writes`, id); err != nil {
				t.Fatal(err)
			}
		}},
		"a worker claimed the review": {fixRounds: 2, arrange: func(t *testing.T, _ *ciForge, _ int64) {
			if _, err := testStore.ClaimRole(ctx, "bronze", "reviewer", time.Minute, 1); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newCIForge()
			e, _, id := ciEngine(t, tc.fixRounds, forge)
			runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
			forge.setCI(ciHead, red)
			tc.arrange(t, forge, id)

			e.EvaluateAll(ctx)

			if n := pendingRuns(t, liveShiftID(t, id), "builder"); n != 0 {
				t.Errorf("the writer was re-opened (pending=%d)", n)
			}
			if got := liveRound(t, id); got != 2 {
				t.Errorf("round = %d, want the review Round 2 still", got)
			}
		})
	}
}

func ciFixBriefing(t *testing.T, id int64) []string {
	t.Helper()
	briefing, err := testStore.CIFixBriefing(context.Background(), liveShiftID(t, id), liveRound(t, id))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range briefing {
		names = append(names, f.Context)
	}
	return names
}

func TestAFixRoundWaitsUntilEveryCheckReportedAndNamesAllThatFailed(t *testing.T) {
	ctx := context.Background()
	check := func(name string, state provider.CommitState) provider.CommitCheck {
		return provider.CommitCheck{Context: name, State: state}
	}
	analysisFailedFirst := []provider.CommitCheck{
		check("analysis", provider.CommitFailure), check("style", provider.CommitPending), check("tests", provider.CommitPending)}
	allFailed := []provider.CommitCheck{
		check("analysis", provider.CommitFailure), check("style", provider.CommitFailure), check("tests", provider.CommitFailure)}
	want := []string{"analysis", "style", "tests"}

	reviews := map[string]func(t *testing.T, e *Engine, id int64){
		"after an approval": func(t *testing.T, e *Engine, id int64) {
			runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)
		},
		"after a request for changes": func(t *testing.T, e *Engine, id int64) {
			runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictRequestChanges)
		},
		"before the review started": func(*testing.T, *Engine, int64) {},
	}
	for name, review := range reviews {
		arrange := func(t *testing.T) (*Engine, *ciForge, int64) {
			forge := newCIForge()
			e, _, id := ciEngine(t, 2, forge)
			forge.setCI(ciHead, analysisFailedFirst...)
			runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
			review(t, e, id)
			e.EvaluateAll(ctx)
			e.EvaluateAll(ctx)
			if n := pendingRuns(t, liveShiftID(t, id), "builder"); n != 0 {
				t.Fatalf("the writer was sent back at the first failing check while others still run (pending=%d)", n)
			}
			if got := liveRound(t, id); got != 2 {
				t.Fatalf("round = %d while checks still run, want 2", got)
			}
			return e, forge, id
		}
		t.Run(name, func(t *testing.T) {
			e, forge, id := arrange(t)
			held, err := testStore.CIHeldAt(ctx, liveShiftID(t, id), 2)
			if reviewed := name != "before the review started"; err != nil || held != reviewed {
				t.Errorf("held at the finished review = %v, %v; want %v, so that no sweep publishes that Round again", held, err, reviewed)
			}

			forge.setCI(ciHead, allFailed...)
			e.EvaluateAll(ctx)

			if n := pendingRuns(t, liveShiftID(t, id), "builder"); n != 1 {
				t.Fatalf("no fix round opened once every check reported (pending=%d)", n)
			}
			if got := ciFixBriefing(t, id); !slices.Equal(got, want) {
				t.Errorf("fix round briefing = %v, want %v", got, want)
			}
		})
		t.Run(name+", when the others never report", func(t *testing.T) {
			e, _, id := arrange(t)

			ageCIWait(t, DefaultCIWaitTimeout+time.Minute)
			e.EvaluateAll(ctx)

			if n := pendingRuns(t, liveShiftID(t, id), "builder"); n != 1 {
				t.Fatalf("no fix round opened after the wait (pending=%d)", n)
			}
			if got := ciFixBriefing(t, id); !slices.Equal(got, want[:1]) {
				t.Errorf("fix round briefing = %v, want %v", got, want[:1])
			}
		})
	}
}

func TestAFixRoundDoesNotWaitForAResultThatChangesNothing(t *testing.T) {
	red := provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure}
	running := provider.CommitCheck{Context: "ci/build", State: provider.CommitPending}

	t.Run("the check that still runs may fail", func(t *testing.T) {
		forge := newCIForge()
		e, _, id := ciEngine(t, 2, forge)
		allowed := running
		allowed.AllowedToFail = true
		forge.setCI(ciHead, red, allowed)

		writeAndApprove(t, e, id, work.OutcomePROpened)

		if n := pendingRuns(t, liveShiftID(t, id), "builder"); n != 1 {
			t.Errorf("the fix round waited for a check that is allowed to fail (pending=%d)", n)
		}
	})

	t.Run("no fix round is left", func(t *testing.T) {
		forge := newCIForge()
		e, _, id := ciEngine(t, 0, forge)
		forge.setCI(ciHead, red, running)

		writeAndApprove(t, e, id, work.OutcomePROpened)

		if got := closeReason(t, id); got != reasonFixCap {
			t.Errorf("close reason = %q, want %q", got, reasonFixCap)
		}
	})

	t.Run("nothing failed yet and the reviewer asked for changes", func(t *testing.T) {
		forge := newCIForge()
		e, _, id := ciEngine(t, 2, forge)
		forge.setCI(ciHead, running)
		runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
		runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictRequestChanges)

		if n := pendingRuns(t, liveShiftID(t, id), "builder"); n != 1 {
			t.Errorf("the reviewer's findings waited for CI that failed nothing (pending=%d)", n)
		}
	})
}

func TestARepairLeftUndoneBeforeTheReviewSaysThatNobodyReviewedTheChange(t *testing.T) {
	ctx := context.Background()
	forge := newCIForge()
	e, tracker, id := ciEngine(t, 2, forge)
	runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure})
	e.EvaluateAll(ctx)

	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(work.OutcomeStuck, "stuck", "the test environment is down", nil, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}

	if got := closeReason(t, id); got != reasonCINotPassed {
		t.Fatalf("close reason = %q, want %q", got, reasonCINotPassed)
	}
	if msg := lastTrackerComment(t, tracker); !strings.Contains(msg, "No agent reviewed the change yet") {
		t.Errorf("the ticket does not say that the change was not reviewed:\n%s", msg)
	}
}

func TestARepairWaitingForAWorkerIsTakenBackOnceCIPasses(t *testing.T) {
	ctx := context.Background()
	red := provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure}
	green := provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess}

	t.Run("after the change was approved", func(t *testing.T) {
		forge := newCIForge()
		e, _, id := ciEngine(t, 2, forge)
		forge.setCI(ciHead, red)
		writeAndApprove(t, e, id, work.OutcomePROpened)
		shift := liveShiftID(t, id)
		if pendingRuns(t, shift, "builder") != 1 {
			t.Fatal("red CI did not re-open the writer")
		}

		forge.setCI(ciHead, green)
		e.EvaluateAll(ctx)

		if got := itemState(t, id); got != "awaiting_review" {
			t.Errorf("item state = %q, want awaiting_review", got)
		}
		if got := closeReason(t, id); got != reasonApproved {
			t.Errorf("close reason = %q, want %q", got, reasonApproved)
		}
		if n := pendingRuns(t, shift, "builder") + pendingRuns(t, shift, "reviewer"); n != 0 {
			t.Errorf("%d Runs still wait for a worker", n)
		}
		reports, err := testStore.RoundReports(ctx, shift)
		if err != nil || !strings.Contains(reports[len(reports)-1].Summary, "nothing left to repair") {
			t.Errorf("reports = %+v, %v; want the repair that did not start to say why", reports, err)
		}
	})

	t.Run("before the change was reviewed", func(t *testing.T) {
		forge := newCIForge()
		e, _, id := ciEngine(t, 2, forge)
		runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))
		forge.setCI(ciHead, red)
		e.EvaluateAll(ctx)
		shift := liveShiftID(t, id)
		if pendingRuns(t, shift, "builder") != 1 {
			t.Fatal("red CI did not re-open the writer")
		}

		forge.setCI(ciHead, green)
		e.EvaluateAll(ctx)

		if readers, writers := pendingRuns(t, shift, "reviewer"), pendingRuns(t, shift, "builder"); readers != 1 || writers != 0 {
			t.Fatalf("pending = %d reviewers and %d builders, want the review alone", readers, writers)
		}
		runRound(t, e, id, "reviewer", work.OutcomeNoChangeNeeded, harness.VerdictApprove)
		if got := itemState(t, id); got != "awaiting_review" {
			t.Errorf("item state = %q after the review, want awaiting_review", got)
		}
	})

	for name, arrange := range map[string]func(t *testing.T, forge *ciForge){
		"a worker claimed the repair": func(t *testing.T, forge *ciForge) {
			if _, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 1); err != nil {
				t.Fatal(err)
			}
			forge.setCI(ciHead, green)
		},
		"the job runs again": func(_ *testing.T, forge *ciForge) {
			forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitPending})
		},
		"CI still fails": func(*testing.T, *ciForge) {},
	} {
		t.Run("not when "+name, func(t *testing.T) {
			forge := newCIForge()
			e, _, id := ciEngine(t, 2, forge)
			forge.setCI(ciHead, red)
			writeAndApprove(t, e, id, work.OutcomePROpened)
			round := liveRound(t, id)
			arrange(t, forge)

			e.EvaluateAll(ctx)

			if shiftClosed(t, id) || liveRound(t, id) != round {
				t.Error("the repair was taken back")
			}
		})
	}
}
