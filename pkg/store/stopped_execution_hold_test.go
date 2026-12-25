package store

import (
	"context"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/spendcap"
)

func managedExecutionFixture(t *testing.T, session string) OperatorExecution {
	t.Helper()
	ctx := context.Background()
	input := operatorExecutionInput(session)
	input.Demo = false
	e, _, err := testStore.AdmitOperatorExecution(ctx, "workbench", "alice", input, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := testStore.ReserveLLMAccount(ctx, LLMAccount{RunToken: e.RunToken, Alias: "ploeg-" + e.RunToken[:12], Authorized: 2, Models: []string{"model"}, TTLSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	e = operatorCommandFixture(t, e, session+"-start", "start")
	if _, err := testStore.BeginOperatorLLMMint(ctx, e.RunToken, e.ID, e.Generation); err != nil {
		t.Fatal(err)
	}
	if err := testStore.RecordOperatorLLMIssued(ctx, e.RunToken, "key-"+session, e.ID, e.Generation); err != nil {
		t.Fatal(err)
	}
	return e
}

func expireExecution(t *testing.T, e OperatorExecution) {
	t.Helper()
	mustExec(t, `UPDATE operator_executions SET expires_at=now()-interval '10 minutes' WHERE id=$1`, e.ID)
	mustExec(t, `UPDATE agent_runs SET expires_at=now()-interval '10 minutes' WHERE id=$1`, e.RunID)
	mustExec(t, `UPDATE leases SET expires_at=now()-interval '10 minutes' WHERE work_item_id=$1`, e.WorkItemID)
	if expired, err := testStore.ExpireOperatorExecutions(context.Background()); err != nil || len(expired) != 1 {
		t.Fatalf("expiry: %+v %v", expired, err)
	}
}

func teamHeldUSD(t *testing.T) float64 {
	t.Helper()
	spends, err := testStore.TeamPeriodSpends(context.Background())
	if err != nil || len(spends) != 1 {
		t.Fatalf("team spend: %+v %v", spends, err)
	}
	return spends[0].HeldUSD
}

func TestAStoppedExecutionReturnsItsHoldToTheTeamOnceItsKeyIsBlocked(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	withSpendCaps(t, spendcap.Caps{"silver": {USD: 5, Period: spendcap.Day}}, time.Now())
	e := managedExecutionFixture(t, "lost-machine")
	if _, ok := unsettledByToken(t, 0)[e.RunToken]; ok {
		t.Fatal("a running execution was offered for settlement")
	}
	expireExecution(t, e)
	if _, ok := unsettledByToken(t, 0)[e.RunToken]; ok {
		t.Fatal("an execution whose key may still pay was offered for settlement")
	}
	spend := 0.25
	if err := testStore.RecordLLMBlocked(ctx, e.RunToken, &spend); err != nil {
		t.Fatal(err)
	}
	if held := teamHeldUSD(t); held != 2 {
		t.Fatalf("held before settlement: %v", held)
	}
	if _, ok := unsettledByToken(t, time.Hour)[e.RunToken]; ok {
		t.Fatal("a key blocked just now was offered before its quiet period")
	}
	if a := unsettledByToken(t, 0)[e.RunToken]; a.State != "blocked" || !a.MintBegan {
		t.Fatalf("the stopped execution was not offered for settlement: %+v", a)
	}
	if settled, err := testStore.SettleLLMAccount(ctx, e.RunToken, LLMSettlement{Spend: spend, Evidence: "fixture", CostKnown: true, CorrectionWindow: time.Hour}); err != nil || !settled {
		t.Fatalf("settlement: %t %v", settled, err)
	}
	if held := teamHeldUSD(t); held != 0 {
		t.Fatalf("the stopped execution still holds %v USD of the Team's cap", held)
	}
	if spends, err := testStore.TeamPeriodSpends(ctx); err != nil || spends[0].SettledUSD != spend {
		t.Fatalf("settled spend: %+v %v", spends, err)
	}
	correctable, err := testStore.CorrectableLLMAccounts(ctx, 0, 100)
	if err != nil || len(correctable) != 1 || correctable[0].RunToken != e.RunToken {
		t.Fatalf("a late charge on the stopped execution would be missed: %+v %v", correctable, err)
	}

	current, err := testStore.OperatorExecution(ctx, e.ID, "workbench", "alice")
	if err != nil || current.State != "interrupted" {
		t.Fatalf("settlement moved the execution: %+v %v", current, err)
	}
	requested := operatorCommandFixture(t, current, "cancel", "cancel")
	if _, err := testStore.CommandOperatorExecution(ctx, e.ID, "workbench", "alice", OperatorExecutionCommand{ID: "cancelled", Action: "report", State: "cancelled", StopConfirmed: true, ExpectedRevision: requested.Revision, Generation: requested.Generation}, time.Minute); err != nil {
		t.Fatalf("a settled execution could not be cancelled: %v", err)
	}
	if held := teamHeldUSD(t); held != 0 {
		t.Fatalf("cancelling took the hold again: %v", held)
	}
}

func TestAStoppedExecutionIsNoStuckShiftAndNoForgottenLease(t *testing.T) {
	resetTables(t)
	e := managedExecutionFixture(t, "left-for-the-night")
	expireExecution(t, e)
	mustExec(t, `UPDATE shifts SET opened_at=now()-interval '10 hours' WHERE id=$1`, e.ShiftID)
	mustExec(t, `UPDATE agent_runs SET started_at=now()-interval '10 hours' WHERE id=$1`, e.RunID)
	m, err := testStore.OperationalMetrics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.OpenShifts["silver"] != 1 || m.ShiftIdleSeconds["silver"] != 0 {
		t.Fatalf("a session that waits for a person counted as a stuck Shift: %+v", m)
	}
	if m.ExpiredLeases != 0 || m.LeaseOverdueSeconds != 0 {
		t.Fatalf("a stopped session's Lease counted as one the sweep forgot: count=%d overdue=%v", m.ExpiredLeases, m.LeaseOverdueSeconds)
	}
}

func pausedExecution(t *testing.T, session string) OperatorExecution {
	t.Helper()
	e := operatorCommandFixture(t, managedExecutionFixture(t, session), session+"-pause", "pause")
	e, err := testStore.CommandOperatorExecution(context.Background(), e.ID, "workbench", "alice", OperatorExecutionCommand{ID: session + "-paused", Action: "report", State: "paused", StopConfirmed: true, ExpectedRevision: e.Revision, Generation: e.Generation}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestAPausedExecutionKeepsItsKeyUntilTheKeyHasExpired(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	e := pausedExecution(t, "paused-overnight")
	for _, step := range []struct {
		age     string
		pending int
	}{{"10 seconds", 0}, {"5 minutes 50 seconds", 0}, {"6 minutes 10 seconds", 1}} {
		mustExec(t, `UPDATE agent_runs SET started_at=now()-$2::interval WHERE id=$1`, e.RunID, step.age)
		pending, err := testStore.PendingLLMBlocks(ctx, 0, 100)
		if err != nil || len(pending) != step.pending {
			t.Fatalf("a key of 60 seconds, %s after its Run started: %+v %v", step.age, pending, err)
		}
	}
	if resumed := operatorCommandFixture(t, e, "resume", "resume"); resumed.State != "running" {
		t.Fatalf("resume: %+v", resumed)
	}
	if pending, err := testStore.PendingLLMBlocks(ctx, 0, 100); err != nil || len(pending) != 0 {
		t.Fatalf("the sweep would take the key of an execution that works: %+v %v", pending, err)
	}
}
