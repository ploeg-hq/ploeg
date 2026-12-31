package shiftengine

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/changeproof"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	proofTable = "## Done when\n\n| Done when | Proof | Where to see it |\n| --- | --- | --- |\n" +
		"| An order can be saved | `saves an order` | /orders, click \"Save\", \"Order saved\" |\n"
	proofReportShown = `{"version":1,"film":"demo.webm","criteria":[{"doneWhen":"An order can be saved","result":"shown","seconds":4}]}`
)

// filmForge is a forge whose repository keeps a CI job that shows its change.
type filmForge struct {
	*ciForge
	description string
	job         provider.ProofJob
	missing     bool
	down        error
	report      string
	changes     string
	starts      int
	reads       int
}

func newFilmForge(state provider.CommitState) *filmForge {
	f := &filmForge{ciForge: newCIForge(), description: proofTable, report: proofReportShown, changes: "src/orders.ts",
		job: provider.ProofJob{ID: 9, URL: "https://gl/o/r/-/jobs/9", State: state}}
	f.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})
	return f
}

func (f *filmForge) PullRequestChange(context.Context, string, int) (provider.PullRequestChange, error) {
	return provider.PullRequestChange{Body: f.description}, nil
}

func (f *filmForge) FindProofJob(_ context.Context, _, sha string) (provider.ProofJob, error) {
	f.reads++
	if f.missing || sha != ciHead {
		return provider.ProofJob{}, provider.ErrNoProofJob
	}
	return f.job, f.down
}

func (f *filmForge) StartProofJob(_ context.Context, _ string, id int64) (provider.ProofJob, error) {
	f.starts++
	f.job.Waiting = false
	return f.job, nil
}

func (f *filmForge) ChangedPaths(context.Context, string, int) (provider.ChangedPaths, error) {
	return provider.ChangedPaths{Paths: []provider.ChangedPath{{Path: f.changes}}}, nil
}

func (f *filmForge) ProofFile(_ context.Context, _ string, id int64, path string) (io.ReadCloser, error) {
	if id != f.job.ID || path != changeproof.ReportPath || f.report == "" {
		return nil, errors.New("HTTP 404")
	}
	return io.NopCloser(strings.NewReader(f.report)), nil
}

func newestProof(t *testing.T, id int64) store.ChangeProof {
	t.Helper()
	p, err := testStore.WorkItemChangeProof(context.Background(), id, nil, ciHead)
	if err != nil {
		t.Fatalf("change proof: %v", err)
	}
	return p
}

func evaluateAgain(t *testing.T, e *Engine, id int64) {
	t.Helper()
	si, err := testStore.LiveShiftForItem(context.Background(), id)
	if err != nil || si == nil {
		t.Fatalf("no live shift: %v", err)
	}
	if err := e.evaluate(context.Background(), *si); err != nil {
		t.Fatal(err)
	}
}

func TestAPersonIsAskedOnceTheChangeIsShown(t *testing.T) {
	forge := newFilmForge(provider.CommitPending)
	forge.job.Waiting = true
	e, tracker, id := ciEngine(t, 2, forge)

	writeAndApprove(t, e, id, work.OutcomePROpened)

	if got := itemState(t, id); got == "awaiting_review" {
		t.Fatal("a person is asked while the film is being made")
	}
	if p := newestProof(t, id); p.State != store.ChangeProofMaking || p.JobURL != forge.job.URL || len(p.Proof.Criteria) != 1 || p.PullRequest != 1 || p.Forge != "webgrip" {
		t.Errorf("proof while the job runs = %+v", p)
	}
	evaluateAgain(t, e, id)
	if forge.starts != 1 || forge.reads < 2 {
		t.Errorf("started %d times and read %d times, want one start and a read at each look", forge.starts, forge.reads)
	}

	forge.job.State = provider.CommitSuccess
	evaluateAgain(t, e, id)

	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q once the film is there, want awaiting_review", got)
	}
	p := newestProof(t, id)
	if p.State != store.ChangeProofMade || p.SettledAt == nil || p.Proof.Film != "demo.webm" || p.Proof.Criteria[0].Result != changeproof.Shown {
		t.Errorf("proof = %+v", p)
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if len(tracker.comments) != 1 {
		t.Errorf("the tracker was told %d times, want once", len(tracker.comments))
	}
}

func TestAFilmThatIsAlreadyThereCostsNoWait(t *testing.T) {
	forge := newFilmForge(provider.CommitSuccess)
	e, _, id := ciEngine(t, 2, forge)

	writeAndApprove(t, e, id, work.OutcomePROpened)

	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q, want awaiting_review at once", got)
	}
	if p := newestProof(t, id); p.State != store.ChangeProofMade {
		t.Errorf("proof = %+v", p)
	}
}

func TestAMissingFilmNeverKeepsThePersonAway(t *testing.T) {
	for name, tc := range map[string]struct {
		forge func() *filmForge
		state store.ChangeProofState
		why   string
	}{
		"the repository has no such job": {func() *filmForge {
			f := newFilmForge(provider.CommitPending)
			f.missing = true
			return f
		}, store.ChangeProofDescribed, ""},
		"the pull request could have written the job": {func() *filmForge {
			f := newFilmForge(provider.CommitPending)
			f.job.Waiting, f.changes = true, ".gitlab-ci.yml"
			return f
		}, store.ChangeProofMissing, "changes the CI configuration"},
		"the job failed without a word": {func() *filmForge {
			f := newFilmForge(provider.CommitFailure)
			f.report = ""
			return f
		}, store.ChangeProofMissing, "failed"},
		"the job says why there is no film": {func() *filmForge {
			f := newFilmForge(provider.CommitFailure)
			f.report = `{"version":1,"note":"the preview did not start"}`
			return f
		}, store.ChangeProofMissing, "the preview did not start"},
		"the report cannot be trusted": {func() *filmForge {
			f := newFilmForge(provider.CommitSuccess)
			f.report = `{"version":1,"film":"../../secret"}`
			return f
		}, store.ChangeProofMissing, "nothing to look at"},
	} {
		t.Run(name, func(t *testing.T) {
			forge := tc.forge()
			e, _, id := ciEngine(t, 2, forge)

			writeAndApprove(t, e, id, work.OutcomePROpened)

			if got := itemState(t, id); got != "awaiting_review" {
				t.Errorf("item state = %q, want awaiting_review", got)
			}
			if forge.starts != 0 {
				t.Errorf("the job was started %d times", forge.starts)
			}
			if p := newestProof(t, id); p.State != tc.state || !strings.Contains(p.Reason, tc.why) || len(p.Proof.Criteria) != 1 {
				t.Errorf("proof = %+v, want %s because %q", p, tc.state, tc.why)
			}
		})
	}
}

func TestAChangeWithoutAPageIsShownByItsTests(t *testing.T) {
	for test, state := range map[changeproof.TestResult]store.ChangeProofState{
		changeproof.TestPassed: store.ChangeProofMade,
		changeproof.TestFailed: store.ChangeProofMade,
		changeproof.TestNotRun: store.ChangeProofMissing,
	} {
		t.Run(string(test), func(t *testing.T) {
			forge := newFilmForge(provider.CommitSuccess)
			forge.report = `{"version":1,"note":"No page shows this change","criteria":[{"doneWhen":"An order can be saved","result":"not_tried","test":"` + string(test) + `"}]}`
			e, _, id := ciEngine(t, 2, forge)

			writeAndApprove(t, e, id, work.OutcomePROpened)

			if got := itemState(t, id); got != "awaiting_review" {
				t.Errorf("item state = %q, want awaiting_review", got)
			}
			if p := newestProof(t, id); p.State != state || p.Proof.Criteria[0].Test != test {
				t.Errorf("proof = %+v, want %s with the test %s", p, state, test)
			}
		})
	}
}

func TestTheWaitForAFilmEnds(t *testing.T) {
	for name, forge := range map[string]*filmForge{
		"the job keeps running":         newFilmForge(provider.CommitPending),
		"the forge does not answer now": {down: errors.New("HTTP 502")},
	} {
		t.Run(name, func(t *testing.T) {
			if forge.ciForge == nil {
				down := forge.down
				forge = newFilmForge(provider.CommitPending)
				forge.down = down
			}
			e, _, id := ciEngine(t, 2, forge)
			e.ChangeProofWait = 30 * time.Minute
			writeAndApprove(t, e, id, work.OutcomePROpened)
			if got := itemState(t, id); got == "awaiting_review" {
				t.Fatal("the shift did not wait")
			}
			if _, err := testPool.Exec(context.Background(), `UPDATE change_proofs SET waiting_since = now() - interval '31 minutes'`); err != nil {
				t.Fatal(err)
			}

			evaluateAgain(t, e, id)

			if got := itemState(t, id); got != "awaiting_review" {
				t.Errorf("item state = %q after the wait, want awaiting_review", got)
			}
			if p := newestProof(t, id); p.State != store.ChangeProofMissing || !strings.Contains(p.Reason, "30m") {
				t.Errorf("proof = %+v", p)
			}
		})
	}
}

func TestRedCIIsRepairedBeforeAnythingIsShown(t *testing.T) {
	forge := newFilmForge(provider.CommitPending)
	forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitFailure})
	e, _, id := ciEngine(t, 2, forge)

	writeAndApprove(t, e, id, work.OutcomePROpened)

	if forge.reads != 0 {
		t.Error("a film was made of a commit that goes back to the writer")
	}
}

func TestAPullRequestThatNamesNoProofLeavesNoRecord(t *testing.T) {
	forge := newFilmForge(provider.CommitPending)
	forge.missing, forge.description = true, "Just some words."
	e, _, id := ciEngine(t, 2, forge)

	writeAndApprove(t, e, id, work.OutcomePROpened)

	if got := itemState(t, id); got != "awaiting_review" {
		t.Errorf("item state = %q, want awaiting_review", got)
	}
	if _, err := testStore.WorkItemChangeProof(context.Background(), id, nil, ciHead); !errors.Is(err, store.ErrOperatorNotFound) {
		t.Errorf("err = %v, want no record", err)
	}
}

// Since ADR-0234 the writer hands its proof to Ploeg, and a pull request holds
// the table only when its repository asks for one.
func TestAPersonSeesTheWritersProofWhenThePullRequestHoldsNoTable(t *testing.T) {
	const reported = "Orders are saved"
	for name, tc := range map[string]struct{ description, want string }{
		"no table":                        {"Closes the gap.", reported},
		"the repository asks for a table": {proofTable, "An order can be saved"},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newFilmForge(provider.CommitSuccess)
			forge.description, forge.missing = tc.description, true
			e, _, id := ciEngine(t, 2, forge)
			ctx := context.Background()
			run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 1)
			if err != nil {
				t.Fatal(err)
			}
			rep := store.Report(work.OutcomePROpened, "done", "", []string{"https://forgejo/o/r/pulls/1"}, nil, nil).WithVerification(passedOn(realCommit)).
				WithDoneWhen([]harness.DoneWhen{{Criterion: reported, Proof: "saves an order", Where: "/orders"}})
			if _, err := testStore.ReportOutcome(ctx, run.RunToken, rep); err != nil {
				t.Fatal(err)
			}
			if err := e.EvaluateItem(ctx, id); err != nil {
				t.Fatal(err)
			}
			run, err = testStore.ClaimRole(ctx, "bronze", "reviewer", time.Minute, 1)
			if err != nil {
				t.Fatal(err)
			}
			rep = store.Report(work.OutcomeNoChangeNeeded, "read", "", nil, nil, nil).WithVerdict(harness.VerdictApprove).
				WithDoneWhen([]harness.DoneWhen{{Criterion: "a reader proves nothing"}})
			if _, err := testStore.ReportOutcome(ctx, run.RunToken, rep); err != nil {
				t.Fatal(err)
			}
			if err := e.EvaluateItem(ctx, id); err != nil {
				t.Fatal(err)
			}

			p := newestProof(t, id)
			if p.State != store.ChangeProofDescribed || len(p.Proof.Criteria) != 1 || p.Proof.Criteria[0].DoneWhen != tc.want {
				t.Errorf("proof = %+v, want the criterion %q", p, tc.want)
			}
		})
	}
}
