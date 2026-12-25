package taskprompt

import (
	"strings"
	"testing"
)

// A second round repaired one line of an invoice, its account said only that,
// and nobody read any more that the invoice number was still missing.
func TestAWriterThatContinuesEarlierWorkAccountsForAllOfIt(t *testing.T) {
	const whole = "So both fields cover the whole change as the pull request holds it now,\n  not just what you did this round"
	for name, prompt := range map[string]string{
		"an open pull request":                Compose(hostileSpec(), true, "https://forge.example/o/r/pulls/7", false),
		"a branch without a pull request yet": Compose(hostileSpec(), true, "", true),
	} {
		if !strings.Contains(prompt, whole) {
			t.Errorf("with %s the writer is not told to describe the whole change", name)
		}
	}
	if first := Compose(hostileSpec(), true, "", false); strings.Contains(first, "Earlier rounds worked on this too") {
		t.Error("the first writer has no earlier round")
	}
	if reviewer := Compose(hostileSpec(), false, "https://forge.example/o/r/pulls/7", true); strings.Contains(reviewer, "both fields cover the whole change") {
		t.Error("a reviewer writes no account")
	}
}
