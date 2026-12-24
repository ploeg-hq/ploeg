package shiftengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestTheUsageReportSaysWhatTheForgesChecksSaid(t *testing.T) {
	for name, tc := range map[string]struct {
		state provider.CommitState
		said  string
	}{
		"passed":        {provider.CommitSuccess, "Checks on the forge: passed at `111111111111`"},
		"failed":        {provider.CommitFailure, "Checks on the forge: failed, red: ci/test at `111111111111`"},
		"still running": {provider.CommitPending, "Checks on the forge: still running at `111111111111`"},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newCIForge()
			e, _, id := ciEngine(t, 2, forge)
			e.UsageReport = true
			forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: tc.state})

			writeAndApprove(t, e, id, work.OutcomePROpened)

			reports := forge.commentsMatching(usageReportMarker)
			if len(reports) != 1 || !strings.Contains(reports[0], tc.said) {
				t.Fatalf("usage report = %q, want it to say %q", reports, tc.said)
			}
		})
	}
}

func TestTheUsageReportNamesNoForgeChecksWhenThereAreNone(t *testing.T) {
	body := usageReport(usageReportInput{Shift: store.ShiftUsage{}})
	if strings.Contains(body, "Checks on the forge") {
		t.Errorf("the report names checks the forge did not report:\n%s", body)
	}
	if !strings.Contains(body, "An agent's words about tests are its own claim") {
		t.Errorf("the report does not tell an agent's claim from what Ploeg read:\n%s", body)
	}
}

func TestTheWriterAnswersAReviewOnThePullRequestInItsOwnWords(t *testing.T) {
	ctx := context.Background()
	e := newEngine(reviewPlan())
	id, forge := usageReportEnv(t, e, "988")
	run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(work.OutcomePRUpdated, "acp run updated the open PR for t", "",
		[]string{"https://forgejo.webgrip.dev/webgrip/ploeg/pulls/47"}, nil, nil).
		WithProblemAndSolution("The README did not name the limit.", "The README names the limit.\nAll tests pass.")); err != nil {
		t.Fatal(err)
	}

	if err := e.EvaluateItem(ctx, id); err != nil {
		t.Fatal(err)
	}

	answers := forge.commentsMatching("<!-- ploeg:findings run=")
	if len(answers) != 1 || !strings.Contains(answers[0], "What the agent says it changed:\n\n> The README names the limit.\n> All tests pass.") {
		t.Fatalf("comments = %q, want the writer's own account, marked as the agent's", answers)
	}
}

func TestOnlyAWriterThatUpdatedAPullRequestGivesAnAccountOfIt(t *testing.T) {
	for name, r := range map[string]store.RunReport{
		"it opened the pull request, whose description tells it": {Role: "builder", Writes: true, Outcome: string(work.OutcomePROpened), Solution: "x"},
		"it is stuck":           {Role: "builder", Writes: true, Outcome: string(work.OutcomeStuck), Solution: "x"},
		"it only read":          {Role: "reviewer", Outcome: string(work.OutcomeNoChangeNeeded), Verdict: harness.VerdictApprove, Solution: "x"},
		"it wrote nothing down": {Role: "builder", Writes: true, Outcome: string(work.OutcomePRUpdated), Solution: " \n"},
	} {
		if got := findingsComment(r); strings.Contains(got, "What the agent says") {
			t.Errorf("%s: comment = %q, want no account", name, got)
		}
	}
}

func TestTheUsageReportSaysHowToSendTheWorkBack(t *testing.T) {
	const howTo = "choose \"Request changes\" on this pull request"
	for name, tc := range map[string]struct {
		sentBack func(team string) bool
		said     bool
	}{
		"a Team that acts on reviews":        {func(team string) bool { return team == "bronze" }, true},
		"another Team":                       {func(team string) bool { return team == "silver" }, false},
		"an installation without Follow-Ups": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newCIForge()
			e, _, id := ciEngine(t, 2, forge)
			e.UsageReport, e.SentBackByReview = true, tc.sentBack
			forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})

			writeAndApprove(t, e, id, work.OutcomePROpened)

			reports := forge.commentsMatching(usageReportMarker)
			if len(reports) != 1 || strings.Contains(reports[0], howTo) != tc.said {
				t.Errorf("usage report = %q, want how to send the work back: %v", reports, tc.said)
			}
		})
	}
}
