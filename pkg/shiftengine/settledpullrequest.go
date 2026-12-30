package shiftengine

import (
	"context"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/forgefacts"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// A person may merge or close a pull request while agents still work on it.
// That answers the work as it does while the Work Item awaits review: the
// Shift ends when its Round does. Another Round would have its writer offer
// the same change again in a second pull request.

const reasonPullRequestMerged = "pull_request_merged"

// closeForSettledPullRequest closes the Shift when a person merged or closed
// the pull request it works on, and reports whether it did. The forge says
// whether that still holds, because a closed pull request can be opened again.
// A prepare Shift is left to the review watch, which also reads the
// repository again after the merge.
func (e *Engine) closeForSettledPullRequest(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) (bool, error) {
	if si.Origin == work.OriginPullRequest || si.Kind == work.KindPrepareRepository {
		return false, nil
	}
	fp, repo, skip := e.targetForge(ctx, si)
	if skip != "" {
		return false, nil
	}
	_, pr := pullRequest(reports, repo)
	if pr == 0 {
		var err error
		if pr, err = e.Store.PullRequestSettledDuringShift(ctx, si.ID); err != nil {
			return false, err
		}
	}
	if pr == 0 {
		return false, nil
	}
	facts, err := fp.PullRequestFacts(ctx, repo, pr)
	if err != nil {
		e.Log.Warn("pull request state unavailable; the shift goes on", "shift", si.ID, "repo", repo, "pr", pr, "err", err)
		return false, nil
	}
	closeReason, message := reasonPullRequestMerged, "a person merged the pull request while agents still worked on it"
	switch facts.State {
	case provider.PullRequestMerged:
	case provider.PullRequestClosed:
		closeReason, message = store.CloseReasonPullRequestClosed, "a person closed the pull request while agents still worked on it"
	default:
		return false, nil
	}
	if err := e.close(ctx, si, closeReason, message, false, reports); err != nil {
		return false, err
	}
	// The review watch follows no pull request that is merged or closed, so
	// this is the last read of it on a forge that sends no webhooks.
	recordPullRequest(ctx, e.Store, e.Log, fp, forgefacts.PullRequest{Forge: fp.Name(), Repo: repo, Number: pr, WorkItemID: si.WorkItemID}, facts) //nolint:errcheck
	if e.OutcomeNotes && !si.OwnWork {
		if err := e.Store.ReviewOutcomeNote(ctx, si.WorkItemID, pr, facts.State == provider.PullRequestMerged, time.Now()); err != nil {
			e.Log.Error("review outcome note not recorded; later Runs miss it", "work_item", si.WorkItemID, "pr", pr, "err", err)
		}
	}
	return true, nil
}

// settledByPerson is the state a merge or a close during the Shift moves the
// Work Item to, the same as during review.
func settledByPerson(closeReason string) (work.State, bool) {
	switch closeReason {
	case reasonPullRequestMerged:
		return work.StateDone, true
	case store.CloseReasonPullRequestClosed:
		return work.StateNeedsHuman, true
	}
	return "", false
}
