package taskprompt

import (
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

const proofTable = "| Done when | Proof | Where to see it |"

func TestAWriterProvesEachAcceptanceCriterionInThePullRequest(t *testing.T) {
	spec := limitedSpec(harness.RunLimits{})
	opening := Compose(spec, true, "", false)
	for _, want := range []string{proofTable, `write "Not proven:"`, `starts with "Proof:" or "Bewijs:"`, "under 120 words",
		"exact name of the test", `as "Planner", /orders, click "New order", fill "Amount" with "3"`, `choose "Blue" in "Colour"`, "only quoted text\n    is checked", "Not changed:", "Made up:",
		`click "Remove" at "Order 12"`, "between\n    backticks", "`v-if` in `OrderHeader.vue`"} {
		if !strings.Contains(opening, want) {
			t.Errorf("the delivery contract lacks %q:\n%s", want, opening)
		}
	}
	updating := Compose(spec, true, "https://forgejo.example/webgrip/ploeg/pulls/7", true)
	for _, want := range []string{`Keep its "Done when" table in step`, "lacks one of the parts below, add it now", proofTable, "Leave a title that is still right"} {
		if !strings.Contains(updating, want) {
			t.Errorf("a later Run may leave the proof out of date or out: it lacks %q:\n%s", want, updating)
		}
	}
	if reading := Compose(spec, false, "", true); strings.Contains(reading, proofTable) {
		t.Errorf("a reading Run is asked for a proof table:\n%s", reading)
	}
}

func TestThePullRequestLinksTheWorkOnlyWhenTheTaskCarriesALink(t *testing.T) {
	spec := limitedSpec(harness.RunLimits{})
	if got := Compose(spec, true, "", false); strings.Contains(got, "Follow this work") {
		t.Errorf("a task without a link asks for one:\n%s", got)
	}
	spec.WorkItemURL = "https://console.example/items/42"
	if got := Compose(spec, true, "", false); !strings.Contains(got, "[Follow this work](https://console.example/items/42)") {
		t.Errorf("the pull request does not link the work:\n%s", got)
	}
	if got := Compose(spec, true, "https://forgejo.example/webgrip/ploeg/pulls/7", true); !strings.Contains(got, "[Follow this work](https://console.example/items/42)") {
		t.Errorf("a later Run is not told which link the pull request must hold:\n%s", got)
	}
}
