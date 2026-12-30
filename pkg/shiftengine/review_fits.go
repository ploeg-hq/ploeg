package shiftengine

import (
	"context"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func inRepository(targets []reviewTarget, forge provider.ForgeProvider, repo string) []int64 {
	var ids []int64
	for _, t := range targets {
		if t.forge == forge && strings.EqualFold(t.repo, repo) {
			ids = append(ids, t.item.WorkItemID)
		}
	}
	return ids
}

// leaveOutOfFits takes a merged or closed pull request out of what is recorded
// of the others in its repository (ADR-0226), so that none of them keeps
// waiting for it.
func (w *ReviewWatch) leaveOutOfFits(ctx context.Context, targets []reviewTarget, forge provider.ForgeProvider, repo string, pr int) {
	ids := inRepository(targets, forge, repo)
	if len(ids) == 0 {
		return
	}
	if err := w.Store.LeaveOutOfFits(ctx, ids, pr); err != nil {
		w.log().Error("review: a closed pull request was not left out of the fits beside it", "repo", repo, "pr", pr, "err", err)
	}
}

// keepFits re-reads the recorded fits against the pull requests that are open
// now. It lists a repository's pull requests only when a fit names one there.
func (w *ReviewWatch) keepFits(ctx context.Context, targets []reviewTarget) {
	ids := make([]int64, len(targets))
	for i, t := range targets {
		ids[i] = t.item.WorkItemID
	}
	fitted, err := w.Store.FittedBeside(ctx, ids)
	if err != nil {
		w.log().Error("review reconcile: fits not read", "err", err)
		return
	}
	fits := slices.DeleteFunc(slices.Clone(targets), func(t reviewTarget) bool { return !slices.Contains(fitted, t.item.WorkItemID) })
	for len(fits) > 0 && ctx.Err() == nil {
		forge, repo := fits[0].forge, fits[0].repo
		here := inRepository(fits, forge, repo)
		fits = slices.DeleteFunc(fits, func(t reviewTarget) bool { return slices.Contains(here, t.item.WorkItemID) })
		lister, ok := forge.(provider.PullRequestLister)
		if !ok {
			continue
		}
		open, err := lister.ListOpenPullRequests(ctx, repo)
		if err != nil {
			w.log().Warn("review reconcile: open pull requests unavailable; the fits stand", "repo", repo, "err", err)
			continue
		}
		heads := make(map[int]string, len(open))
		for _, pr := range open {
			heads[pr.Number] = pr.HeadSHA
		}
		if err := w.Store.KeepFits(ctx, here, heads); err != nil {
			w.log().Error("review reconcile: fits not kept current", "repo", repo, "err", err)
		}
	}
}
