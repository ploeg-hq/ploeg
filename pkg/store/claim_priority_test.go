package store

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func waitingShift(t *testing.T, externalID string, priority int) work.WorkItem {
	t.Helper()
	ctx := context.Background()
	item := work.WorkItem{Provider: "vikunja", ExternalID: externalID, Team: "silver", Title: "t", Description: "d", Revision: "r1", Priority: priority}
	id, _, err := testStore.IngestAssigned(ctx, item)
	if err != nil {
		t.Fatal(err)
	}
	shift, err := testStore.OpenShift(ctx, id, "silver", "agent/"+externalID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.OpenRound(ctx, shift, 0, []Role{{Name: "builder", Writes: true, Cap: 1}}); err != nil {
		t.Fatal(err)
	}
	return item
}

func nextBuilds(t *testing.T) string {
	t.Helper()
	run, err := testStore.ClaimRole(context.Background(), "silver", "builder", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	return run.Item.ExternalID
}

func TestTheRunOfTheMostUrgentWorkItemIsClaimedFirst(t *testing.T) {
	resetTables(t)
	for i, priority := range []int{0, 3, 3, 5} {
		waitingShift(t, "p"+strconv.Itoa(i), priority)
	}
	for _, want := range []string{"p3", "p1", "p2", "p0"} {
		if got := nextBuilds(t); got != want {
			t.Fatalf("claimed %s, want %s: the highest priority first, then the oldest", got, want)
		}
	}
}

func TestAPriorityChangedOnTheTrackerReordersWaitingRuns(t *testing.T) {
	resetTables(t)
	waitingShift(t, "older", 2)
	raised := waitingShift(t, "raised", 2)
	raised.Priority, raised.Revision = 5, "r2"
	changed, err := testStore.RefreshFromTracker(context.Background(), raised)
	if err != nil || changed {
		t.Fatalf("a changed priority reads as a changed task: %v, %v", changed, err)
	}
	var revision string
	if err := testStore.pool.QueryRow(context.Background(), `SELECT revision FROM work_items WHERE external_id = 'raised'`).Scan(&revision); err != nil || revision != "r1" {
		t.Fatalf("revision = %q, %v; a running agent would be told its task changed", revision, err)
	}
	if got := nextBuilds(t); got != "raised" {
		t.Fatalf("claimed %s, want the Work Item whose priority was raised", got)
	}
}

func TestAPoolTakesTheMostUrgentRunOfItsTeams(t *testing.T) {
	withCleanTeams(t)
	ctx := context.Background()
	mustCreate(t, "docs", 10)
	mustCreate(t, "web", 10)
	for _, run := range []struct {
		team     string
		priority int
	}{{"docs", 2}, {"web", 5}} {
		item, shift := teamSelectionItem(t, run.team, "urgent-"+run.team, "", "")
		mustExec(t, `UPDATE work_items SET priority = $2 WHERE id = $1`, item, run.priority)
		mustExec(t, `INSERT INTO agent_runs (work_item_id, shift_id, team, run_token, role, harness_requested, state) VALUES ($1, $2, $3, $4, 'builder', 'openhands', 'pending')`,
			item, shift, run.team, "urgent-run-"+run.team)
	}
	next, err := testStore.NextPoolRun(ctx, "default", "openhands")
	if err != nil || next.Team != "web" {
		t.Fatalf("NextPoolRun = %+v, %v; want the urgent Work Item's Team", next, err)
	}
}
