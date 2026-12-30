package provider

import (
	"context"
	"strings"
)

// PullRequestPreparer is implemented by a ForgeProvider that can hand a pull
// request to the people who go on with it (ADR-0233): open one again that was
// closed without merging, and take its draft mark off. Both leave a pull
// request that already stands that way as it is.
type PullRequestPreparer interface {
	ReopenPullRequest(ctx context.Context, repo string, pr int) error
	MarkPullRequestReady(ctx context.Context, repo string, pr int) error
}

// TitleWithoutMark takes the marks a forge reads as a draft off the start of
// a title, compared without case. A title that is nothing but marks comes back
// as it was: no forge takes an empty one.
func TitleWithoutMark(title string, marks []string) string {
	rest := strings.TrimSpace(title)
	for i := 0; i < len(marks); i++ {
		if mark := marks[i]; len(rest) >= len(mark) && strings.EqualFold(rest[:len(mark)], mark) {
			rest, i = strings.TrimSpace(rest[len(mark):]), -1
		}
	}
	if rest == "" {
		return title
	}
	return rest
}
