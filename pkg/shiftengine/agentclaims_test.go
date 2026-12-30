package shiftengine

import (
	"context"
	"slices"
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
	if _, err := testStore.ReportOutcome(ctx, run.RunToken, store.Report(work.OutcomePRUpdated, "Updated the pull request for t", "",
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
	if strings.Contains(answers[0], "Updated the pull request for t") {
		t.Errorf("the comment opens with what everybody on the pull request can see:\n%s", answers[0])
	}
}

func TestAWriterIsOnlyHeardOnThePullRequestWhenItHasNews(t *testing.T) {
	current := harness.BaseSyncHeading + "\n\n" + harness.BaseCurrentNote("111111111111", "`main` at `222222222222`")
	for name, tc := range map[string]struct {
		findings, stuckReason string
		comments              int
	}{
		"nothing had to be rebased": {current, "", 0},
		"checks ran":                {current + "\n\n### Ploeg verification\n\nall passed", "", 1},
		"the Run was cut short":     {current, "context deadline exceeded", 1},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			e := newEngine(reviewPlan())
			id, forge := usageReportEnv(t, e, "990")
			run, err := testStore.ClaimRole(ctx, "bronze", "builder", time.Minute, 3)
			if err != nil {
				t.Fatal(err)
			}
			report := store.Report(work.OutcomePROpened, "Opened a pull request for t", tc.stuckReason,
				[]string{"https://forgejo.webgrip.dev/webgrip/ploeg/pulls/47"}, nil, nil)
			report.Findings = tc.findings
			if _, err := testStore.ReportOutcome(ctx, run.RunToken, report); err != nil {
				t.Fatal(err)
			}

			if err := e.EvaluateItem(ctx, id); err != nil {
				t.Fatal(err)
			}

			if got := forge.commentsMatching("<!-- ploeg:findings run="); len(got) != tc.comments {
				t.Errorf("comments = %q, want %d", got, tc.comments)
			}
			if got := forge.commentsMatching(usageReportMarker); len(got) != 1 {
				t.Errorf("reports = %q, want the one report whatever the writer said", got)
			}
		})
	}
}

func TestAPersonHearsThatTheAgentLeftWhatTheyAskedForAndCanAskAgain(t *testing.T) {
	ctx := context.Background()
	e := newEngine(reviewPlan())
	id, forge := usageReportEnv(t, e, "989")
	links := []string{"https://forgejo.webgrip.dev/webgrip/ploeg/pulls/47"}
	report := func(role string, outcome work.Outcome, summary, verdict string) {
		t.Helper()
		run, err := testStore.ClaimRole(ctx, "bronze", role, time.Minute, 3)
		if err != nil {
			t.Fatal(err)
		}
		said := store.Report(outcome, summary, "", links, nil, nil)
		said.Verdict = verdict
		if _, err := testStore.ReportOutcome(ctx, run.RunToken, said); err != nil {
			t.Fatal(err)
		}
		if err := e.EvaluateItem(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	report("builder", work.OutcomePROpened, "opened it", "")
	report("reviewer", work.OutcomeNoChangeNeeded, "looks right", harness.VerdictApprove)
	if got := requestChanges(t, id, "Add a phone number."); got != store.ReviewRequeued {
		t.Fatalf("setup: action = %q, want %q", got, store.ReviewRequeued)
	}
	item, err := testStore.WorkItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.EnsureShift(ctx, id, item); err != nil {
		t.Fatal(err)
	}

	report("builder", work.OutcomeNoChangeNeeded, "The brief says mail only.", "")
	if len(forge.askedAgain) != 0 {
		t.Errorf("asked for a review before the work was finished: %q", forge.askedAgain)
	}
	report("reviewer", work.OutcomeNoChangeNeeded, "looks right", harness.VerdictApprove)
	if want := []string{"ryan on webgrip/ploeg#47"}; !slices.Equal(forge.askedAgain, want) {
		t.Errorf("asked for another review = %q, want %q", forge.askedAgain, want)
	}

	answers := forge.commentsContaining("The agent changed nothing")
	if len(answers) != 1 || !strings.Contains(answers[0], "changed nothing for what `ryan` asked for. It says:\n\n> The brief says mail only.") {
		t.Fatalf("answers on the pull request = %q, want one that tells ryan why nothing changed", answers)
	}
	if got := itemState(t, id); got != string(work.StateAwaitingReview) {
		t.Errorf("item state = %q, want the pull request waiting for a review again", got)
	}
	if got := requestChanges(t, id, "Add it all the same."); got != store.ReviewRequeued {
		t.Errorf("a second request for changes: action = %q, want %q", got, store.ReviewRequeued)
	}
}

func TestTheCommentOnAnUnansweredRequestSaysWhoAskedWhyAndWhatToDo(t *testing.T) {
	for name, tc := range map[string]struct {
		run  store.RunReport
		want []string
	}{
		"nothing changed": {
			store.RunReport{RunID: 7, Role: "builder", Round: 2, Writes: true, Outcome: string(work.OutcomeNoChangeNeeded), Summary: "The brief says mail only."},
			[]string{"<!-- ploeg:findings run=7 -->", "changed nothing for what `dana` and `sam` asked for", "> The brief says mail only.", "Submit another review if"},
		},
		"stuck": {
			store.RunReport{RunID: 8, Role: "builder", Round: 2, Writes: true, Outcome: string(work.OutcomeStuck), StuckReason: "The price list is not in the repository."},
			[]string{"could not finish what `dana` and `sam` asked for", "> The price list is not in the repository.", "No agent goes on by itself"},
		},
	} {
		got := unansweredComment(tc.run, []string{"dana", "sam"}, false)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: comment = %q, want it to hold %q", name, got, want)
			}
		}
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

type commentHearingForge struct{ *ciForge }

func (commentHearingForge) AcknowledgeComment(context.Context, string, int, string) error { return nil }

func TestAPullRequestSaysWhatStartsAnAgentOnItsForge(t *testing.T) {
	const command, notHeard = "only when it begins with `/ploeg`", "A comment outside a review starts nobody"
	for name, tc := range map[string]struct {
		forge func(*ciForge) provider.ForgeProvider
		want  string
		not   string
	}{
		"a forge that reports every comment": {func(f *ciForge) provider.ForgeProvider { return commentHearingForge{f} }, command, notHeard},
		"a forge that reports reviews only":  {func(f *ciForge) provider.ForgeProvider { return f }, notHeard, command},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newCIForge()
			e, _, id := ciEngine(t, 2, forge)
			for key := range e.Forges {
				e.Forges[key] = tc.forge(forge)
			}
			e.UsageReport, e.SentBackByReview = true, func(string) bool { return true }
			forge.setCI(ciHead, provider.CommitCheck{Context: "ci/test", State: provider.CommitSuccess})

			writeAndApprove(t, e, id, work.OutcomePROpened)

			reports := forge.commentsMatching(usageReportMarker)
			if len(reports) != 1 || !strings.Contains(reports[0], tc.want) || strings.Contains(reports[0], tc.not) {
				t.Errorf("usage report = %q, want it to say %q and not %q", reports, tc.want, tc.not)
			}
		})
	}
	run := store.RunReport{RunID: 7, Role: "builder", Round: 2, Writes: true, Outcome: string(work.OutcomeNoChangeNeeded), Summary: "The brief says mail only."}
	if got := unansweredComment(run, []string{"dana"}, true); !strings.Contains(got, "or start a comment with `/ploeg`") {
		t.Errorf("comment on a request that changed nothing = %q, want how to go on in a comment", got)
	}
}

func TestTheUsageReportSaysHowToSendTheWorkBack(t *testing.T) {
	const howTo = "submit it, with any choice but \"Approve\": an agent starts by itself"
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

func TestAReadersCommentOpensWithWhoReadAndItsVerdict(t *testing.T) {
	for verdict, heading := range map[string]string{
		harness.VerdictApprove:        "### reviewer · OpenCode · run 9 — round 3: approved\n",
		harness.VerdictRequestChanges: "### reviewer · OpenCode · run 9 — round 3: asks for changes\n",
		"":                            "### reviewer · OpenCode · run 9 — round 3\n",
	} {
		got := findingsComment(store.RunReport{RunID: 9, Role: "reviewer", Harness: "acp", Profile: "opencode", Round: 3, Verdict: verdict, Findings: "Looks right."})
		if !strings.Contains(got, heading) {
			t.Errorf("verdict %q: comment = %q, want the heading %q", verdict, got, heading)
		}
	}
}

func TestAWritersCommentKeepsHowItsRunEnded(t *testing.T) {
	got := findingsComment(store.RunReport{RunID: 9, Role: "builder", Round: 2, Writes: true, Outcome: string(work.OutcomePRUpdated),
		Summary: "Updated the pull request for t, then was terminated mid-run (pod shutdown)", FailureReason: string(work.FailureAgentError), Solution: "Belgium takes two days."})
	if !strings.Contains(got, "then was terminated mid-run") {
		t.Errorf("the comment hides that the Run was cut short: %q", got)
	}
}
