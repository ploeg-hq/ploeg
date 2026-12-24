package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func accountOf(t *testing.T, briefing []harness.Finding, role string, round int) string {
	t.Helper()
	for _, f := range briefing {
		if f.Role == role && f.Round == round {
			return f.Findings
		}
	}
	return ""
}

func TestAReviewerIsBriefedWithTheWritersOwnAccount(t *testing.T) {
	reports := []store.RunReport{
		{RunID: 1, Role: "tests", Round: 1, Findings: "no test covers the limit"},
		{RunID: 2, Role: "builder", Round: 2, Writes: true, Problem: "An order of exactly 25 paid delivery.", Solution: "Delivery is free from 25.", Findings: "### Ploeg base sync"},
	}
	briefing := shiftBriefing(store.ReplayInputs{Reports: reports}, 3)
	got := accountOf(t, briefing, "builder", 2)
	for _, want := range []string{"The writer's own account", "Check it against the diff", "An order of exactly 25 paid delivery.", "Delivery is free from 25.", "### Ploeg base sync"} {
		if !strings.Contains(got, want) {
			t.Errorf("the reviewer's briefing lacks %q:\n%s", want, got)
		}
	}
	if got := accountOf(t, briefing, "tests", 1); got != "no test covers the limit" {
		t.Errorf("a reader's findings changed: %q", got)
	}
	if got := accountOf(t, shiftBriefing(store.ReplayInputs{Reports: reports}, 2), "builder", 2); got != "" {
		t.Errorf("a Run of the same round was briefed with the writer's account: %q", got)
	}
}

func TestAFixRoundReplacesTheWritersAccount(t *testing.T) {
	briefing := shiftBriefing(store.ReplayInputs{Reports: []store.RunReport{
		{RunID: 2, Role: "builder", Round: 2, Writes: true, Solution: "Delivery is free above 25."},
		{RunID: 3, Role: "reviewer", Round: 3, Findings: "exactly 25 still pays"},
		{RunID: 4, Role: "builder", Round: 4, Writes: true, Solution: "Delivery is free from 25."},
	}}, 5)
	if got := accountOf(t, briefing, "builder", 2); got != "" {
		t.Errorf("the replaced account is still briefed: %q", got)
	}
	if got := accountOf(t, briefing, "builder", 4); !strings.Contains(got, "Delivery is free from 25.") {
		t.Errorf("the newest account is missing: %q", got)
	}
}

func TestALongWritersAccountLeavesRoomForTheFindings(t *testing.T) {
	briefing := shiftBriefing(store.ReplayInputs{Reports: []store.RunReport{
		{RunID: 2, Role: "builder", Round: 2, Writes: true, Problem: strings.Repeat("é", 9000), Solution: strings.Repeat("s", 9000), Findings: "one check did not run"},
	}}, 3)
	got := accountOf(t, briefing, "builder", 2)
	if n := len([]rune(got)); n > 2*writerAccountLimit+200 {
		t.Errorf("the account takes %d characters", n)
	}
	if !strings.HasSuffix(got, "one check did not run") {
		t.Error("the writer's findings fell off")
	}
}

func TestTheReviewersClaimCarriesWhatTheWriterReported(t *testing.T) {
	reset(t)
	shiftID := shiftFixture(t, "842", 10, []store.Role{{Name: "builder", Writes: true, Cap: 3}})
	plans, err := plan.Parse(`{"bronze": {"pool": "10", "rounds": [
		{"roles": [{"name": "builder", "writes": true, "cap": "3"}]},
		{"roles": [{"name": "reviewer", "cap": "1"}]}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	h := apiServer(t, plans)
	_, writer := postClaim(t, h, `{"team":"bronze","role":"builder","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	rec := postOutcome(t, h, writer.RunToken, harness.OutcomeReport{Outcome: work.OutcomePROpened, Summary: "opened a PR",
		Links: []string{"https://forge.example/acme/shop/pulls/9"}, Problem: "An order of exactly 25 paid delivery.", Solution: "Delivery is free from 25."})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("outcome: %d %s", rec.Code, rec.Body)
	}
	if _, err := testStore.OpenRound(context.Background(), shiftID, 1, []store.Role{{Name: "reviewer", Cap: 1}}); err != nil {
		t.Fatal(err)
	}
	_, reviewer := postClaim(t, h, `{"team":"bronze","role":"reviewer","harness":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	got := accountOf(t, reviewer.Briefing, "builder", 1)
	if !strings.Contains(got, "An order of exactly 25 paid delivery.") || !strings.Contains(got, "Delivery is free from 25.") {
		t.Fatalf("the reviewer was not told what the writer says it changed: %+v", reviewer.Briefing)
	}
}
