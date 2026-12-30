package harness

import (
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestFitFindings_SaysWhichPullRequestToMergeFirst(t *testing.T) {
	fit := work.Fit{Beside: []work.PullRequestBeside{
		{Number: 3, Shared: []string{"a.go"}},
		{Number: 4, URL: "https://forge.example/o/r/pulls/4", Conflicts: []string{"a.go", "odd`name\n# x.go"}, GoesFirst: true},
		{Number: 9, Conflicts: []string{"b.go"}},
	}}
	got := FitFindings(fit)
	for _, want := range []string{FitHeading,
		"- It conflicts with https://forge.example/o/r/pulls/4 in `a.go`, `odd'name # x.go`. Merge that one first; this pull request then has to take it in.",
		"- It conflicts with pull request 9 in `b.go`. Merge this pull request first; the other one then has to take it in."} {
		if !strings.Contains(got, want) {
			t.Errorf("findings lack %q:\n%s", want, got)
		}
	}
	if rest, cut := CutFit("What the agent said.\n\n" + got); rest != "What the agent said." || cut != got {
		t.Errorf("cut into %q and %q", rest, cut)
	}
	if rest, cut := CutFit("See " + FitHeading); rest != "See "+FitHeading || cut != "" {
		t.Errorf("a mention of the heading was cut out: %q", cut)
	}
	if strings.Contains(got, "pulls/3") || strings.Contains(got, "request 3") {
		t.Errorf("findings name a pull request that fits:\n%s", got)
	}
	if got := FitFindings(work.Fit{Beside: fit.Beside[:1], Untried: 2}); got != "" {
		t.Errorf("a pull request that fits has findings:\n%s", got)
	}
}

// ADR-0226: what a worker is sent and reports about the open pull requests is
// on the published contract, and a result without the head it holds for is not.
func TestOpenPullRequestBodies_MatchTheContract(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	fit := func(b work.PullRequestBeside) OutcomeReport {
		return OutcomeReport{Outcome: work.OutcomePROpened, Summary: "done", Delivery: &Delivery{Repository: "o/r", Branch: "agent/vik-7",
			Observed: DeliveryOpened, Number: 7, Head: sha, Fit: &work.Fit{Beside: []work.PullRequestBeside{b}, Untried: 1}}}
	}
	whole := work.PullRequestBeside{Number: 4, URL: "u", Head: sha, Draft: true, Shared: []string{"a.go"}, Conflicts: []string{"a.go"}, GoesFirst: true}
	briefed := work.Checkpoint{Phase: work.PhaseBriefed, Branch: "agent/vik-7", Board: &work.BoardBriefing{
		Sections: []work.BriefingSection{{Name: work.SectionOpenPullRequests, Budget: 4000, Bytes: 120, Items: 2}}}}
	for name, c := range map[string]struct {
		def  string
		body any
	}{
		"a list":            {"run-api.v1.schema.json#/$defs/openPullRequestsResponse", work.OpenPullRequestsResponse{PullRequests: []work.OpenPullRequest{{Number: 4, URL: "u", Title: "t", Branch: "b", Base: "main", Draft: true, WorkItem: "VIK-4"}, {Number: 2, Branch: "c", Base: "main"}}, Omitted: 3}},
		"an empty list":     {"run-api.v1.schema.json#/$defs/openPullRequestsResponse", work.OpenPullRequestsResponse{PullRequests: []work.OpenPullRequest{}}},
		"a conflict":        {"outcomereport.v1.schema.json", fit(whole)},
		"one that fits":     {"outcomereport.v1.schema.json", fit(work.PullRequestBeside{Number: 4, Head: sha, Shared: []string{"a.go"}})},
		"a briefed section": {"checkpoint.v1.schema.json", briefed},
	} {
		if err := validate(t, compileSchema(t, c.def), c.body); err != nil {
			t.Errorf("%s violates the contract: %v", name, err)
		}
	}
	headless := whole
	headless.Head = ""
	if err := validate(t, compileSchema(t, "outcomereport.v1.schema.json"), fit(headless)); err == nil {
		t.Error("a trial merge without the head it was made at validated")
	}
}
