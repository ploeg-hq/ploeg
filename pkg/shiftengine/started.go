package shiftengine

import (
	"context"
	"fmt"
	"strconv"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// workItemLink fills the deployment's Work Item template (ReportLinks.WorkItem,
// PLOEG_REPORT_WORK_ITEM_URL) for one Work Item. It is "" when no template is
// configured or the template needs a value this call does not have, the same
// rule the usage report applies.
func workItemLink(links ReportLinks, workItemID int64) string {
	if workItemID <= 0 {
		return ""
	}
	href, ok := fillLink(links.WorkItem, map[string]string{"{id}": fmt.Sprint(workItemID)})
	if !ok {
		return ""
	}
	return href
}

// PrivateWorkItemLink is the link that follows a Work Item, for text that ends
// up in its repository: commits and the pull request. It is "" unless the
// forge says that the repository is private, because everybody who reads a
// public one would learn the address of this deployment's console.
func (e *Engine) PrivateWorkItemLink(ctx context.Context, item work.WorkItem) string {
	id, err := strconv.ParseInt(item.ID, 10, 64)
	if err != nil || item.Target == nil {
		return ""
	}
	link := workItemLink(e.ReportLinks, id)
	if link == "" {
		return ""
	}
	fp, skip := e.forgeOf(*item.Target)
	if skip != "" {
		return ""
	}
	repo := item.Target.Owner + "/" + item.Target.Repo
	private, err := provider.RepositoryIsPrivate(ctx, fp, repo)
	if err != nil {
		e.Log.Warn("commits and pull request do not link the work item: repository visibility read failed", "work_item", id, "repo", repo, "err", err)
		return ""
	}
	if !private {
		return ""
	}
	return link
}

// startedMessage is what the tracker item is told when a Shift opens on it.
// Its one job is to carry the link a deployment configured for following a
// Work Item; without a link the status write says enough, and false means
// nothing is posted. Pure, so the wording is table-testable.
func startedMessage(team, link string) (string, bool) {
	if link == "" {
		return "", false
	}
	return fmt.Sprintf("Ploeg started working this item with Team %s.\n\n**Follow it:** %s\n", team, link), true
}
