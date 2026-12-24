package shiftengine

import (
	"context"
	"fmt"

	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const reasonNothingChanged = "nothing_changed"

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
		if r.Outcome != string(work.OutcomeNoChangeNeeded) {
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

func nothingChangedMessage(writer store.RunReport) string {
	return fmt.Sprintf("%s changed nothing in round %d, so there is no pull request to review. It reported: “%s”. "+
		"Close the task if that is right; otherwise say what is missing and assign it again",
		writer.Role, writer.Round, clipped(oneLine(writer.Summary), maxStuckReasonRunes))
}
