package shiftengine

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// peoplesForge is a forge a person opens pull requests on: Ploeg can list
// them, their CI reports, and a job films what they change.
type peoplesForge struct {
	*filmForge
	pulls []provider.PullRequestSummary
	lists int
}

func newPeoplesForge() *peoplesForge {
	return &peoplesForge{filmForge: newFilmForge(provider.CommitSuccess)}
}

func (f *peoplesForge) ListOpenPullRequests(context.Context, string) ([]provider.PullRequestSummary, error) {
	f.lists++
	return f.pulls, nil
}

func (f *peoplesForge) PullRequestSummary(_ context.Context, _ string, number int) (provider.PullRequestSummary, error) {
	for _, pr := range f.pulls {
		if pr.Number == number {
			return pr, nil
		}
	}
	return provider.PullRequestSummary{}, provider.ErrNotFound
}

type ownWorkWorld struct {
	engine  *Engine
	watch   *OwnWorkWatch
	reviews *ReviewWatch
	forge   *peoplesForge
	tracker *fakeTracker
	own     store.OwnWork
}

func startOwnWork(t *testing.T, reviewWhenOpened bool) *ownWorkWorld {
	t.Helper()
	resetTables(t)
	w := &ownWorkWorld{engine: newEngine(readerPlan()), forge: newPeoplesForge(), tracker: &fakeTracker{}}
	forges := map[string]provider.ForgeProvider{"webgrip": w.forge}
	trackers := map[string]provider.TrackerProvider{"vikunja": w.tracker}
	w.engine.Forges, w.engine.DefaultForge, w.engine.Trackers, w.engine.TrackerDoneOnMerge = forges, "webgrip", trackers, true
	w.watch = &OwnWorkWatch{Store: testStore, Forges: forges, DefaultForge: "webgrip", Trackers: trackers, Engine: w.engine, Log: slog.New(slog.DiscardHandler)}
	w.reviews = &ReviewWatch{Store: testStore, Forges: forges, DefaultForge: "webgrip", Trackers: trackers, MarkTrackerDone: true, Log: slog.New(slog.DiscardHandler)}
	own, err := testStore.StartOwnWork(context.Background(), store.StartOwnWork{Consumer: "workbench", RequestID: "r", Person: "robin", AuditActor: "operator:workbench:robin",
		ReviewWhenOpened: reviewWhenOpened, Item: work.WorkItem{Provider: "vikunja", ExternalID: "624", Team: "silver", Title: "Sort orders by date",
			Target: &work.Target{Forge: "webgrip", Owner: "o", Repo: "r", BaseBranch: "main"}}})
	if err != nil {
		t.Fatal(err)
	}
	w.own = own
	return w
}

func (w *ownWorkWorld) opens(pr provider.PullRequestSummary) {
	if pr.Number == 0 {
		pr.Number = 1
	}
	pr.HeadBranch, pr.HeadSHA, pr.URL, pr.Author = w.own.Branch, ciHead, "https://gl/o/r/pulls/1", "robin"
	w.forge.pulls = append(w.forge.pulls, pr)
}

func (w *ownWorkWorld) now(t *testing.T) store.OwnWork {
	t.Helper()
	own, err := testStore.OwnWork(context.Background(), w.own.WorkItemID)
	if err != nil {
		t.Fatal(err)
	}
	return own
}

func (w *ownWorkWorld) reads(t *testing.T, verdict string) {
	t.Helper()
	ctx := context.Background()
	for _, role := range []string{"reviewer", "shadow-reviewer"} {
		run, err := testStore.ClaimRole(ctx, "silver", role, time.Minute, 0.4)
		if err != nil || run == nil {
			t.Fatalf("claim %s: %v", role, err)
		}
		if run.Writes || !run.Item.OwnWork || run.PreAuthor || run.Branch != w.own.Branch {
			t.Fatalf("%s claimed %+v, want a reader on the person's branch", role, run)
		}
		report(t, run, work.OutcomeNoChangeNeeded, verdict)
	}
	if err := w.engine.EvaluateItem(ctx, w.own.WorkItemID); err != nil {
		t.Fatal(err)
	}
}

func (w *ownWorkWorld) told() ([]string, []work.State) {
	w.tracker.mu.Lock()
	defer w.tracker.mu.Unlock()
	return slices.Clone(w.tracker.comments), slices.Clone(w.tracker.statuses)
}

func TestAPersonsPullRequestIsFoundReadShownAndMerged(t *testing.T) {
	ctx := context.Background()
	w := startOwnWork(t, true)
	w.watch.Reconcile(ctx)
	if own := w.now(t); own.PullRequest != 0 || own.State != work.StateNeedsHuman {
		t.Fatalf("own work without a pull request = %+v", own)
	}

	w.opens(provider.PullRequestSummary{Title: "Sort orders"})
	w.watch.Consider(ctx, "webgrip", "O/R", 1)

	if own := w.now(t); own.PullRequest != 1 || own.State != work.StateQueued || own.ReviewRequestedAt == nil {
		t.Fatalf("own work once its pull request is open = %+v, want its review queued", own)
	}
	if n, _ := testStore.PendingRuns(ctx, "silver", "builder"); n != 0 {
		t.Fatal("a writer was queued on a person's branch")
	}
	w.reads(t, "approve")

	if got := itemState(t, w.own.WorkItemID); got != "awaiting_review" {
		t.Fatalf("state after an approval = %q, want awaiting_review", got)
	}
	if len(w.forge.commentsContaining("- looked")) != 1 {
		t.Errorf("comments on the pull request = %+v, want the reviewer's findings once", w.forge.comments)
	}
	if proof := newestProof(t, w.own.WorkItemID); proof.State != store.ChangeProofMade || proof.PullRequest != 1 || len(proof.Proof.Criteria) != 1 {
		t.Errorf("proof = %+v, want the film of the person's change", proof)
	}
	if comments, statuses := w.told(); len(comments) != 0 || !slices.Equal(statuses, []work.State{work.StateAwaitingReview}) {
		t.Errorf("the task heard %q and moved to %v; the person needs no comments on their own work", comments, statuses)
	}

	w.forge.setState(1, provider.PullRequestMerged)
	w.reviews.Reconcile(ctx)

	if got := itemState(t, w.own.WorkItemID); got != "done" {
		t.Fatalf("state after the merge = %q", got)
	}
	comments, statuses := w.told()
	if len(comments) != 1 || !strings.Contains(comments[0], "was merged") || strings.Contains(comments[0], "assign it again") || statuses[len(statuses)-1] != work.StateDone {
		t.Errorf("after the merge the task heard %q and moved to %v", comments, statuses)
	}
}

func TestARequestForChangesLeavesTheWorkWithThePerson(t *testing.T) {
	ctx := context.Background()
	w := startOwnWork(t, true)
	w.opens(provider.PullRequestSummary{})
	w.watch.Reconcile(ctx)

	w.reads(t, "request_changes")

	if got := itemState(t, w.own.WorkItemID); got != "needs_human" {
		t.Fatalf("state = %q, want needs_human: it is the person's turn", got)
	}
	if n, _ := testStore.PendingRuns(ctx, "silver", "builder"); n != 0 {
		t.Fatal("a request for changes opened a fix round on a person's branch")
	}
	w.watch.Reconcile(ctx)
	if live, _ := testStore.LiveShiftForItem(ctx, w.own.WorkItemID); live != nil {
		t.Fatal("the review asked for in advance ran twice")
	}

	w.forge.setState(1, provider.PullRequestClosed)
	w.reviews.Reconcile(ctx)
	if own := w.now(t); own.PullRequest != 0 || own.State != work.StateNeedsHuman {
		t.Fatalf("own work after the pull request was closed = %+v", own)
	}
}

func TestFailingCIOnAPersonsPullRequestStaysWithThem(t *testing.T) {
	ctx := context.Background()
	w := startOwnWork(t, true)
	w.opens(provider.PullRequestSummary{})
	w.forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure})
	w.watch.Reconcile(ctx)

	w.reads(t, "approve")

	if got := itemState(t, w.own.WorkItemID); got != "needs_human" {
		t.Fatalf("state = %q, want needs_human", got)
	}
	var message string
	if err := testPool.QueryRow(ctx, `SELECT detail->>'reason' FROM audit_log WHERE work_item_id = $1 AND action = 'work_item.needs_human' ORDER BY id DESC LIMIT 1`, w.own.WorkItemID).Scan(&message); err != nil ||
		!strings.Contains(message, "whoever opened it can finish it") {
		t.Errorf("reason = %q, %v", message, err)
	}
	if n, _ := testStore.PendingRuns(ctx, "silver", "builder"); n != 0 {
		t.Fatal("failing CI opened a fix round on a person's branch")
	}
}

func TestADraftIsFoundAndReadOnceItIsReady(t *testing.T) {
	ctx := context.Background()
	w := startOwnWork(t, true)
	w.opens(provider.PullRequestSummary{Draft: true})

	w.watch.Reconcile(ctx)

	if own := w.now(t); own.PullRequest != 1 || own.State != work.StateAwaitingReview {
		t.Fatalf("own work with a draft = %+v", own)
	}
	w.forge.pulls[0].Draft = false
	w.watch.Reconcile(ctx)
	if own := w.now(t); own.State != work.StateQueued {
		t.Fatalf("own work once the draft is ready = %+v", own)
	}
}

func TestOwnWorkIsNotReadUnlessAskedFor(t *testing.T) {
	ctx := context.Background()
	w := startOwnWork(t, false)
	w.opens(provider.PullRequestSummary{})

	w.watch.Reconcile(ctx)
	lists := w.forge.lists
	w.watch.Reconcile(ctx)

	if own := w.now(t); own.State != work.StateAwaitingReview || own.ReviewRequestedAt != nil {
		t.Fatalf("own work = %+v, want it to wait without a review", own)
	}
	if w.forge.lists != lists {
		t.Error("the forge is asked again although nothing waits for a pull request")
	}
	w.forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure})
	w.reviews.Reconcile(ctx)
	if got := itemState(t, w.own.WorkItemID); got != "awaiting_review" {
		t.Fatalf("failing CI moved work no agent works on to %q", got)
	}
}

func TestAPullRequestFromElsewhereIsNotTaken(t *testing.T) {
	ctx := context.Background()
	w := startOwnWork(t, true)
	w.opens(provider.PullRequestSummary{FromFork: true})
	w.forge.pulls = append(w.forge.pulls, provider.PullRequestSummary{Number: 2, HeadBranch: "something-else"})

	w.watch.Reconcile(ctx)

	if own := w.now(t); own.PullRequest != 0 {
		t.Fatalf("own work = %+v, want neither the fork nor another branch taken", own)
	}
	take := func(person string, number int) error {
		_, err := w.watch.Take(ctx, w.own.WorkItemID, nil, person, "operator:workbench:"+person, number)
		return err
	}
	if err := take("robin", 1); !errors.Is(err, ErrPullRequestElsewhere) {
		t.Errorf("a pull request from a fork: %v", err)
	}
	if err := take("robin", 3); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("a number that does not exist: %v", err)
	}
	if err := take("sam", 2); !errors.Is(err, store.ErrAnotherPersonsWork) {
		t.Errorf("a colleague named the pull request: %v", err)
	}
	if err := take("robin", 2); err != nil {
		t.Fatalf("the person named their pull request: %v", err)
	}
	if own := w.now(t); own.PullRequest != 2 || own.Branch != "something-else" {
		t.Fatalf("own work = %+v, want the pull request they named and its branch", own)
	}
}

func TestATeamGoesOnWithThePersonsBranch(t *testing.T) {
	ctx := context.Background()
	w := startOwnWork(t, false)
	w.opens(provider.PullRequestSummary{})
	w.watch.Reconcile(ctx)

	if _, err := testStore.HandOverOwnWork(ctx, store.OwnWorkCommand{WorkItemID: w.own.WorkItemID, Person: "robin", AuditActor: "operator:workbench:robin", BudgetUSD: 5}); err != nil {
		t.Fatal(err)
	}
	w.watch.Start(ctx, w.own.WorkItemID)

	run, err := testStore.ClaimRole(ctx, "silver", "builder", time.Minute, 2)
	if err != nil || run == nil || run.Branch != w.own.Branch || run.Item.OwnWork {
		t.Fatalf("builder = %+v, %v; want a writer on the person's branch", run, err)
	}
}

func TestWorkGivenToPloegDuringAReviewStartsAfterIt(t *testing.T) {
	ctx := context.Background()
	w := startOwnWork(t, true)
	w.opens(provider.PullRequestSummary{})
	w.watch.Reconcile(ctx)
	if _, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: "624", Team: "silver", Title: "Sort orders by date",
		Target: &work.Target{Forge: "webgrip", Owner: "o", Repo: "r", BaseBranch: "main"}}); err != nil {
		t.Fatal(err)
	}

	w.reads(t, "approve")

	live, err := testStore.LiveShiftForItem(ctx, w.own.WorkItemID)
	if err != nil || live == nil || live.OwnWork {
		t.Fatalf("live shift = %+v, %v; want the Team's own", live, err)
	}
	if n, _ := testStore.PendingRuns(ctx, "silver", "builder"); n != 1 {
		t.Fatalf("pending builders = %d, want 1", n)
	}
}

func TestATeamThatOnlyWritesCannotReview(t *testing.T) {
	ctx := context.Background()
	w := startOwnWork(t, true)
	writers := readerPlan()["silver"]
	writers.Rounds = writers.Rounds[:1]
	only := newEngine(plan.Plans{"silver": writers})
	if only.CanReview("silver") || !w.engine.CanReview("silver") {
		t.Fatal("only a Team with a reading Role can review")
	}
	w.watch.Engine = only
	w.opens(provider.PullRequestSummary{})

	w.watch.Reconcile(ctx)

	if own := w.now(t); own.State != work.StateAwaitingReview || own.ReviewRequestedAt != nil {
		t.Fatalf("own work = %+v, want it to wait without a review", own)
	}
}
