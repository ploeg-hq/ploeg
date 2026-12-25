package shiftengine

import (
	"cmp"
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

// describeHandover adds to n what a person must know about the pull request
// they are asked to merge: that it is a draft, and what no agent reviewed.
func (e *Engine) describeHandover(ctx context.Context, si store.ShiftInfo, reports []store.RunReport, n *trackerNotice) {
	fp, repo, pr, skip := e.pullRequestThread(ctx, si, reports)
	if skip != "" {
		return
	}
	facts, err := fp.PullRequestFacts(ctx, repo, pr)
	if err != nil {
		e.Log.Warn("the pull request was not read before its task asks for a merge", "shift", si.ID, "pr", pr, "err", err)
	}
	n.draft = facts.Draft != nil && *facts.Draft
	n.readCommit, n.newerCommit = e.changedSinceReview(ctx, fp, repo, pr, facts.HeadSHA, reports)
}

// changedSinceReview returns the commit the last review read and the one the
// pull request stands at now, when a push in between changed the work. Both
// are empty when the review still covers it, or when there was no review.
// Without a known head, what the review ended on stands in for it.
func (e *Engine) changedSinceReview(ctx context.Context, fp provider.ForgeProvider, repo string, pr int, head string, reports []store.RunReport) (read, now string) {
	review := lastReview(reports)
	if review == nil || readCommit(*review) == "" {
		return "", ""
	}
	read, now = readCommit(*review), cmp.Or(head, review.Delivery.Head)
	if now == "" || strings.EqualFold(read, now) {
		return "", ""
	}
	if reader, can := fp.(provider.SameChangeReader); can {
		same, err := reader.SameChange(ctx, repo, pr, now, []string{read})
		if err != nil {
			e.Log.Warn("whether the pull request was only rebased after its review is unknown", "repo", repo, "pr", pr, "err", err)
		}
		if same {
			return "", ""
		}
	}
	return read, now
}
