package shiftengine

import (
	"context"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

// readCommit is the commit of the pull request a reading Run judged, empty
// when it read none or its worker did not say.
func readCommit(r store.RunReport) string {
	if r.Writes || r.Delivery == nil || r.Delivery.Number == 0 {
		return ""
	}
	return r.Delivery.HeadBefore
}

// changedSinceReview returns the commit the last review read and the one the
// pull request stands at now, when a push in between changed the work. Both
// are empty when the review still covers it, or when there was no review.
func (e *Engine) changedSinceReview(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) (read, now string) {
	review := lastReview(reports)
	if review == nil || readCommit(*review) == "" {
		return "", ""
	}
	fp, repo, pr, skip := e.pullRequestThread(ctx, si, reports)
	if skip != "" {
		return "", ""
	}
	read, now = readCommit(*review), review.Delivery.Head
	facts, err := fp.PullRequestFacts(ctx, repo, pr)
	if err != nil {
		e.Log.Warn("the pull request's head is unknown; the task names the one the review ended on", "shift", si.ID, "pr", pr, "err", err)
	} else if facts.HeadSHA != "" {
		now = facts.HeadSHA
	}
	if now == "" || strings.EqualFold(read, now) {
		return "", ""
	}
	if reader, can := fp.(provider.SameChangeReader); can {
		same, err := reader.SameChange(ctx, repo, pr, now, []string{read})
		if err != nil {
			e.Log.Warn("whether the pull request was only rebased after its review is unknown", "shift", si.ID, "pr", pr, "err", err)
		}
		if same {
			return "", ""
		}
	}
	return read, now
}
