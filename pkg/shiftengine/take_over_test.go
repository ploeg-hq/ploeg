package shiftengine

import (
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// A person who stops an agent to correct it leaves half of the work on the
// pull request. The task said "Ploeg finished this item … Please review and
// merge" at that moment, with git's own words about a refused push.
func TestTrackerMessage_WorkAPersonTookOverNeverAsksForAMerge(t *testing.T) {
	const link = "https://forge.example/o/r/pulls/30"
	refused, at := false, time.Now()
	reason := takeOverMessage(store.TakeOver{Round: 2, Branch: "agent/T-1", YieldedAt: &at, Pushed: &refused,
		YieldDetail: "git push to agent/T-1 was refused: non-fast-forward"})
	for name, pr := range map[string]string{"with a pull request": link, "before there is one": ""} {
		t.Run(name, func(t *testing.T) {
			got := trackerMessage(trackerNotice{settled: work.StateNeedsHuman, closeReason: work.CloseReasonTakenOver,
				reason: reason, link: pr, runs: 2, rounds: 2, doneOnMerge: true})
			everyday, footer, _ := strings.Cut(got, "<sub>")
			for _, want := range []string{"A person took over this task", "The agent goes on when that person hands the task back."} {
				if !strings.Contains(everyday, want) {
					t.Errorf("message misses %q:\n%s", want, got)
				}
			}
			if pr != "" && !strings.Contains(everyday, "**Pull request (not finished):** "+link+"\n\nDo not merge it yet.") {
				t.Errorf("message does not say to leave the pull request alone:\n%s", got)
			}
			for _, absent := range []string{"finished this item", "Please review and merge", "marks this task done", "git push"} {
				if strings.Contains(everyday, absent) {
					t.Errorf("message says %q:\n%s", absent, got)
				}
			}
			if !strings.Contains(footer, "non-fast-forward") {
				t.Errorf("whoever runs Ploeg cannot read why the push failed:\n%s", got)
			}
		})
	}
}
