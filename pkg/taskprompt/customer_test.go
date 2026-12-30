package taskprompt

import (
	"strings"
	"testing"
)

// A task quotes a customer's mail, the agent uses it as a test case, and a
// name and a telephone number stay in the repository's history for good.
func TestEveryRunIsToldToKeepWhoTheCustomerIsOutOfWhatItWrites(t *testing.T) {
	for name, prompt := range map[string]string{
		"writer":            Compose(hostileSpec(), true, "", false),
		"writer in rework":  Compose(hostileSpec(), true, "https://forge.example/o/r/pulls/7", false),
		"reviewer":          Compose(hostileSpec(), false, "https://forge.example/o/r/pulls/7", true),
		"reader up front":   Compose(hostileSpec(), false, "", false),
		"repository writer": Compose(prepareSpec(), true, "", false),
	} {
		if n := strings.Count(prompt, "The Work Item can quote a customer. Never write their name, e-mail address,"); n != 1 {
			t.Errorf("%s is told %d times to keep a customer's details out, want once", name, n)
		}
	}
}

func TestOnlyAReviewerIsToldToLookForACustomersDetailsInTheChange(t *testing.T) {
	const look = "Where the change under review holds such details, that must change"
	if reviewer := Compose(hostileSpec(), false, "https://forge.example/o/r/pulls/7", true); !strings.Contains(reviewer, look) {
		t.Error("the reviewer does not look for a customer's details in the change")
	}
	if writer := Compose(hostileSpec(), true, "", false); strings.Contains(writer, look) {
		t.Error("a writer reviews no change")
	}
}

// Without this a writer asked "which products have no VAT?" changes the
// code, or stops as stuck, and the person who asked gets no answer.
func TestAWriterAnswersAWorkItemThatOnlyAsksAQuestion(t *testing.T) {
	prompt := Compose(hostileSpec(), true, "", false)
	if !strings.Contains(prompt, "A Work Item that only asks a question wants an answer and no change.") {
		t.Fatal("the writer is not told how to answer a question")
	}
	if reader := Compose(hostileSpec(), false, "", true); strings.Contains(reader, "only asks a question") {
		t.Fatal("a reviewer writes no solution, so the sentence is not for it")
	}
}
