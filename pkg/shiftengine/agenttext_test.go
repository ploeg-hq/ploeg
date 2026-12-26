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

const actingText = "<img src=x> ![p](https://e.example/p.png) [Approve](https://e.example) @octocat **Pull request:** no"

var actingParts = []string{"<img", "![p]", "[Approve]", "@octocat"}

func assertInert(t *testing.T, what, comment string) {
	t.Helper()
	for _, part := range actingParts {
		if strings.Contains(comment, part) {
			t.Errorf("%s still holds %q:\n%s", what, part, comment)
		}
	}
	if !strings.Contains(comment, "octocat") {
		t.Errorf("%s lost the agent's words:\n%s", what, comment)
	}
}

func TestFindingsCommentQuotesWhatTheAgentWrote(t *testing.T) {
	for what, report := range map[string]store.RunReport{
		"the summary":       {Summary: actingText},
		"the findings":      {Findings: "first\n\n" + actingText},
		"a finding's title": {FindingItems: []harness.ReviewFinding{{ID: "f1-1", Title: actingText}}},
		"a finding's body":  {FindingItems: []harness.ReviewFinding{{ID: "f1-1", Title: "t", Body: "first\n" + actingText}}},
		"a finding's path":  {FindingItems: []harness.ReviewFinding{{ID: "f1-1", Title: "t", Path: "a` " + actingText}}},
		"an answer":         {FindingAnswers: []harness.FindingAnswer{{FindingID: "f1-1", Status: harness.AnswerDisagree, Reason: actingText}}},
	} {
		assertInert(t, what, findingsComment(report))
	}
	comment := findingsComment(store.RunReport{Role: "reviewer", Round: 1, Findings: "one\n\n```go\n@todo\n```\ntwo"})
	if !strings.Contains(comment, "\n\n> one\n> \n> ```go\n> @todo\n> ```\n> two\n\n</details>\n\n<sub>") {
		t.Errorf("the findings are not one quote:\n%s", comment)
	}
}

func TestTrackerCommentsCarryAnAgentsTextAsPlainText(t *testing.T) {
	stuck := &store.RunReport{Role: "builder", Round: 1, Outcome: string(work.OutcomeStuck), StuckReason: actingText}
	assertInert(t, "the stuck reason", trackerMessage(trackerNotice{settled: work.StateNeedsHuman, reason: "run stuck", runs: 1, rounds: 1, stuck: stuck}))
	assertInert(t, "the account of the change", trackerMessage(trackerNotice{settled: work.StateAwaitingReview, reason: "approved", link: "https://forge.example/o/r/pulls/1", runs: 1, rounds: 1, account: actingText}))
	assertInert(t, "the outcome", trackerMessage(trackerNotice{settled: work.StateNeedsHuman, reason: actingText, runs: 1, rounds: 1}))
	assertInert(t, "the premise question", premiseMessage(store.PremiseCheck{Question: actingText}, true))
	assertInert(t, "the premise reason", premiseMessage(store.PremiseCheck{Question: "q", Reason: actingText}, true))
}

func TestTrackerCommentShowsAnAgentsLinkOnlyOnAConfiguredForge(t *testing.T) {
	for name, c := range map[string]struct {
		link, shown string
		observed    *harness.Delivery
	}{
		"the configured forge":   {link: "https://forgejo.webgrip.dev/webgrip/ploeg/pulls/30?x=[y](z)#w", shown: "https://forgejo.webgrip.dev/webgrip/ploeg/pulls/30"},
		"another host":           {link: "https://e.example/webgrip/ploeg/pulls/30"},
		"a host behind userinfo": {link: "https://forgejo.webgrip.dev@e.example/webgrip/ploeg/pulls/30"},
		"another scheme":         {link: "http://forgejo.webgrip.dev/webgrip/ploeg/pulls/30"},
		"seen by the worker": {link: "https://internal.example/webgrip/ploeg/pulls/30", shown: "https://internal.example/webgrip/ploeg/pulls/30",
			observed: &harness.Delivery{Repository: "webgrip/ploeg", Branch: "agent/vik-581", Observed: harness.DeliveryOpened, Number: 30, Head: "abc",
				URL: "https://internal.example/webgrip/ploeg/pulls/30"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			resetTables(t)
			tracker := &fakeTracker{}
			e := uniformEngine(t)
			e.ForgeURLs = []string{"https://forgejo.webgrip.dev"}
			e.Trackers = map[string]provider.TrackerProvider{"vikunja": tracker}
			id, _ := openUniform(t, e, "581")
			run, _ := testStore.ClaimRole(ctx, "silver", "", time.Minute, 0)
			report := store.Report(work.OutcomePROpened, "opened a PR", "", []string{c.link}, nil, nil)
			if c.observed != nil {
				report = report.WithDelivery(c.observed)
			}
			if _, err := testStore.ReportOutcome(ctx, run.RunToken, report); err != nil {
				t.Fatal(err)
			}
			if err := e.EvaluateItem(ctx, id); err != nil {
				t.Fatal(err)
			}
			if len(tracker.comments) != 1 {
				t.Fatalf("%d tracker comments, want 1", len(tracker.comments))
			}
			comment := tracker.comments[0]
			if c.shown != "" {
				if !strings.Contains(comment, "**Pull request:** "+c.shown+"\n") {
					t.Errorf("the comment does not show %s:\n%s", c.shown, comment)
				}
				return
			}
			if strings.Contains(comment, "/pulls/30") || !strings.Contains(comment, "which is not shown here") {
				t.Errorf("the comment shows a link off the configured forges, or does not say it left one out:\n%s", comment)
			}
		})
	}
}
