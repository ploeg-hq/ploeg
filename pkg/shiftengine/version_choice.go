package shiftengine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/forgefacts"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// ErrNoPullRequestFound reports a version whose pull request Ploeg cannot
// find on the forge.
var ErrNoPullRequestFound = errors.New("Ploeg found no pull request of this version")

// change is the pull request of a Work Item and the forge it is on. number is
// zero when the Work Item never opened one.
type change struct {
	item            work.WorkItem
	repository, url string
	number          int
	forge           provider.ForgeProvider
	unreachable     string
}

// changeOf finds the pull request of a Work Item: what a Run says it
// delivered, else what the forge told Ploeg, else the open one on its branch.
func (e *Engine) changeOf(ctx context.Context, workItemID int64) (change, error) {
	item, err := e.Store.WorkItem(ctx, workItemID)
	if err != nil || item.Target == nil {
		return change{item: item}, err
	}
	c := change{item: item, repository: item.Target.Owner + "/" + item.Target.Repo}
	c.forge, c.unreachable = e.forgeOf(*item.Target)
	reports, err := e.Store.LastDelivery(ctx, workItemID, 0)
	if err != nil {
		return c, err
	}
	if c.url, c.number = pullRequest(reports, c.repository); c.number != 0 {
		return c, nil
	}
	if c.number, err = e.Store.LastPullRequest(ctx, workItemID); err != nil || c.number != 0 {
		return c, err
	}
	closer, can := c.forge.(provider.PullRequestCloser)
	if !can {
		return c, nil
	}
	branch, err := e.Store.WorkBranch(ctx, workItemID, item)
	if err != nil {
		return c, err
	}
	if open, err := closer.OpenPullRequests(ctx, c.repository, branch); err == nil && len(open) > 0 {
		c.number = open[0]
	}
	return c, nil
}

func (c change) preparer() (provider.PullRequestPreparer, error) {
	if c.unreachable != "" {
		return nil, errors.New(c.unreachable)
	}
	if c.number == 0 {
		return nil, ErrNoPullRequestFound
	}
	preparer, ok := c.forge.(provider.PullRequestPreparer)
	if !ok {
		return nil, errors.New("forge provider " + c.forge.Name() + " cannot reopen a pull request or take its draft mark off")
	}
	return preparer, nil
}

// ReopenVersion opens the pull request of a stopped version again. One that
// is still open stays as it is, and one that was merged is
// store.ErrVersionMerged.
func (e *Engine) ReopenVersion(ctx context.Context, workItemID int64) error {
	c, err := e.changeOf(ctx, workItemID)
	if err != nil {
		return err
	}
	preparer, err := c.preparer()
	if err != nil {
		return err
	}
	switch state, err := c.forge.PullRequestState(ctx, c.repository, c.number); {
	case err != nil:
		return err
	case state == provider.PullRequestOpen:
		return nil
	case state == provider.PullRequestMerged:
		return store.ErrVersionMerged
	}
	return preparer.ReopenPullRequest(ctx, c.repository, c.number)
}

// HandVersionOver takes the draft mark off the pull request of the chosen
// version, so that people can review and merge it.
func (e *Engine) HandVersionOver(ctx context.Context, workItemID int64) store.ChosenPullRequest {
	c, err := e.changeOf(ctx, workItemID)
	out := store.ChosenPullRequest{Repository: c.repository, URL: c.url, Number: c.number}
	if err == nil {
		var preparer provider.PullRequestPreparer
		if preparer, err = c.preparer(); err == nil {
			err = preparer.MarkPullRequestReady(ctx, c.repository, c.number)
		}
	}
	if err != nil {
		out.Error = err.Error()
		e.Log.Error("chosen version: its pull request may still be a draft", "work_item", workItemID, "repo", c.repository, "pr", c.number, "err", err)
		return out
	}
	out.Ready = true
	facts, err := c.forge.PullRequestFacts(ctx, c.repository, c.number)
	if err != nil {
		e.Log.Warn("chosen version: its pull request was not read again", "work_item", workItemID, "repo", c.repository, "pr", c.number, "err", err)
		return out
	}
	_, _ = recordPullRequest(ctx, e.Store, e.Log, c.forge,
		forgefacts.PullRequest{Forge: c.forge.Name(), Repo: c.repository, Number: c.number, WorkItemID: workItemID}, facts)
	return out
}

// TellTaskOfChoice says on the tracker which version a person chose, and moves
// the task to what that version waits for.
func (e *Engine) TellTaskOfChoice(ctx context.Context, workItemID int64, by string, pr store.ChosenPullRequest) {
	item, err := e.Store.WorkItem(ctx, workItemID)
	if err != nil {
		e.Log.Error("tracker write-back skipped: work item read failed", "work_item", workItemID, "err", err)
		return
	}
	tp, ok := e.Trackers[item.Provider]
	if !ok {
		return
	}
	if err := tp.SetStatus(ctx, item.ExternalID, item.State); err != nil {
		e.Log.Error("tracker status write failed", "work_item", workItemID, "external_id", item.ExternalID, "err", err)
	}
	if err := tp.Comment(ctx, item.ExternalID, choiceMessage(item, by, pr)); err != nil {
		e.Log.Error("tracker comment failed", "work_item", workItemID, "external_id", item.ExternalID, "err", err)
	}
}

func choiceMessage(item work.WorkItem, by string, pr store.ChosenPullRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**This task goes on with the version %s.** It was chosen by %s. Ploeg closes the pull requests of the other versions and keeps their branches.\n\n",
		versionBy(item), work.PersonName(by))
	if pr.URL != "" {
		fmt.Fprintf(&b, "**Pull request:** %s\n\n", pr.URL)
	}
	switch {
	case item.State == work.StateActive || item.State == work.StateQueued:
		b.WriteString("An agent still works on it.\n")
	case item.State == work.StateAwaitingReview:
		b.WriteString("Please review and merge; the agents never merge their own work.\n")
	default:
		b.WriteString("Ploeg stopped on it before it was ready. Read what is still open on the pull request before you merge it.\n")
	}
	if !pr.Ready {
		b.WriteString("\nPloeg could not take the draft mark off it. Mark it as ready on the forge.\n")
	}
	return b.String()
}
