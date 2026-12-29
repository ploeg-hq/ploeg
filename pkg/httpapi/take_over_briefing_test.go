package httpapi

import (
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/store"
)

func TestTheAgentThatGoesOnReadsWhyTheOneBeforeItStopped(t *testing.T) {
	reports := []store.RunReport{
		{RunID: 1, Role: "builder", Round: 2, Writes: true, Outcome: "stuck", StuckReason: "I keep breaking the tests.", Summary: "Moved the total.", Findings: "src/total.js rounds down.", HandedOver: true},
		{RunID: 2, Role: "tests", Round: 1, Outcome: "no_change_needed", Findings: "There is no test for zero."},
	}
	next := shiftBriefing(store.ReplayInputs{Role: "builder", Reports: reports}, 2)
	if len(next) != 2 {
		t.Fatalf("briefing = %+v, want the hand-over and the earlier Round", next)
	}
	for _, want := range []string{"You take over", "on your branch", "I keep breaking the tests.", "Moved the total.", "rounds down"} {
		if !strings.Contains(next[0].Findings, want) {
			t.Errorf("the hand-over does not say %q:\n%s", want, next[0].Findings)
		}
	}
	for _, other := range []store.ReplayInputs{{Role: "reviewer", Reports: reports}, {Role: "builder", Reports: reports}} {
		round := 3
		if other.Role == "builder" {
			round = 4
		}
		for _, f := range shiftBriefing(other, round) {
			if f.Role == "builder" {
				t.Errorf("the %s of round %d reads a report that was taken over: %q", other.Role, round, f.Findings)
			}
		}
	}
	reports[0].Writes = false
	if got := shiftBriefing(store.ReplayInputs{Role: "builder", Reports: reports}, 2)[0].Findings; strings.Contains(got, "branch") {
		t.Errorf("a reader is told about a branch it cannot push to:\n%s", got)
	}
}
