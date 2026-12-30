package shiftengine

import (
	"context"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

type checkedForge struct {
	*listingForge
	state provider.CommitState
}

func (f *checkedForge) CommitStatus(_ context.Context, _, sha string) (provider.CommitStatus, bool, error) {
	return provider.CommitStatus{SHA: sha, State: f.state}, f.state != "", nil
}

func readings(t *testing.T) (n int) {
	t.Helper()
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM work_items WHERE origin = 'pull_request'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAQuietRouteWaitsForThePullRequestAndItsChecks(t *testing.T) {
	ctx := context.Background()
	changed := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		after time.Duration
		state provider.CommitState
		want  int
	}{
		"nine minutes after the last change":        {9 * time.Minute, provider.CommitSuccess, 0},
		"ten minutes after it":                      {10 * time.Minute, provider.CommitSuccess, 1},
		"ten minutes after it, without a check":     {10 * time.Minute, "", 1},
		"ten minutes after it, with a red check":    {10 * time.Minute, provider.CommitFailure, 1},
		"while a check runs":                        {59 * time.Minute, provider.CommitPending, 0},
		"when a check still runs after the timeout": {DefaultCIWaitTimeout, provider.CommitPending, 1},
	} {
		t.Run(name, func(t *testing.T) {
			resetTables(t)
			e := newEngine(readerPlan())
			pull := renovatePull()
			pull.UpdatedAt = changed
			forge := &checkedForge{listingForge: &listingForge{fakeForge: &fakeForge{}, pulls: []provider.PullRequestSummary{pull}}, state: c.state}
			w := newReadWatch(forge.listingForge, e)
			w.Forges = map[string]provider.ForgeProvider{"webgrip": forge, "forgejo": forge}
			w.Routes[0].Policy.QuietFor = 10 * time.Minute
			w.Now = func() time.Time { return changed.Add(c.after) }

			w.Consider(ctx, "forgejo", "webgrip/example", pull.Number, pull.Author)
			if n := readings(t); n != 0 {
				t.Fatal("a webhook started a reading on a route that waits for quiet")
			}
			w.Reconcile(ctx)
			if n := readings(t); n != c.want {
				t.Errorf("readings = %d, want %d", n, c.want)
			}
		})
	}
}

func TestAReaderThatLeaksACredentialClosesNobodysPullRequest(t *testing.T) {
	ctx := context.Background()
	resetTables(t)
	e := newEngine(readerPlan())
	listing := &listingForge{fakeForge: &fakeForge{}, pulls: []provider.PullRequestSummary{renovatePull()}}
	closing := &closingForge{fakeForge: listing.fakeForge, open: map[string][]int{"webgrip/example@renovate/opencode": {386}}}
	e.Forges, e.DefaultForge = map[string]provider.ForgeProvider{"webgrip": closing}, "webgrip"
	newReadWatch(listing, e).Reconcile(ctx)
	id, _ := readItem(t)
	for _, role := range []string{"reviewer", "shadow-reviewer"} {
		run, err := testStore.ClaimRole(ctx, "silver", role, time.Minute, 0.4)
		if err != nil {
			t.Fatal(err)
		}
		leakTheRun(t, run.RunToken)
	}
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := itemState(t, id); got != "needs_human" {
		t.Errorf("item state = %q, want needs_human after a leak", got)
	}
	if len(closing.closed) != 0 {
		t.Errorf("closed %v: the author's pull request holds nothing the reader wrote", closing.closed)
	}
}
