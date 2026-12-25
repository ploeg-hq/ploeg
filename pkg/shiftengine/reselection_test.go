package shiftengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
)

type everyRoleRuns store.RoleSelection

func (e everyRoleRuns) RoleSelection(string, string) store.RoleSelection {
	return store.RoleSelection(e)
}

func runsOn(harness, model string) everyRoleRuns {
	return everyRoleRuns{Harnesses: []string{harness}, DefaultHarness: harness, Models: []string{model}, DefaultModel: model}
}

func TestATicketThatWaitedWhileItsTeamMovedToAnotherHarnessStillStarts(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e := newEngine(nil)
	e.Uniform = true
	e.Selections = runsOn("exec", "small")
	id, item := ingest(t, "silver", "moved")
	if err := e.EnsureShift(ctx, id, item); err != nil {
		t.Fatal(err)
	}

	e.Selections = runsOn("openhands", "large")
	if _, err := testStore.ClaimRoleFor(ctx, "silver", "", "openhands", time.Minute, 1, 0); !errors.Is(err, store.ErrNoWork) {
		t.Fatalf("claim before the sweep = %v, want ErrNoWork: the Run still stores the old Harness", err)
	}
	e.EvaluateAll(ctx)
	run, err := testStore.ClaimRoleFor(ctx, "silver", "", "openhands", time.Minute, 1, 0)
	if err != nil || run.Item.ExternalID != item.ExternalID || run.Model != "large" {
		t.Fatalf("claim after the sweep = %+v, %v; want ticket %s on model large", run, err, item.ExternalID)
	}
}
