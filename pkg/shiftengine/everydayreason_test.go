package shiftengine

import (
	"regexp"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

var ploegsOwnWords = regexp.MustCompile(`\b(Runs?|(?i:shifts?|rounds?|roles?|builder|reviewer|cap|pool|reserved|plan|parked))\b`)

// Who reads the task wrote it, and knows none of Ploeg's parts. Whoever runs
// Ploeg finds its own wording in the last line.
func TestTrackerMessage_SaysWhyInEverydayWords(t *testing.T) {
	const link = "https://forge.example/o/r/pulls/30"
	stuck := &store.RunReport{Role: "builder", Round: 2, Outcome: string(work.OutcomeStuck), StuckReason: "Nobody chose a payment provider."}
	for name, tc := range map[string]struct {
		notice    trackerNotice
		want, own string
	}{
		"approved":          {trackerNotice{settled: work.StateAwaitingReview, closeReason: reasonApproved, reason: closeMessage(reasonApproved), link: link}, "an agent approved it", ""},
		"nobody reviewed":   {trackerNotice{settled: work.StateAwaitingReview, closeReason: reasonPlanExhausted, reason: closeMessage(reasonPlanExhausted), link: link}, "is ready for review", ""},
		"stuck":             {trackerNotice{closeReason: "run stuck: builder round 2", reason: "shift stopped: builder reported stuck in round 2 — no", stuck: stuck}, "Nobody chose a payment provider.", "builder reported stuck in round 2"},
		"corrections spent": {trackerNotice{closeReason: reasonFixCap, reason: closeMessage(reasonFixCap), link: link, notReady: true}, "kept asking for changes", "the fix-round cap was reached"},
		"money spent":       {trackerNotice{closeReason: reasonLoopBudget, reason: closeMessage(reasonLoopBudget), link: link, notReady: true, budget: &store.ShiftLedger{Budget: 6, Spent: 5.5}}, "$6.00 and $5.50 of it is spent", "the budget pool could not fund"},
		"failed":            {trackerNotice{closeReason: reasonWriterFailed, reason: "shift stopped: builder failed 3 times in round 2 without writing the branch"}, "failed each time it tried", "builder failed 3 times in round 2"},
		"cut off":           {trackerNotice{closeReason: reasonInfraFailed, reason: "shift stopped: builder was killed 10 times in round 1"}, "not about this task", "builder was killed 10 times"},
		"a shared limit":    {trackerNotice{closeReason: reasonSharedBudgetSpent, reason: spentBudgetParkMessage(store.RunReport{Role: "builder", Round: 1})}, "raise or reset it", "in LiteLLM"},
		"a leaked key":      {trackerNotice{closeReason: reasonCredentialLeak, reason: leakParkMessage(store.RunReport{Role: "builder", Round: 1}, "agent/VIK-1")}, "must replace that key", "read the commits on agent/VIK-1"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.notice.settled == "" {
				tc.notice.settled = work.StateNeedsHuman
			}
			tc.notice.runs, tc.notice.rounds = 3, 2
			text, footer, found := strings.Cut(trackerMessage(tc.notice), "<sub>")
			if !found || !strings.Contains(footer, "3 agent run(s) across 2 round(s).") {
				t.Fatalf("the message has no last line: %s", footer)
			}
			if !strings.Contains(text, tc.want) {
				t.Errorf("message misses %q:\n%s", tc.want, text)
			}
			if word := ploegsOwnWords.FindString(text); word != "" {
				t.Errorf("message says %q:\n%s", word, text)
			}
			if got := strings.Contains(footer, "For whoever runs Ploeg: "); got != (tc.own != "") || !strings.Contains(footer, tc.own) {
				t.Errorf("last line misses %q: %s", tc.own, footer)
			}
		})
	}
}
