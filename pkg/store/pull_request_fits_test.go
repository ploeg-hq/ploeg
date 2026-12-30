package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

var fitHead, nextFitHead = strings.Repeat("a", 40), strings.Repeat("b", 40)

func fitItem(t *testing.T, externalID string) int64 {
	t.Helper()
	id, _, err := testStore.IngestAssigned(context.Background(), work.WorkItem{Provider: "vikunja", ExternalID: externalID, Team: "silver", Title: "t",
		Target: &work.Target{Forge: "acme", Owner: "webgrip", Repo: "example", BaseBranch: "development"}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func deliverFit(t *testing.T, id int64, number int, head string, fit *work.Fit) {
	t.Helper()
	ctx := context.Background()
	shift, err := testStore.OpenShift(ctx, id, "silver", fmt.Sprintf("agent/%d", id), 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.OpenRound(ctx, shift, 0, []Role{{Name: "builder", Writes: true, Cap: 1}}); err != nil {
		t.Fatal(err)
	}
	run, err := testStore.ClaimRole(ctx, "silver", "builder", time.Minute, 1)
	if err != nil || run == nil {
		t.Fatalf("claim: %v", err)
	}
	link := fmt.Sprintf("https://forge.example/webgrip/example/pulls/%d", number)
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, Report(work.OutcomePROpened, "opened", "", []string{link}, nil, nil).
		WithDelivery(&harness.Delivery{Forge: "acme", Repository: "webgrip/example", Branch: fmt.Sprintf("agent/%d", id), Observed: harness.DeliveryOpened,
			Number: number, URL: link, Base: "development", Head: head, Fit: fit})); err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.pool.Exec(ctx, `WITH closed AS (UPDATE shifts SET closed_at = now() WHERE id = $1 RETURNING work_item_id)
		UPDATE work_items SET state = 'queued' WHERE id = (SELECT work_item_id FROM closed)`, shift); err != nil {
		t.Fatal(err)
	}
}

func beside(number int, head string, conflicts ...string) work.PullRequestBeside {
	return work.PullRequestBeside{Number: number, Head: head, Shared: []string{"a.go"}, Conflicts: conflicts}
}

func servedFit(t *testing.T, id int64) *OperatorPullRequestFit {
	t.Helper()
	d, err := testStore.OperatorItem(context.Background(), id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Item.PullRequest == nil {
		t.Fatal("no pull request on the item")
	}
	return d.Item.PullRequest.Fit
}

func numbers(fit *OperatorPullRequestFit) string {
	if fit == nil {
		return "unknown"
	}
	var out []string
	for _, b := range fit.Beside {
		out = append(out, fmt.Sprint(b.Number))
	}
	return fmt.Sprintf("[%s] untried %d", strings.Join(out, " "), fit.Untried)
}

func TestAFitIsKeptUntilThePullRequestsItNamesChange(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	id := fitItem(t, "1")
	deliverFit(t, id, 15, fitHead, &work.Fit{Beside: []work.PullRequestBeside{beside(11, "h11", "a.go"), beside(12, "h12"), beside(13, "h13", "a.go"), beside(14, "h14")}, Untried: 1})
	if got := numbers(servedFit(t, id)); got != "[11 12 13 14] untried 1" {
		t.Fatalf("delivered fit = %s", got)
	}
	ids, err := testStore.FittedBeside(ctx, []int64{id, id + 1})
	if err != nil || fmt.Sprint(ids) != fmt.Sprint([]int64{id}) {
		t.Fatalf("fitted beside = %v (%v)", ids, err)
	}

	open := map[int]string{11: "h11", 13: "moved", 14: "h14", 15: fitHead}
	if err := testStore.KeepFits(ctx, ids, open); err != nil {
		t.Fatal(err)
	}
	if got := numbers(servedFit(t, id)); got != "[11 12 13 14] untried 1" {
		t.Errorf("a fit from a moment ago = %s, want it left until the forge has caught up", got)
	}
	if _, err := testStore.pool.Exec(ctx, `UPDATE pull_request_fits SET checked_at = now() - interval '5 minutes'`); err != nil {
		t.Fatal(err)
	}
	if err := testStore.KeepFits(ctx, ids, open); err != nil {
		t.Fatal(err)
	}
	if got := numbers(servedFit(t, id)); got != "[11 14] untried 2" {
		t.Errorf("fit = %s, want the closed one gone and the moved one untried", got)
	}
	for _, closed := range []int{11, 99, 14} {
		if err := testStore.LeaveOutOfFits(ctx, []int64{id}, closed); err != nil {
			t.Fatal(err)
		}
	}
	if got := numbers(servedFit(t, id)); got != "[] untried 2" {
		t.Errorf("fit = %s, want nothing left beside it", got)
	}
}

func TestAFitIsUnknownOnceItsOwnPullRequestMovedOrClosed(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		facts PullRequestFacts
		want  string
	}{
		"the head it was tried at": {PullRequestFacts{Number: 15, State: "open", HeadSHA: fitHead}, "[11] untried 0"},
		"a newer head":             {PullRequestFacts{Number: 15, State: "open", HeadSHA: "newer"}, "unknown"},
		"merged":                   {PullRequestFacts{Number: 15, State: "merged", HeadSHA: fitHead}, "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			resetTables(t)
			id := fitItem(t, "1")
			deliverFit(t, id, 15, fitHead, &work.Fit{Beside: []work.PullRequestBeside{beside(11, "h11")}})
			c.facts.Forge, c.facts.Repo, c.facts.WorkItemID = "acme", "webgrip/example", id
			if ok, err := testStore.RecordPullRequestFacts(ctx, c.facts); err != nil || !ok {
				t.Fatalf("facts: %v %v", ok, err)
			}
			if got := numbers(servedFit(t, id)); got != c.want {
				t.Errorf("fit = %s, want %s", got, c.want)
			}
		})
	}
}

func TestADeliveryWithoutATrialLeavesNoOldFitStanding(t *testing.T) {
	resetTables(t)
	id := fitItem(t, "1")
	deliverFit(t, id, 15, fitHead, &work.Fit{Beside: []work.PullRequestBeside{beside(11, "h11")}})
	deliverFit(t, id, 15, fitHead, &work.Fit{Beside: []work.PullRequestBeside{beside(12, "h12")}})
	if got := numbers(servedFit(t, id)); got != "[12] untried 0" {
		t.Errorf("fit = %s, want the newest delivery's", got)
	}
	deliverFit(t, id, 15, fitHead, nil)
	if got := numbers(servedFit(t, id)); got != "[12] untried 0" {
		t.Errorf("fit = %s, want what this same head was tried with", got)
	}
	deliverFit(t, id, 15, nextFitHead, nil)
	if got := numbers(servedFit(t, id)); got != "unknown" {
		t.Errorf("fit = %s, want unknown: the newest delivery was not tried", got)
	}
}

func TestWhatEachTrialMergeCameToIsCountedAndShown(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	fits := []*work.Fit{
		{},
		{Untried: 3},
		{Beside: []work.PullRequestBeside{beside(11, "h11")}},
		{Beside: []work.PullRequestBeside{beside(11, "h11")}, Asked: []int{11}},
		{Beside: []work.PullRequestBeside{beside(11, "h11"), beside(12, "h12", "a.go")}},
		{Beside: []work.PullRequestBeside{beside(12, "h12", "a.go")}, Asked: []int{11, 12}},
		{Beside: []work.PullRequestBeside{beside(12, "h12", "a.go")}, Asked: []int{12}},
		nil,
	}
	want := map[PullRequestFitKey]int{}
	for i, fit := range fits {
		id := fitItem(t, fmt.Sprint(i+1))
		deliverFit(t, id, 20+i, fitHead, fit)
		events, _, err := testStore.OperatorEvents(ctx, OperatorFilter{WorkItemID: id, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var told []string
		for _, e := range events {
			if e.Action == FitTriedAction {
				told = append(told, fmt.Sprint(e.Detail["reason"]))
			}
		}
		if fit == nil {
			if len(told) != 0 {
				t.Errorf("a delivery that was not tried is told as %v", told)
			}
			continue
		}
		want[PullRequestFitKey{"silver", "builder", fit.Result()}]++
		if wantTold := fit.Result().MetOpenWork(); wantTold != (len(told) == 1) || wantTold && told[0] != string(fit.Result()) {
			t.Errorf("fit %+v is told as %v, want one event only when it met open work, with %s", fit, told, fit.Result())
		}
		if served := servedFit(t, id); fmt.Sprint(served.Asked) != fmt.Sprint(append([]int{}, fit.Asked...)) {
			t.Errorf("served asked = %v, want %v", served.Asked, fit.Asked)
		}
	}
	if len(want) != len(work.FitResults()) {
		t.Fatalf("the deliveries end in %d results, want all %d", len(want), len(work.FitResults()))
	}

	conflictedLater := fitItem(t, "99")
	if _, err := testStore.pool.Exec(ctx, `INSERT INTO audit_log(actor, action, work_item_id, at) VALUES
		('ploegd:review', 'pull_request.conflicted', $1, now()), ('ploegd:review', 'pull_request.conflicted', $1, now() - interval '8 days'),
		('ploegd:review', 'pull_request.mergeable', $1, now())`, conflictedLater); err != nil {
		t.Fatal(err)
	}
	m, err := testStore.OperationalMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(m.PullRequestFits) != fmt.Sprint(want) || fmt.Sprint(m.PullRequestConflicts) != "map[silver:2]" {
		t.Errorf("metrics = %v and %v, want %v and 2 conflicts", m.PullRequestFits, m.PullRequestConflicts, want)
	}
	week, err := testStore.OperatorSummary(ctx, []string{"silver"}, nil, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	inWeek := OperatorFitCounts{Tried: 7, Fits: 1, FitsAfterTurn: 1, Conflicts: 1, ConflictsAfterTurn: 2, ConflictedInReview: 1}
	if len(week) != 1 || week[0].Fits != inWeek || OperatorSummaryTotal(append(week, week...)).Fits.Tried != 14 {
		t.Errorf("week = %+v, want fits %+v", week, inWeek)
	}
	if gold, err := testStore.OperatorSummary(ctx, []string{"gold"}, nil, time.Now().Add(-time.Hour)); err != nil || len(gold) != 0 {
		t.Errorf("another Team's summary holds %+v (%v)", gold, err)
	}
}

func TestATeamsFitSeriesStartAtZeroForEveryResult(t *testing.T) {
	resetTables(t)
	deliverFit(t, fitItem(t, "1"), 15, fitHead, &work.Fit{})
	m, err := testStore.OperationalMetrics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range work.FitResults() {
		if n, ok := m.PullRequestFits[PullRequestFitKey{"silver", "builder", result}]; !ok || (n == 1) != (result == work.FitAlone) {
			t.Errorf("%s = %d (present %v), want it present and 1 only for alone", result, n, ok)
		}
	}
}

func TestOwnersOfBranches_KnowsTheSameTaskFromAnother(t *testing.T) {
	resetTables(t)
	ctx := context.Background()
	mine, version, other, elsewhere := fitItem(t, "1"), fitItem(t, "2"), fitItem(t, "3"), fitItem(t, "4")
	repair := fitItem(t, "5")
	for _, sql := range []string{
		fmt.Sprintf(`UPDATE work_items SET version_of = %d WHERE id = %d`, mine, version),
		fmt.Sprintf(`UPDATE work_items SET source_work_item_id = %d WHERE id = %d`, mine, repair),
		fmt.Sprintf(`UPDATE work_items SET target_repo = 'other' WHERE id = %d`, elsewhere),
	} {
		if _, err := testStore.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	branches := []string{"people/ada"}
	for i, id := range []int64{mine, version, other, elsewhere, repair} {
		branch := fmt.Sprintf("agent/%d", i)
		branches = append(branches, branch)
		if _, err := testStore.OpenShift(ctx, id, "silver", branch, 1); err != nil {
			t.Fatal(err)
		}
	}
	for _, asking := range []int64{mine, repair} {
		owners, err := testStore.OwnersOfBranches(ctx, asking, branches)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]OpenBranchOwner{"agent/0": {"vikunja", "1", true}, "agent/1": {"vikunja", "2", true}, "agent/2": {"vikunja", "3", false}, "agent/4": {"vikunja", "1", true}}
		if fmt.Sprint(owners) != fmt.Sprint(want) {
			t.Errorf("owners for %d = %v, want %v", asking, owners, want)
		}
	}
}
