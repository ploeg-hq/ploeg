package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func waitingWriterOn(t *testing.T, externalID, repo, branch string) (shift int64) {
	t.Helper()
	ctx := context.Background()
	id, _, err := testStore.IngestAssigned(ctx, work.WorkItem{Provider: "vikunja", ExternalID: externalID, Team: "silver", Title: "t",
		Target: &work.Target{Forge: "gitlab", Owner: "acme", Repo: repo, BaseBranch: "main"}})
	if err != nil {
		t.Fatal(err)
	}
	shift, err = testStore.OpenShift(ctx, id, "silver", branch, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.OpenRound(ctx, shift, 0, []Role{{Name: "builder", Writes: true, Cap: 1}}); err != nil {
		t.Fatal(err)
	}
	return shift
}

func TestAWriterWaitsForTheOtherRunOnItsBranch(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	waitingWriterOn(t, "rework", "webshop", "agent/vik-20")
	waitingWriterOn(t, "rebase", "webshop", "agent/vik-20")
	waitingWriterOn(t, "other branch", "webshop", "agent/vik-21")
	waitingWriterOn(t, "other repository", "warehouse", "agent/vik-20")

	first, err := testStore.ClaimRole(ctx, "silver", "builder", time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}
	if first.Item.ExternalID != "rework" {
		t.Fatalf("setup: claimed %q first, want the oldest", first.Item.ExternalID)
	}
	for _, want := range []string{"other branch", "other repository"} {
		if got := nextBuilds(t); got != want {
			t.Fatalf("claimed %q while the branch is being written, want %q", got, want)
		}
	}
	if run, err := testStore.ClaimRole(ctx, "silver", "builder", time.Minute, 1); !errors.Is(err, ErrNoWork) {
		t.Fatalf("a second writer on the branch = %+v, %v; want no work until the first ends", run, err)
	}

	if _, err := testStore.ReportOutcome(ctx, first.RunToken, Report(work.OutcomePRUpdated, "done", "", nil, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if got := nextBuilds(t); got != "rebase" {
		t.Fatalf("claimed %q after the first writer ended, want the one that waited", got)
	}
}

func TestTwoClaimsAtOnceDoNotBothGetTheBranch(t *testing.T) {
	resetTables(t)
	waitingWriterOn(t, "rework", "webshop", "agent/vik-20")
	waitingWriterOn(t, "rebase", "webshop", "agent/vik-20")

	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := testStore.ClaimRole(context.Background(), "silver", "builder", time.Minute, 1)
			results <- err
		}()
	}

	claimed := 0
	for range 2 {
		if err := <-results; err == nil {
			claimed++
		} else if !errors.Is(err, ErrNoWork) {
			t.Fatal(err)
		}
	}
	if claimed != 1 || liveLeases(t) != 1 {
		t.Fatalf("%d claims succeeded with %d Leases, want one writer on the branch", claimed, liveLeases(t))
	}
}
