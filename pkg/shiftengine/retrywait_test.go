package shiftengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func letTimePass(t *testing.T, d time.Duration) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(), `
		UPDATE agent_runs SET started_at = started_at - $1::interval, finished_at = finished_at - $1::interval
		WHERE state = 'finished'`, d.String()); err != nil {
		t.Fatal(err)
	}
}

func outwaitTheRetry(t *testing.T) {
	t.Helper()
	letTimePass(t, time.Hour)
}

func failOnTheForge(t *testing.T, e *Engine, itemID int64, role string) {
	t.Helper()
	failTheRunFor(t, claim(t, role).RunToken, work.FailureInfraNode, "git clone failed: Could not connect to server")
	evaluate(t, e, itemID)
}

func TestRetryWait_AShortOutageDoesNotBurnTheInfrastructureBudget(t *testing.T) {
	resetTables(t)
	e := newEngine(bronzePlan(10))
	itemID, shiftID := runThroughReaders(t, e, "2701")

	failOnTheForge(t, e, itemID, "builder")
	if n := pendingRuns(t, shiftID, "builder"); n != 1 {
		t.Fatalf("pending builders after the first failure = %d, want an immediate retry", n)
	}

	for i, wait := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, time.Hour} {
		failOnTheForge(t, e, itemID, "builder")
		letTimePass(t, wait-10*time.Second)
		e.EvaluateAll(context.Background())
		if n := pendingRuns(t, shiftID, "builder"); n != 0 {
			t.Fatalf("failure %d: a builder was pending before %s had passed", i+2, wait)
		}
		letTimePass(t, 10*time.Second)
		e.EvaluateAll(context.Background())
		if n := pendingRuns(t, shiftID, "builder"); n != 1 {
			t.Fatalf("failure %d: pending builders = %d after %s, want the next attempt", i+2, n, wait)
		}
	}

	if _, closed, reason := shiftRow(t, shiftID); closed {
		t.Fatalf("the Shift closed (%q) while the infrastructure budget was not spent", reason)
	}
	if got := itemState(t, itemID); got != string(work.StateActive) {
		t.Errorf("item state = %q, want active: nobody has to do anything", got)
	}
}

func TestRetryWait_AnAgentFailureIsRetriedAtOnceEvenAfterAnOutage(t *testing.T) {
	resetTables(t)
	e := newEngine(bronzePlan(10))
	itemID, shiftID := runThroughReaders(t, e, "2702")

	failOnTheForge(t, e, itemID, "builder")
	failOnTheForge(t, e, itemID, "builder")
	outwaitTheRetry(t)
	evaluate(t, e, itemID)
	failWith(t, claim(t, "builder"), work.FailureAgentError)
	evaluate(t, e, itemID)

	if n := pendingRuns(t, shiftID, "builder"); n != 1 {
		t.Fatalf("pending builders = %d, want an immediate retry: the last failure was the agent's own", n)
	}
}

func TestRetryWait_SweepsDuringTheWaitLeaveThePullRequestAlone(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e := newEngine(twoReviewerPlan(10))
	forge := &fakeForge{}
	e.Forges = map[string]provider.ForgeProvider{"webgrip": forge}
	e.UsageReport = true
	itemID, _, err := testStore.IngestAssigned(ctx, work.WorkItem{
		Provider: "vikunja", ExternalID: "2703", Team: "bronze", Title: "t",
		Target: &work.Target{Forge: "webgrip", Owner: "o", Repo: "r", BaseBranch: "main"},
	})
	if err != nil {
		t.Fatal(err)
	}
	item, err := testStore.WorkItem(ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureShift(ctx, itemID, item); err != nil {
		t.Fatal(err)
	}
	writerOpensThePullRequest(t, e, itemID)

	if _, err := testStore.ReportOutcome(ctx, claim(t, "tests").RunToken,
		store.Report(work.OutcomeNoChangeNeeded, "read it", "", nil, nil, nil).WithFindings("one finding")); err != nil {
		t.Fatal(err)
	}
	failOnTheForge(t, e, itemID, "reviewer")
	failOnTheForge(t, e, itemID, "reviewer")
	seen := forge.listCalls
	for range 5 {
		e.EvaluateAll(ctx)
	}

	if seen == 0 || forge.listCalls != seen {
		t.Errorf("five sweeps during the wait read the pull request %d times after %d reads, want none", forge.listCalls-seen, seen)
	}
	if got := len(forge.commentsContaining("one finding")); got != 1 {
		t.Errorf("comments with the finding = %d, want 1: it does not wait for the other reviewer", got)
	}
}

func TestRetryWait_TheCloseReasonNamesWhatTheLastRunHit(t *testing.T) {
	resetTables(t)
	e, tracker := trackedEngine(bronzePlan(10))
	itemID, _ := runThroughReaders(t, e, "2704")

	for range store.MaxInfraFailures {
		failOnTheForge(t, e, itemID, "builder")
		outwaitTheRetry(t)
		evaluate(t, e, itemID)
	}

	if got := itemState(t, itemID); got != string(work.StateNeedsHuman) {
		t.Fatalf("item state = %q, want needs_human once the infrastructure budget is spent", got)
	}
	body := strings.Join(tracker.comments, "\n")
	for _, want := range []string{"the forge and the model gateway", "git clone failed: Could not connect to server"} {
		if !strings.Contains(body, want) {
			t.Errorf("the tracker comment does not say %q:\n%s", want, body)
		}
	}
}

func TestRetryWait_AMendedConnectionEndsTheWait(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	e := newEngine(bronzePlan(10))
	itemID, shiftID := runThroughReaders(t, e, "2703")
	if _, err := testPool.Exec(ctx, `UPDATE work_items SET target_forge = 'gitlab', target_owner = 'garden', target_repo = 'Storefront', target_base_branch = 'main' WHERE id = $1`, itemID); err != nil {
		t.Fatal(err)
	}
	audit := store.WorkTargetAudit{Actor: "test"}
	broken, _, err := testStore.CreateWorkTarget(ctx, store.NewWorkTarget{Tenant: "default", Key: "garden", Connection: "gl", Forge: "gitlab",
		Repository: "garden/storefront", RepositoryID: "4", Branch: "main", Max: 10}, audit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = testPool.Exec(ctx, "DELETE FROM work_targets") })
	turn := func(to, reason string) {
		t.Helper()
		changed, err := testStore.SetWorkTargetState(ctx, broken.ID, broken, store.WorkTargetStateChange{State: to, InvalidReason: reason}, store.AuditWorkTargetInvalid, audit, nil)
		if err != nil || !changed {
			t.Fatalf("target to %s: changed %v, %v", to, changed, err)
		}
		broken.State, broken.InvalidReason = to, reason
	}

	failOnTheForge(t, e, itemID, "builder")
	failOnTheForge(t, e, itemID, "builder")
	turn(store.WorkTargetInvalid, store.WorkTargetConnectionUnusable)
	e.EvaluateAll(ctx)
	if n := pendingRuns(t, shiftID, "builder"); n != 0 {
		t.Fatalf("pending builders = %d while the connection is broken, want the wait to hold", n)
	}
	turn(store.WorkTargetActive, "")
	e.EvaluateAll(ctx)
	if n := pendingRuns(t, shiftID, "builder"); n != 1 {
		t.Fatalf("pending builders = %d once the connection was mended, want the next attempt at once", n)
	}
	failOnTheForge(t, e, itemID, "builder")
	if n := pendingRuns(t, shiftID, "builder"); n != 0 {
		t.Fatalf("pending builders = %d after it failed again, want the wait back", n)
	}
}
