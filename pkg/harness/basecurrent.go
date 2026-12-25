package harness

import (
	"fmt"
	"regexp"
	"strings"
)

// BaseSyncHeading opens the part of a writing Run's findings that says how
// its pull request stands to its base branch (ADR-0146).
const BaseSyncHeading = "### Ploeg base sync"

const baseCurrentNote = "The pull request's head `%s` already contains %s, so Ploeg did not rebase it."

var baseCurrentPart = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(BaseSyncHeading) + `\n\n` +
	strings.ReplaceAll(regexp.QuoteMeta(baseCurrentNote), "%s", "[^\n]+") + `$\n*`)

// BaseCurrentNote says that the base branch holds nothing the pull request's
// head misses.
func BaseCurrentNote(head, base string) string {
	return fmt.Sprintf(baseCurrentNote, head, base)
}

// WithoutBaseCurrent returns findings without a base sync part that only says
// nothing had to be done. The Run's record keeps it. To the people a comment
// on the pull request notifies it is no news.
func WithoutBaseCurrent(findings string) string {
	return strings.TrimSpace(baseCurrentPart.ReplaceAllString(findings, ""))
}
