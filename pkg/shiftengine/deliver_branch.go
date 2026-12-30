package shiftengine

import (
	"context"
	"errors"
	"fmt"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// DeliverBranch reads from the forge which pull request is open on pr.Branch
// of the Work Item's repository, and opens it when there is none and the
// branch holds work (ADR-0230). provider.ErrNothingPushed reports a branch
// without any. The caller judges whether the head it names is new.
func (e *Engine) DeliverBranch(ctx context.Context, item work.WorkItem, pr provider.NewPullRequest) (harness.Delivery, error) {
	if item.Target == nil {
		return harness.Delivery{}, errors.New("the work item has no resolved repository")
	}
	fp, skip := e.forgeOf(*item.Target)
	if skip != "" {
		return harness.Delivery{}, errors.New(skip)
	}
	repo := item.Target.Owner + "/" + item.Target.Repo
	link, err := provider.EnsurePullRequest(ctx, fp, repo, pr)
	if err != nil {
		return harness.Delivery{}, err
	}
	number := harness.PullRequestIn(link, repo)
	if number == 0 {
		return harness.Delivery{}, fmt.Errorf("forge %s named %q as the pull request on %s of %s", fp.Name(), link, pr.Branch, repo)
	}
	facts, err := fp.PullRequestFacts(ctx, repo, number)
	if err != nil {
		return harness.Delivery{}, err
	}
	return harness.Delivery{Forge: e.forgeID(*item.Target), Repository: repo, Branch: pr.Branch, Observed: harness.DeliveryUnknown,
		Number: number, URL: link, Head: facts.HeadSHA}, nil
}
