package shiftengine

import (
	"context"
	"errors"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// endedTask is a tracker task a person closed or deleted while agents worked
// on it. A deleted one takes no comment.
type endedTask struct {
	tracker provider.TrackerProvider
	item    work.WorkItem
	deleted bool
}

// closedTask returns the Shift's tracker task when a person closed or deleted
// it while this Shift worked on it and did not open it again, else nil. The
// recorded event says when: a task that was already closed when it was handed
// over is work a person asked for.
func (e *Engine) closedTask(ctx context.Context, si store.ShiftInfo) *endedTask {
	noted, err := e.Store.TaskClosedDuringShift(ctx, si.ID)
	if err != nil {
		e.Log.Error("closed tracker task check failed", "shift", si.ID, "err", err)
	}
	if err != nil || !noted {
		return nil
	}
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err != nil {
		e.Log.Error("closed tracker task check failed", "shift", si.ID, "err", err)
		return nil
	}
	tracker, ok := e.Trackers[item.Provider]
	if !ok {
		return nil
	}
	readCtx, cancel := context.WithTimeout(ctx, trackerRecheckTimeout)
	defer cancel()
	current, err := tracker.FetchItem(readCtx, item.ExternalID)
	if errors.Is(err, provider.ErrNotFound) {
		return &endedTask{tracker: tracker, item: item, deleted: true}
	}
	if err != nil {
		e.Log.Warn("closed tracker task check: task read failed", "shift", si.ID, "external_id", item.ExternalID, "err", err)
		return nil
	}
	if !current.Closed {
		return nil
	}
	return &endedTask{tracker: tracker, item: item}
}

// settleClosedTask ends work whose task a person closed while agents worked on
// it. The task keeps the status the person gave it, and the person hears only
// about a pull request that is left behind.
func (e *Engine) settleClosedTask(ctx context.Context, si store.ShiftInfo) bool {
	task := e.closedTask(ctx, si)
	if task == nil {
		return false
	}
	settled, err := e.Store.SettleClosedInTracker(ctx, si.WorkItemID, "tracker:"+task.item.Provider)
	if err != nil {
		e.Log.Error("closed tracker task settle failed", "work_item", si.WorkItemID, "err", err)
	}
	if err != nil || !settled.Withdrawn {
		return false
	}
	e.Log.Info("work item settled: its task was closed in the tracker", "work_item", si.WorkItemID, "provider", task.item.Provider, "deleted", task.deleted)
	if task.deleted || si.OwnWork {
		return true
	}
	if link := e.openPullRequest(ctx, si, task.item); link != "" {
		if err := task.tracker.Comment(ctx, task.item.ExternalID, closedTaskMessage(link)); err != nil {
			e.Log.Error("tracker comment failed", "shift", si.ID, "external_id", task.item.ExternalID, "err", err)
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
		"Close it if nobody needs it. To go on, open this task again, take Ploeg's account off it and assign it again."
}
