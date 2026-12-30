package work

import "testing"

func TestAFitIsSummedUpInOneResult(t *testing.T) {
	merges, conflicts := PullRequestBeside{Number: 11}, PullRequestBeside{Number: 12, Conflicts: []string{"a.go"}}
	seen := map[FitResult]bool{}
	for name, c := range map[string]struct {
		fit  Fit
		want FitResult
		met  bool
	}{
		"no other changes its files":        {Fit{}, FitAlone, false},
		"one could not be read":             {Fit{Untried: 1}, FitUnknown, false},
		"merges with each":                  {Fit{Beside: []PullRequestBeside{merges}, Untried: 1}, FitFits, true},
		"conflicts with one of them":        {Fit{Beside: []PullRequestBeside{merges, conflicts}}, FitConflicts, true},
		"the further turn solved it":        {Fit{Beside: []PullRequestBeside{merges}, Asked: []int{11}}, FitFitsAfterTurn, true},
		"the further turn left the file":    {Fit{Asked: []int{12}}, FitFitsAfterTurn, true},
		"the further turn did not solve it": {Fit{Beside: []PullRequestBeside{conflicts}, Asked: []int{12}}, FitConflictsAfterTurn, true},
	} {
		got := c.fit.Result()
		if got != c.want || got.MetOpenWork() != c.met {
			t.Errorf("%s: result = %s (met open work %v), want %s (%v)", name, got, got.MetOpenWork(), c.want, c.met)
		}
		seen[got] = true
	}
	for _, result := range FitResults() {
		if !seen[result] {
			t.Errorf("no case ends in %s", result)
		}
	}
}
