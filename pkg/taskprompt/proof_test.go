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
		"exact name of the test", `as "Planner", /orders, click "New order", fill "Amount" with "3"`, `choose "Blue" in "Colour"`, "only quoted text\n    is checked", "Not changed:", "Made up:"} {
		if !strings.Contains(opening, want) {
			t.Errorf("the delivery contract lacks %q:\n%s", want, opening)
		}
	}
	if updating := Compose(spec, true, "https://forgejo.example/webgrip/ploeg/pulls/7", true); !strings.Contains(updating, `Keep its "Done when" table in step`) {
		t.Errorf("a later Run may leave the proof out of date:\n%s", updating)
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
}
