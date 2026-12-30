package shiftengine

import (
	"context"
	"fmt"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/forgefacts"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	reasonNothingChanged = store.CloseReasonNothingChanged
	// reasonNothingLeftToRepair closes a Follow-Up that found its pull request
	// already repaired, by a person or by the source's own next Shift.
	reasonNothingLeftToRepair = "nothing_left_to_repair"
)

// nothingToReview returns the writing Run after which the rest of the plan
// has nothing to read: the Round that just ended changed nothing, only
// reading Roles are left, and the Work Item has no pull request to review,
// because no Shift delivered one or each was merged or closed. A reviewer
// would report stuck or approve, and the person would read that instead of
// why the writer changed nothing.
func (e *Engine) nothingToReview(ctx context.Context, si store.ShiftInfo, tp plan.TeamPlan, reports []store.RunReport) (store.RunReport, bool, error) {
	if si.Round >= len(tp.Rounds) || writesIn(tp.Rounds[si.Round:]) {
		return store.RunReport{}, false, nil
	}
	var writer store.RunReport
	wrote := false
	for _, r := range reports {
		if r.Shadow || !r.Writes {
			continue
		}
		if !changedNothing(r) {
			return store.RunReport{}, false, nil
		}
		if r.Round == si.Round {
			writer, wrote = r, true
		}
	}
	if !wrote {
		return store.RunReport{}, false, nil
	}
	delivered, err := e.Store.LastDelivery(ctx, si.WorkItemID, si.ID)
	if err != nil {
		return store.RunReport{}, false, err
	}
	if len(delivered) == 0 {
		return writer, true, nil
	}
	settled, err := e.Store.PullRequestsSettled(ctx, si.WorkItemID)
	return writer, settled, err
}

// standingPullRequest returns the earlier Shift's delivery when this Shift's
// writers changed nothing and that delivery's pull request is still open, at
// Round 0. The pull request is then as reviewable as before this Shift: a
// person asked for changes, the writer saw nothing to change, and the next
// request for changes must be able to start an agent again.
func (e *Engine) standingPullRequest(ctx context.Context, si store.ShiftInfo, reports []store.RunReport) ([]store.RunReport, error) {
	wrote := false
	for _, r := range reports {
		if !r.Writes || r.Shadow {
			continue
		}
		if !changedNothing(r) {
			return nil, nil
		}
		wrote = true
	}
	if !wrote {
		return nil, nil
	}
	delivered, err := e.Store.LastDelivery(ctx, si.WorkItemID, si.ID)
	if err != nil || len(delivered) == 0 {
		return nil, err
	}
	settled, err := e.Store.PullRequestsSettled(ctx, si.WorkItemID)
	if err != nil || settled {
		return nil, err
	}
	return delivered, nil
}

func (e *Engine) closeUnchanged(ctx context.Context, si store.ShiftInfo, writer store.RunReport, reports []store.RunReport) error {
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err != nil {
		return err
	}
	switch {
	case !item.RepairsPullRequest():
		return e.close(ctx, si, reasonNothingChanged, nothingChangedMessage(writer), false, reports)
	case e.nothingLeftToRepair(ctx, si, item):
		return e.close(ctx, si, reasonNothingLeftToRepair, "", false, reports)
	default:
		return e.close(ctx, si, reasonNothingChanged, repairedNothingMessage(writer), false, reports)
	}
}

// nothingLeftToRepair reports whether the pull request a Follow-Up came for
// merges into its base branch and has no failed or running checks. Anything
// the forge does not say for certain leaves the Follow-Up to a person.
func (e *Engine) nothingLeftToRepair(ctx context.Context, si store.ShiftInfo, followUp work.WorkItem) bool {
	if followUp.Target == nil {
		return false
	}
	fp, skip := e.forgeOf(*followUp.Target)
	if skip != "" {
		return false
	}
	repo := followUp.Target.Owner + "/" + followUp.Target.Repo
	read, reportsMergeability, err := provider.ReadPullRequest(ctx, fp, repo, followUp.SourcePR)
	if err != nil {
		e.Log.Warn("follow-up without a change: pull request read failed", "shift", si.ID, "repo", repo, "pr", followUp.SourcePR, "err", err)
		return false
	}
	if reportsMergeability && (read.Mergeable == nil || !*read.Mergeable) {
		return false
	}
	ci, err := forgefacts.CI(ctx, fp, repo, read.Facts.HeadSHA)
	if err != nil {
		e.Log.Warn("follow-up without a change: commit status read failed", "shift", si.ID, "repo", repo, "pr", followUp.SourcePR, "err", err)
		return false
	}
	return ci == nil || ci.State == provider.CommitSuccess
}

func writesIn(rounds []plan.Round) bool {
	for _, round := range rounds {
		for _, role := range round.Roles {
			if role.Writes {
				return true
			}
		}
	}
	return false
}

// maxAnswerRunes bounds an answer in a tracker comment. It holds several pages;
// the Run's own report keeps every word.
const maxAnswerRunes = 6000

// answeringRun is the writing Run whose words are the outcome of a Shift that
// changed nothing: a question answered, or a reason to leave the code alone.
func answeringRun(closeReason string, reports []store.RunReport) *store.RunReport {
	if closeReason != reasonNothingChanged {
		return nil
	}
	var answer *store.RunReport
	for i, r := range reports {
		if r.Writes && !r.Shadow && strings.TrimSpace(r.Summary) != "" && (answer == nil || r.Round >= answer.Round) {
			answer = &reports[i]
		}
	}
	return answer
}

func answerMessage(answer store.RunReport) string {
	return fmt.Sprintf("Ploeg finished this item without a change, so there is no pull request. The %s says:\n\n%s\n\n"+
		"Close the task if this is what you need. Otherwise say in a comment what is missing, take Ploeg's account off the task and assign it again.\n",
		answer.Role, untrusted.MarkdownQuote(clipped(strings.TrimSpace(answer.Summary), maxAnswerRunes)))
}

func nothingChangedMessage(writer store.RunReport) string {
	return fmt.Sprintf("%s changed nothing in round %d, so there is no pull request to review. It reported: “%s”. "+
		"Close the task if that is right; otherwise say in a comment what is missing, take Ploeg's account off the task and assign it again",
		writer.Role, writer.Round, clipped(oneLine(writer.Summary), maxStuckReasonRunes))
}

func repairedNothingMessage(writer store.RunReport) string {
	return fmt.Sprintf("%s changed nothing in round %d and reported: “%s”",
		writer.Role, writer.Round, clipped(oneLine(writer.Summary), maxStuckReasonRunes))
}
