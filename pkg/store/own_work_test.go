package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func ownTarget() *work.Target {
	return &work.Target{Forge: "forgejo", Owner: "acme", Repo: "orders", BaseBranch: "main"}
}

func ownTicket(externalID string) StartOwnWork {
	return StartOwnWork{Consumer: "workbench", RequestID: "start-" + externalID, Person: "robin", AuditActor: "operator:workbench:robin", BudgetUSD: 5,
		Item: work.WorkItem{Provider: "vikunja", ExternalID: externalID, Team: "silver", Title: "Sort orders by date", Target: ownTarget()}}
}

func startOwn(t *testing.T, in StartOwnWork) OwnWork {
	t.Helper()
	own, err := testStore.StartOwnWork(context.Background(), in)
	if err != nil {
		t.Fatalf("StartOwnWork: %v", err)
	}
	return own
}

func bindOwn(t *testing.T, own OwnWork, number int) OwnWork {
	t.Helper()
	bound, changed, err := testStore.BindOwnPullRequest(context.Background(), own.WorkItemID, nil, "", OwnWorkActor, OwnPullRequest{
		Forge: "forgejo", Number: number, URL: "https://git.example/acme/orders/pulls/7", Title: "Sort orders", Author: "robin", HeadBranch: own.Branch, HeadSHA: "c1"})
	if err != nil || !changed {
		t.Fatalf("BindOwnPullRequest: changed %v, err %v", changed, err)
	}
	return bound
}

func ownItem(t *testing.T, id int64) work.WorkItem {
	t.Helper()
	item, err := testStore.WorkItem(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestOwnWorkOnATicketPloegNeverGotStartsNoAgent(t *testing.T) {
	ctx := context.Background()
	resetTables(t)

	own := startOwn(t, ownTicket("624"))

	if !own.Created || own.Replayed || own.State != work.StateNeedsHuman || own.Branch != "own/vik-624-sort-orders-by-date" {
		t.Fatalf("own work = %+v, want a new Work Item on a branch named after the ticket", own)
	}
	item := ownItem(t, own.WorkItemID)
	if !item.OwnWork || item.Origin != work.OriginOperator || item.SourceBranch != own.Branch || item.Target == nil || *item.Target != *ownTarget() {
		t.Fatalf("work item = %+v", item)
	}
	var person, proof string
	if err := testStore.pool.QueryRow(ctx, `SELECT acts_for, acts_for_proof FROM work_items WHERE id = $1`, own.WorkItemID).Scan(&person, &proof); err != nil || person != "robin" || proof != "asserted" {
		t.Fatalf("acts for %q (%s), %v", person, proof, err)
	}
	if ids, err := testStore.QueuedWithoutShift(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("queued work items = %v, %v; want none", ids, err)
	}
}

func TestOwnWorkIsStartedOnce(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	first := startOwn(t, ownTicket("624"))

	if again := startOwn(t, ownTicket("624")); !again.Replayed || again.WorkItemID != first.WorkItemID {
		t.Fatalf("the same request answered %+v", again)
	}
	other := ownTicket("624")
	other.RequestID = "a-second-click"
	if again := startOwn(t, other); !again.Replayed || again.WorkItemID != first.WorkItemID || again.Branch != first.Branch {
		t.Fatalf("a second click answered %+v", again)
	}
	changed := ownTicket("625")
	changed.RequestID = "start-624"
	if _, err := testStore.StartOwnWork(ctx, changed); !errors.Is(err, ErrRequestConflict) {
		t.Fatalf("a request id used for other work: %v", err)
	}
	colleague := ownTicket("624")
	colleague.RequestID, colleague.Person = "colleague", "sam"
	if _, err := testStore.StartOwnWork(ctx, colleague); !errors.Is(err, ErrAnotherPersonsWork) {
		t.Fatalf("a colleague started the same work: %v", err)
	}
}

func TestOwnWorkWithoutATicket(t *testing.T) {
	resetTables(t)
	in := ownTicket("")
	in.RequestID, in.Item.Provider, in.Item.ExternalID, in.Item.Description = "idea", "", "", "Newest first."

	own := startOwn(t, in)

	item := ownItem(t, own.WorkItemID)
	if item.Provider != work.ProviderManual || item.Description != "Newest first." || own.Branch != "own/work-item-"+item.ID+"-sort-orders-by-date" {
		t.Fatalf("work item %+v on branch %q", item, own.Branch)
	}
}

func TestOwnWorkOnWorkPloegHas(t *testing.T) {
	ctx := context.Background()
	for state, want := range map[string]error{"queued": ErrPloegWorksOnIt, "active": ErrPloegWorksOnIt, "awaiting_review": ErrAwaitsReview,
		"needs_human": nil, "stale": nil, "withdrawn": nil, "done": nil} {
		t.Run(state, func(t *testing.T) {
			resetTables(t)
			id, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: "624", Team: "silver", Title: "Sort orders by date", Target: ownTarget()})
			if err != nil {
				t.Fatal(err)
			}
			forceItemState(t, id, state, 3)

			own, err := testStore.StartOwnWork(ctx, StartOwnWork{Consumer: "workbench", RequestID: "r", Person: "robin", AuditActor: "operator:workbench:robin", WorkItemID: id})

			if !errors.Is(err, want) {
				t.Fatalf("err = %v, want %v", err, want)
			}
			if want == nil && (own.WorkItemID != id || own.Created || own.State != work.StateNeedsHuman) {
				t.Fatalf("own work = %+v", own)
			}
		})
	}
	if _, err := testStore.StartOwnWork(ctx, StartOwnWork{Consumer: "workbench", RequestID: "elsewhere", Person: "robin", WorkItemID: 1, Teams: []string{"gold"}}); !errors.Is(err, ErrWorkItemNotFound) {
		t.Fatalf("a Work Item outside the consumer's teams: %v", err)
	}
}

func TestOwnWorkGoesOnWithTheBranchAnAgentDeliveredOn(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	id, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: "624", Team: "silver", Title: "Sort orders by date", Target: ownTarget()})
	if err != nil {
		t.Fatal(err)
	}
	shift, err := testStore.OpenShift(ctx, id, "silver", "ploeg/vik-624", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.pool.Exec(ctx, `INSERT INTO agent_runs (work_item_id, shift_id, team, role, round, writes, run_token, state, outcome, finished_at)
		VALUES ($1, $2, 'silver', 'builder', 1, true, 'token-own', 'finished', 'pr_opened', now())`, id, shift); err != nil {
		t.Fatal(err)
	}
	if _, _, err := testStore.CloseShiftAndSettle(ctx, shift, 0, "plan exhausted", work.StateNeedsHuman, "stopped"); err != nil {
		t.Fatal(err)
	}

	own := startOwn(t, ownTicket("624"))

	if own.WorkItemID != id || own.Branch != "ploeg/vik-624" {
		t.Fatalf("own work = %+v, want the agent's branch", own)
	}
}

func TestWorkTakenBackFromAgentsGoesOnWithItsBranch(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	first := ownTicket("624")
	first.Branch = "robin/dates"
	own := startOwn(t, first)
	if _, err := testStore.HandOverOwnWork(ctx, OwnWorkCommand{WorkItemID: own.WorkItemID, Person: "robin", AuditActor: "operator:workbench:robin", BudgetUSD: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.pool.Exec(ctx, `UPDATE work_items SET state = 'needs_human' WHERE id = $1`, own.WorkItemID); err != nil {
		t.Fatal(err)
	}
	again := ownTicket("624")
	again.RequestID = "again"

	if back := startOwn(t, again); back.WorkItemID != own.WorkItemID || back.Branch != "robin/dates" {
		t.Fatalf("own work = %+v, want the branch it was on", back)
	}
}

func TestOwnPullRequestWaitsForReviewAndMerge(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	own := startOwn(t, ownTicket("624"))
	waiting, err := testStore.OwnWorkToWatch(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].WorkItemID != own.WorkItemID || waiting[0].Target.Repo != "orders" {
		t.Fatalf("own work to watch = %+v, %v", waiting, err)
	}

	own = bindOwn(t, own, 7)

	if own.State != work.StateAwaitingReview || own.PullRequest != 7 {
		t.Fatalf("own work = %+v", own)
	}
	if waiting, _ := testStore.OwnWorkToWatch(ctx); len(waiting) != 0 {
		t.Fatalf("still watched: %+v", waiting)
	}
	watched, err := testStore.ReviewWatched(ctx)
	if err != nil || len(watched) != 1 || !watched[0].OwnWork || watched[0].SourcePR != 7 || watched[0].CIParked || watched[0].SourceURL == "" {
		t.Fatalf("review watch = %+v, %v", watched, err)
	}
	if moved, err := testStore.SettleReview(ctx, own.WorkItemID, work.StateDone, "merged"); err != nil || !moved {
		t.Fatalf("SettleReview: %v, %v", moved, err)
	}
	if got, _ := itemStateAttempts(t, own.WorkItemID); got != "done" {
		t.Fatalf("state = %s", got)
	}
}

func TestAClosedOwnPullRequestMakesRoomForTheNext(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	own := bindOwn(t, startOwn(t, ownTicket("624")), 7)
	forceItemState(t, own.WorkItemID, "needs_human", 0)

	if moved, err := testStore.SettleReview(ctx, own.WorkItemID, work.StateNeedsHuman, "closed"); err != nil || !moved {
		t.Fatalf("SettleReview: %v, %v", moved, err)
	}

	own, err := testStore.OwnWork(ctx, own.WorkItemID)
	if err != nil || own.PullRequest != 0 || !own.Active() || ownItem(t, own.WorkItemID).SourcePR != 0 {
		t.Fatalf("own work = %+v, %v", own, err)
	}
	if again := bindOwn(t, own, 9); again.PullRequest != 9 {
		t.Fatalf("the next pull request was not taken: %+v", again)
	}
}

func TestAPullRequestOfAnotherWorkItemIsNotTaken(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	bindOwn(t, startOwn(t, ownTicket("624")), 7)
	other := startOwn(t, ownTicket("625"))

	_, _, err := testStore.BindOwnPullRequest(ctx, other.WorkItemID, nil, "robin", "operator:workbench:robin", OwnPullRequest{Forge: "forgejo", Number: 7, HeadBranch: "x"})

	if !errors.Is(err, ErrPullRequestTaken) {
		t.Fatalf("err = %v, want ErrPullRequestTaken", err)
	}
	if _, _, err := testStore.BindOwnPullRequest(ctx, other.WorkItemID, nil, "sam", "operator:workbench:sam", OwnPullRequest{Forge: "forgejo", Number: 8, HeadBranch: "x"}); !errors.Is(err, ErrAnotherPersonsWork) {
		t.Fatalf("a colleague named the pull request: %v", err)
	}
}

func TestAReviewOfOwnWorkOpensAShiftThatOnlyReads(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	own := startOwn(t, ownTicket("624"))
	cmd := OwnWorkCommand{WorkItemID: own.WorkItemID, Person: "robin", AuditActor: "operator:workbench:robin", BudgetUSD: 0.5}
	if _, err := testStore.RequestOwnReview(ctx, cmd); !errors.Is(err, ErrNoOwnPullRequest) {
		t.Fatalf("a review without a pull request: %v", err)
	}
	bindOwn(t, own, 7)
	colleague := cmd
	colleague.Person = "sam"
	if _, err := testStore.RequestOwnReview(ctx, colleague); !errors.Is(err, ErrAnotherPersonsWork) {
		t.Fatalf("a colleague asked for the review: %v", err)
	}

	asked, err := testStore.RequestOwnReview(ctx, cmd)
	if err != nil || asked.State != work.StateQueued || asked.ReviewRequestedAt == nil {
		t.Fatalf("RequestOwnReview = %+v, %v", asked, err)
	}
	if _, err := testStore.RequestOwnReview(ctx, cmd); !errors.Is(err, ErrOwnReviewRunning) {
		t.Fatalf("a second request: %v", err)
	}

	shift, err := testStore.OpenShift(ctx, own.WorkItemID, "silver", own.Branch, 2)
	if err != nil {
		t.Fatal(err)
	}
	live, err := testStore.LiveShiftForItem(ctx, own.WorkItemID)
	if err != nil || live == nil || !live.OwnWork || !live.ReadsOnly() {
		t.Fatalf("live shift = %+v, %v", live, err)
	}
	if owner, found, err := testStore.FindBranchOwner(ctx, "acme/orders", own.Branch); err != nil || !found || !owner.OwnWork {
		t.Fatalf("branch owner = %+v, %v, %v", owner, found, err)
	}
	delivered, err := testStore.InheritedDelivery(ctx, shift)
	if err != nil || len(delivered) != 1 || delivered[0].Round != 0 || !delivered[0].Writes || delivered[0].Delivery.Number != 7 {
		t.Fatalf("delivery = %+v, %v", delivered, err)
	}
	ledger, err := testStore.Ledger(ctx, shift)
	if err != nil || ledger.Budget != 0.5 {
		t.Fatalf("pool = %+v, %v; want what the person allowed", ledger, err)
	}
}

func TestHandingOwnWorkOverGivesItToTheTeam(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		pullRequest int
		branch      string
	}{
		"with a pull request":    {7, "own/vik-624-sort-orders-by-date"},
		"without a pull request": {0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			resetTables(t)
			own := startOwn(t, ownTicket("624"))
			if c.pullRequest != 0 {
				bindOwn(t, own, c.pullRequest)
			}

			given, err := testStore.HandOverOwnWork(ctx, OwnWorkCommand{WorkItemID: own.WorkItemID, Person: "robin", AuditActor: "operator:workbench:robin", BudgetUSD: 3})

			if err != nil || given.State != work.StateQueued || given.Active() {
				t.Fatalf("HandOverOwnWork = %+v, %v", given, err)
			}
			item := ownItem(t, own.WorkItemID)
			if item.OwnWork || item.SourceBranch != c.branch {
				t.Fatalf("work item = %+v, want branch %q", item, c.branch)
			}
			if _, err := testStore.RequestOwnReview(ctx, OwnWorkCommand{WorkItemID: own.WorkItemID, Person: "robin"}); !errors.Is(err, ErrNotOwnWork) {
				t.Fatalf("own work after the hand-over: %v", err)
			}
		})
	}
}

func TestAnAssignmentEndsOwnWork(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	own := startOwn(t, ownTicket("624"))

	id, state, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: "624", Team: "silver", Title: "Sort orders by date", Target: ownTarget()})

	if err != nil || id != own.WorkItemID || state != work.StateQueued {
		t.Fatalf("IngestAssigned = %d, %s, %v", id, state, err)
	}
	if ownItem(t, id).OwnWork {
		t.Fatal("the person still does it")
	}
	shift, err := testStore.OpenShift(ctx, id, "silver", "ploeg/vik-624", 2)
	if err != nil {
		t.Fatal(err)
	}
	if ledger, err := testStore.Ledger(ctx, shift); err != nil || ledger.Budget != 2 {
		t.Fatalf("pool = %+v, %v; want the Team's own", ledger, err)
	}
}

func TestAnAssignmentDuringAReviewStartsTheTeamAfterIt(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	own := bindOwn(t, startOwn(t, ownTicket("624")), 7)
	if _, err := testStore.RequestOwnReview(ctx, OwnWorkCommand{WorkItemID: own.WorkItemID, Person: "robin"}); err != nil {
		t.Fatal(err)
	}
	shift, err := testStore.OpenShift(ctx, own.WorkItemID, "silver", own.Branch, 1)
	if err != nil {
		t.Fatal(err)
	}
	forceItemState(t, own.WorkItemID, "active", 0)
	if _, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: "624", Team: "silver", Title: "Sort orders by date", Target: ownTarget()}); err != nil {
		t.Fatal(err)
	}
	if live, _ := testStore.LiveShiftForItem(ctx, own.WorkItemID); live == nil || !live.OwnWork {
		t.Fatalf("the review lost its Shift: %+v", live)
	}
	if _, _, err := testStore.CloseShiftAndSettle(ctx, shift, 0, "approved", work.StateAwaitingReview, ""); err != nil {
		t.Fatal(err)
	}

	queued, err := testStore.QueueHandedOver(ctx, own.WorkItemID, shift)

	if err != nil || !queued {
		t.Fatalf("QueueHandedOver = %v, %v", queued, err)
	}
	if again, err := testStore.QueueHandedOver(ctx, own.WorkItemID, shift); err != nil || again {
		t.Fatalf("queued twice: %v, %v", again, err)
	}
}

func TestOwnWorkEndsWhenItsPersonSaysSo(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	own := startOwn(t, ownTicket("624"))
	if _, err := testStore.RequeueWorkItem(ctx, RequeueRequest{WorkItemID: own.WorkItemID, Team: "silver", Actor: "operator:workbench:robin", Command: RequeueCommand{FromRound: 1}}); !errors.Is(err, ErrOwnWork) {
		t.Fatalf("a requeue of own work: %v", err)
	}
	if wd, err := testStore.WithdrawWorkItem(ctx, own.WorkItemID, nil, "webhook:vikunja", CloseReasonWithdrawnUnassigned); err != nil || wd.Withdrawn {
		t.Fatalf("taking Ploeg off the task stopped the person: %+v, %v", wd, err)
	}

	wd, err := testStore.WithdrawWorkItem(ctx, own.WorkItemID, nil, "operator:workbench:robin", CloseReasonWithdrawnByOperator)
	if err != nil || !wd.Withdrawn || !wd.OwnWork {
		t.Fatalf("cancel = %+v, %v", wd, err)
	}

	again := ownTicket("624")
	again.RequestID = "once-more"
	if own := startOwn(t, again); own.State != work.StateNeedsHuman || own.Replayed {
		t.Fatalf("starting again = %+v", own)
	}
	done, err := testStore.FinishOwnWork(ctx, OwnWorkCommand{WorkItemID: own.WorkItemID, Person: "robin", AuditActor: "operator:workbench:robin"})
	if err != nil || done.State != work.StateDone || done.Replayed {
		t.Fatalf("FinishOwnWork = %+v, %v", done, err)
	}
	if again, err := testStore.FinishOwnWork(ctx, OwnWorkCommand{WorkItemID: own.WorkItemID, Person: "robin"}); err != nil || !again.Replayed {
		t.Fatalf("finishing twice = %+v, %v", again, err)
	}
}

func TestATaskAPersonClosedAfterDoingItIsDone(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	own := startOwn(t, ownTicket("624"))
	if given, err := testStore.GivenToPloegAfter(ctx, own.WorkItemID, time.Now().Add(-time.Hour)); err != nil || !given {
		t.Fatalf("starting own work on a task closed before = %v, %v; want it kept", given, err)
	}

	settled, err := testStore.SettleClosedInTracker(ctx, own.WorkItemID, "webhook:vikunja")

	if err != nil || !settled.Withdrawn || settled.State != work.StateDone {
		t.Fatalf("settled = %+v, %v", settled, err)
	}
}

func TestOperatorItemShowsOwnWork(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	own := startOwn(t, ownTicket("624"))
	detail, err := testStore.OperatorItem(ctx, own.WorkItemID, nil)
	if err != nil || detail.Item.OwnWork == nil || detail.Item.OwnWork.By != "robin" || detail.Item.OwnWork.PullRequest != nil || detail.Item.PullRequest != nil {
		t.Fatalf("detail = %+v, %v", detail.Item.OwnWork, err)
	}

	bindOwn(t, own, 7)

	items, _, err := testStore.OperatorItems(ctx, OperatorFilter{Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %v, %v", items, err)
	}
	item := items[0]
	if item.OwnWork.PullRequest == nil || item.OwnWork.PullRequest.Number != 7 || item.PullRequest == nil || item.PullRequest.URL != "https://git.example/acme/orders/pulls/7" {
		t.Fatalf("item = %+v / %+v", item.OwnWork, item.PullRequest)
	}
}
