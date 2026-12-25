package shiftengine

import (
	"context"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestAQuestionIsAskedOnThePullRequestItIsAbout(t *testing.T) {
	ctx := context.Background()
	forge := newCIForge()
	e, tracker, id := ciEngine(t, 2, forge)
	e.UsageReport, e.SentBackByReview = true, func(string) bool { return true }
	runWriterRound(t, e, id, "bronze", "builder", work.OutcomePROpened, passedOn(realCommit))

	claimAndReport(t, "reviewer", func(run store.ClaimedRun) error {
		_, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(work.OutcomeNoChangeNeeded, "need a decision", "", nil, nil, nil).
			WithBlackboard(nil, nil, []harness.Question{{To: harness.AskPerson, Text: "Dana wants a unit and Sam does not. Which one?"}}, nil))
		return err
	})
	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}

	asked := forge.commentsContaining("Dana wants a unit and Sam does not. Which one?")
	if len(asked) != 1 || !strings.Contains(asked[0], "Answer in a review here that requests changes, then assign the task to Ploeg again") {
		t.Errorf("the pull request was not asked once: %q", asked)
	}
	if got := lastTrackerComment(t, tracker); !strings.Contains(got, "Dana wants a unit and Sam does not. Which one?") {
		t.Errorf("the task does not carry the question: %q", got)
	}
	if reports := forge.commentsContaining("an agent starts and gets your comments"); len(reports) != 0 {
		t.Errorf("the usage report says a review starts an agent, while the work waits for an answer: %q", reports)
	}
}
