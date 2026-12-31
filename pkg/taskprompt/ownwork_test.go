package taskprompt

import (
	"strings"
	"testing"
)

func TestAReviewerOfAPersonsOwnWorkWritesToThatPerson(t *testing.T) {
	const pr = "https://forge.example/o/r/pulls/7"
	own := hostileSpec()
	own.WorkItem.OwnWork = true
	toPerson := Compose(own, false, pr, true)
	for _, want := range []string{"person made this change themselves and reads your review", "A request for changes leaves the work with the\n  person who made the change", pr} {
		if !strings.Contains(toPerson, want) {
			t.Errorf("the reviewer is not told %q", want)
		}
	}
	for _, wrong := range []string{"Another agent acts on them", "sends the work back to the"} {
		if strings.Contains(toPerson, wrong) {
			t.Errorf("the reviewer is told %q, which does not happen here", wrong)
		}
	}
	if agents := Compose(hostileSpec(), false, pr, true); !strings.Contains(agents, "sends the work back to the\n  writer once more") {
		t.Error("a reviewer of an agent's change is no longer told what its verdict does")
	}
}
