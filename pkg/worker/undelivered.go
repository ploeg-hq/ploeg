package worker

import (
	"context"
	"fmt"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// deliveryReminder asks a writing agent, once and in the session it worked in,
// for the last step of its delivery: the push or the pull request it forgot.
// Without it guardUnpublishedWork can only report the work as lost, and a
// person is asked about commits that went away with the checkout.
type deliveryReminder struct {
	ref      harness.RepoRef
	dir      string
	cloneURL string
	branch   string
	baseline writerBaseline
	token    func(context.Context) string
	pushes   *pushAnswers
}

// ask returns the prompt that names what is missing, or nothing when the work
// is delivered, when the agent itself said it could not finish, and when its
// push was refused: the refusal already told it why. What Ploeg cannot read is
// left to guardUnpublishedWork.
func (d deliveryReminder) ask(ctx context.Context, report harness.OutcomeReport) string {
	if report.Outcome == work.OutcomeStuck || report.Outcome == work.OutcomeFailed {
		return ""
	}
	if d.baseline.branch.err != nil || d.pushes.lastRefusal() != "" {
		return ""
	}
	token := d.token(ctx)
	repo, err := openWorkerRepository(ctx, d.dir, d.cloneURL, token)
	if err != nil {
		return ""
	}
	defer repo.remove()
	head := repo.branchHead(ctx, d.branch)
	if head.err != nil {
		return ""
	}
	if head.commit != d.baseline.branch.commit {
		return d.askForPullRequest(token)
	}
	changes, err := repo.inspect(ctx, d.baseline.start, head.commit)
	if err != nil || !changes.any() {
		return ""
	}
	return fmt.Sprintf(`# Your work has not been delivered

You ended your turn, but branch %[1]s on the forge did not move. Your checkout is
thrown away when this Run ends, so nobody can review what is only there:
%[2]s

Deliver it now:

1. Commit what belongs to the task. Leave out what the task does not need, such
   as build output.
2. Push it: git push origin HEAD:refs/heads/%[1]s
3. An open pull request for this branch takes the push by itself. When there is
   none, open it the way your instructions describe.

Do nothing else. When this change should not be delivered after all, undo it and
say why in your report. Write your report again when it no longer says what you
delivered.
`, d.branch, changes.describe())
}

func (d deliveryReminder) askForPullRequest(token string) string {
	if open, err := findOpenChangeRequest(d.ref, token, d.branch); err != nil || open.URL != "" {
		return ""
	}
	if elsewhere, err := openOntoAnotherBase(d.ref, token, d.branch); err != nil || elsewhere.URL != "" {
		return ""
	}
	return fmt.Sprintf(`# Your pull request is missing

You pushed branch %s, but no pull request is open for it, so nobody can review
your work. Open it now, the way your instructions describe, and do nothing else.
Write your report again when it no longer says what you delivered.
`, d.branch)
}
