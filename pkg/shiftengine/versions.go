package shiftengine

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// VersionSettler withdraws the versions of a task that is decided (ADR-0215,
// ADR-0233).
type VersionSettler interface {
	SettleVersions(ctx context.Context)
}

// toldAbout returns the Work Item whose tracker task hears about item: item
// itself, or for a version the first version of its task, because only that
// one has a task on the tracker.
func toldAbout(ctx context.Context, st *store.Store, item work.WorkItem) (work.WorkItem, error) {
	if item.VersionOf == "" {
		return item, nil
	}
	first, err := strconv.ParseInt(item.VersionOf, 10, 64)
	if err != nil {
		return item, err
	}
	return st.WorkItem(ctx, first)
}

// statusAfterStop is what the task of a Work Item waits for once that Work
// Item stopped for a person. It is about the task and not about one version of
// it: another one may wait for a review, or an agent may still work on it.
func statusAfterStop(ctx context.Context, st *store.Store, workItemID int64) (work.State, error) {
	others, err := st.OtherVersionStates(ctx, workItemID)
	if err != nil {
		return "", err
	}
	if slices.Contains(others, work.StateAwaitingReview) {
		return work.StateAwaitingReview, nil
	}
	for _, state := range others {
		switch state {
		case work.StateIngested, work.StateQueued, work.StateActive:
			return work.StateActive, nil
		}
	}
	return work.StateNeedsHuman, nil
}

// versionBy says who works on a version, for a person: the agent somebody
// named for the whole task, and who does a Role instead. An agent a person
// made goes by its name, because two of them can share a Harness.
func versionBy(item work.WorkItem) string {
	harness := func(key string) string { return "`" + untrusted.PlainText(key) + "`" }
	var roles []string
	for _, c := range item.RoleChoices {
		switch role := " as " + untrusted.PlainText(c.Role); {
		case c.Agent.Name != "":
			roles = append(roles, untrusted.PlainText(c.Agent.Name)+role)
		case c.Harness != "" && c.Harness != item.Harness:
			roles = append(roles, harness(c.Harness)+role)
		}
	}
	switch {
	case item.Harness != "":
		return "by " + strings.Join(append([]string{harness(item.Harness)}, roles...), ", ")
	case len(roles) > 0:
		return "with " + strings.Join(roles, ", ")
	default:
		return "by the Team's own agent"
	}
}

// CloseSupersededPullRequest closes the pull request of a version Ploeg
// withdrew because a person merged another version of the same task, or chose
// it to go on with. Its branch stays.
func (e *Engine) CloseSupersededPullRequest(ctx context.Context, v store.SupersededVersion) store.VersionSuperseded {
	chosen := v.Reason == store.CloseReasonAnotherVersionChosen
	c := e.closeDelivered(ctx, v.WorkItemID, "superseded version", e.supersededComment(ctx, v.ByID, chosen))
	return store.VersionSuperseded{WorkItemID: v.WorkItemID, ByID: v.ByID, Chosen: chosen, Repository: c.repository,
		PullRequest: c.number, PullRequestURL: c.url, Closed: c.closed, Error: c.err}
}

func (e *Engine) supersededComment(ctx context.Context, byID int64, chosen bool) string {
	why, next := "another version of the same task was merged", "Reopen the pull request if you still need something from it."
	if chosen {
		why, next = "a person goes on with another version of the same task", "Choose this version instead, where you compared them, and Ploeg opens it again."
	}
	if item, err := e.Store.WorkItem(ctx, byID); err == nil && item.Target != nil {
		if reports, err := e.Store.LastDelivery(ctx, byID, 0); err == nil {
			if link, _ := e.deliveredPullRequest(item, reports); link != "" {
				why += ": " + link
			}
		}
	}
	return fmt.Sprintf("Ploeg closed this pull request because %s\n\nIts branch is kept. %s\n", why, next)
}

// trackerTask is the tracker task that hears about a pull request: the item's
// own, or for a version that of the first version of its task.
func (w *ReviewWatch) trackerTask(ctx context.Context, t reviewTarget) (tp provider.TrackerProvider, externalID string, version, ok bool) {
	if tp, ok := w.Trackers[t.item.Provider]; ok {
		return tp, t.item.ExternalID, false, true
	}
	item, err := w.Store.WorkItem(ctx, t.item.WorkItemID)
	if err != nil || item.VersionOf == "" {
		return nil, "", false, false
	}
	first, err := toldAbout(ctx, w.Store, item)
	if err != nil {
		w.log().Error("tracker write-back skipped: first version read failed", "work_item", t.item.WorkItemID, "err", err)
		return nil, "", false, false
	}
	tp, ok = w.Trackers[first.Provider]
	return tp, first.ExternalID, true, ok
}
