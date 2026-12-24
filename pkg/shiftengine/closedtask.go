package shiftengine

import (
	"context"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// closedTask reports whether a person closed the tracker task while this
// Shift worked on it and did not open it again. The recorded event says when:
// a task that was already closed when it was handed over is work a person
// asked for.
func (e *Engine) closedTask(ctx context.Context, si store.ShiftInfo) (provider.TrackerProvider, work.WorkItem, bool) {
	noted, err := e.Store.TaskClosedDuringShift(ctx, si.ID)
	if err != nil {
		e.Log.Error("closed tracker task check failed", "shift", si.ID, "err", err)
	}
	if err != nil || !noted {
		return nil, work.WorkItem{}, false
	}
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err != nil {
		e.Log.Error("closed tracker task check failed", "shift", si.ID, "err", err)
		return nil, work.WorkItem{}, false
	}
	tracker, ok := e.Trackers[item.Provider]
	if !ok {
		return nil, work.WorkItem{}, false
	}
	readCtx, cancel := context.WithTimeout(ctx, trackerRecheckTimeout)
	defer cancel()
	current, err := tracker.FetchItem(readCtx, item.ExternalID)
	if err != nil {
		e.Log.Warn("closed tracker task check: task read failed", "shift", si.ID, "external_id", item.ExternalID, "err", err)
		return nil, work.WorkItem{}, false
	}
	return tracker, item, current.Closed
}

// settleClosedTask ends work whose task a person closed while agents worked on
// it. The task keeps the status the person gave it, and the person hears only
// about a pull request that is left behind.
func (e *Engine) settleClosedTask(ctx context.Context, si store.ShiftInfo) bool {
	tracker, item, closed := e.closedTask(ctx, si)
	if !closed {
		return false
	}
	settled, err := e.Store.SettleClosedInTracker(ctx, si.WorkItemID, "tracker:"+item.Provider)
	if err != nil {
		e.Log.Error("closed tracker task settle failed", "work_item", si.WorkItemID, "err", err)
	}
	if err != nil || !settled.Withdrawn {
		return false
	}
	e.Log.Info("work item settled: its task was closed in the tracker", "work_item", si.WorkItemID, "provider", item.Provider)
	if link := e.openPullRequest(ctx, si, item); link != "" {
		if err := tracker.Comment(ctx, item.ExternalID, closedTaskMessage(link)); err != nil {
			e.Log.Error("tracker comment failed", "shift", si.ID, "external_id", item.ExternalID, "err", err)
		}
	}
	return true
}

func (e *Engine) openPullRequest(ctx context.Context, si store.ShiftInfo, item work.WorkItem) string {
	reports, err := e.Store.RoundReports(ctx, si.ID)
	if err != nil {
		e.Log.Error("closed tracker task: reports read failed", "shift", si.ID, "err", err)
		return ""
	}
	if over, err := e.Store.PullRequestsSettled(ctx, si.WorkItemID); err != nil || over {
		return ""
	}
	link, _ := e.deliveredPullRequest(item, reports)
	return link
}

func closedTaskMessage(pullRequest string) string {
	return "You closed this task while agents worked on it, so Ploeg stopped. Their pull request is still open.\n\n" +
		"Pull request: " + pullRequest + "\n\n" +
		"Close it if nobody needs it. To go on, open this task again and assign it again."
}
