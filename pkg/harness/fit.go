package harness

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// FitHeading opens the part of a writing Run's findings that names the open
// pull requests its own conflicts with (ADR-0226).
const FitHeading = "### Ploeg fit beside other open pull requests"

// FitFindings says which open pull requests a delivered one conflicts with and
// in which order to merge them. It is empty when it fits beside all of them.
// Each one stands as its bare address, which every forge shows as its own
// reference: "#4" would name an issue on GitLab.
func FitFindings(fit work.Fit) string {
	conflicting := fit.Conflicting()
	if len(conflicting) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(FitHeading + "\n\nPloeg merged this pull request on trial with the others open on the same base branch:\n\n")
	for _, c := range conflicting {
		order := "Merge this pull request first; the other one then has to take it in."
		if c.GoesFirst {
			order = "Merge that one first; this pull request then has to take it in."
		}
		fmt.Fprintf(&b, "- It conflicts with %s in %s. %s\n", cmp.Or(c.URL, fmt.Sprintf("pull request %d", c.Number)), codePaths(c.Conflicts), order)
	}
	return strings.TrimSpace(b.String())
}

// CutFit splits a Run's findings into what FitFindings wrote and the rest.
func CutFit(findings string) (rest, fit string) {
	at := strings.LastIndex(findings, FitHeading)
	if at < 0 || at > 0 && findings[at-1] != '\n' {
		return findings, ""
	}
	return strings.TrimSpace(findings[:at]), findings[at:]
}

func codePaths(paths []string) string {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = "`" + strings.ReplaceAll(strings.Join(strings.Fields(p), " "), "`", "'") + "`"
	}
	return strings.Join(quoted, ", ")
}
