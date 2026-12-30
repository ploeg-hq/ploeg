package shiftengine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func recordedFit(t *testing.T, id int64, numbers ...int) {
	t.Helper()
	beside := []work.PullRequestBeside{}
	for _, n := range numbers {
		beside = append(beside, work.PullRequestBeside{Number: n, Head: fmt.Sprintf("h%d", n), Shared: []string{"a.go"}, Conflicts: []string{"a.go"}})
	}
	if _, err := testPool.Exec(context.Background(), `INSERT INTO pull_request_fits (work_item_id, number, head_sha, beside, untried, checked_at)
		VALUES ($1, 45, 'aaa', $2, 0, now() - interval '10 minutes')`, id, beside); err != nil {
		t.Fatal(err)
	}
}

func fittedBeside(t *testing.T, id int64) string {
	t.Helper()
	var got string
	if err := testPool.QueryRow(context.Background(), `SELECT COALESCE(string_agg(b->>'number', ' ' ORDER BY ord), '') || '/' || max(f.untried)
		FROM pull_request_fits f LEFT JOIN LATERAL jsonb_array_elements(f.beside) WITH ORDINALITY AS e(b, ord) ON true WHERE f.work_item_id = $1`, id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

type countingForge struct {
	*listingForge
	listed int
	fails  error
}

func (f *countingForge) ListOpenPullRequests(ctx context.Context, repo string) ([]provider.PullRequestSummary, error) {
	f.listed++
	if f.fails != nil {
		return nil, f.fails
	}
	return f.listingForge.ListOpenPullRequests(ctx, repo)
}

func openForge(prs ...provider.PullRequestSummary) *countingForge {
	open := provider.PullRequestFacts{State: provider.PullRequestOpen, HeadSHA: "aaa"}
	return &countingForge{listingForge: &listingForge{fakeForge: &fakeForge{prFacts: map[int]provider.PullRequestFacts{45: open, 46: open, 47: open}}, pulls: prs}}
}

func TestAMergedPullRequestIsLeftOutOfTheFitsBesideIt(t *testing.T) {
	resetTables(t)
	id := awaitingReview(t, "1", "45")
	recordedFit(t, id, 41, 42)
	forge := openForge()
	w := reviewWatchOn(forge)

	for _, ev := range []provider.ForgeEvent{
		{Kind: provider.ForgePRMerged, Repo: "webgrip/elsewhere", PR: 41},
		{Kind: provider.ForgeReviewSubmitted, Repo: "webgrip/ploeg", PR: 41},
		{Kind: provider.ForgePRMerged, Repo: "Webgrip/Ploeg", PR: 42},
	} {
		if err := w.HandleForgeEvent(context.Background(), "webgrip", ev); err != nil {
			t.Fatal(err)
		}
	}

	if got := fittedBeside(t, id); got != "41/0" {
		t.Errorf("beside = %q, want only 41 left: 42 was merged here", got)
	}
}

func TestReconcileKeepsTheFitsCurrentAndListsARepositoryOnce(t *testing.T) {
	resetTables(t)
	first, second, unfitted := awaitingReview(t, "1", "45"), awaitingReview(t, "2", "46"), awaitingReview(t, "3", "47")
	recordedFit(t, first, 41, 42, 43)
	recordedFit(t, second, 41)
	recordedFit(t, unfitted)
	forge := openForge(provider.PullRequestSummary{Number: 41, HeadSHA: "h41"}, provider.PullRequestSummary{Number: 42, HeadSHA: "moved"})

	reviewWatchOn(forge).Reconcile(context.Background())

	if got := fittedBeside(t, first); got != "41/1" {
		t.Errorf("beside = %q, want 41 kept, 42 untried because it moved, 43 gone because it closed", got)
	}
	if got := fittedBeside(t, second); got != "41/0" {
		t.Errorf("beside = %q, want it as it was", got)
	}
	if forge.listed != 1 {
		t.Errorf("listed the open pull requests %d times, want once for the repository", forge.listed)
	}
}

func TestReconcileListsNothingWhenNoFitNamesAnother(t *testing.T) {
	resetTables(t)
	recordedFit(t, awaitingReview(t, "1", "45"))
	awaitingReview(t, "2", "46")
	forge := openForge()
	reviewWatchOn(forge).Reconcile(context.Background())
	if forge.listed != 0 {
		t.Errorf("listed the open pull requests %d times for no fit", forge.listed)
	}
}

func TestAForgeThatDoesNotAnswerLeavesTheFitsStanding(t *testing.T) {
	resetTables(t)
	id := awaitingReview(t, "1", "45")
	recordedFit(t, id, 41)
	forge := openForge()
	forge.fails = fmt.Errorf("down")
	reviewWatchOn(forge).Reconcile(context.Background())
	if got := fittedBeside(t, id); got != "41/0" {
		t.Errorf("beside = %q, want it as it was", got)
	}
}

func TestWhichPullRequestGoesFirstStandsAboveTheFold(t *testing.T) {
	fit := harness.FitFindings(work.Fit{Beside: []work.PullRequestBeside{{Number: 4, URL: "https://forge.example/o/r/pulls/4", Conflicts: []string{"a.go"}, GoesFirst: true}}})
	comment := findingsComment(store.RunReport{RunID: 9, Role: "builder", Round: 1, Writes: true, Outcome: string(work.OutcomePROpened),
		Findings: "What the agent said.\n\n" + fit})

	order, fold := strings.Index(comment, "https://forge.example/o/r/pulls/4 in `a.go`. Merge that one first"), strings.Index(comment, "<details>")
	if order < 0 || fold < order || !strings.Contains(comment[fold:], "What the agent said.") || strings.Contains(comment[fold:], "Merge that one first") {
		t.Errorf("the comment does not say above the fold, once, which goes first:\n%s", comment)
	}
}
