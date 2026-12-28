package worker

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const maxNamedUnpublished = 20

var branchReadTimeout = 2 * time.Minute

type branchHead struct {
	commit string
	err    error
}

func (h branchHead) String() string {
	if h.commit == "" {
		return "absent"
	}
	return shortCommit(h.commit)
}

func readBranchHead(ctx context.Context, dir, cloneURL, token, branch string) branchHead {
	readCtx, cancel := context.WithTimeout(ctx, branchReadTimeout)
	defer cancel()
	out, err := runGit(readCtx, dir, cloneURL, token, remoteBranchProbeArgs(branch)...)
	return parseBranchHead(branch, out, err)
}

func readBranchHeadOutsideAnyRepository(ctx context.Context, cloneURL, token, branch string) branchHead {
	readCtx, cancel := context.WithTimeout(ctx, branchReadTimeout)
	defer cancel()
	out, err := runGitOutsideAnyRepository(readCtx, cloneURL, token, "ls-remote", "--exit-code", cloneURL, "refs/heads/"+branch)
	return parseBranchHead(branch, out, err)
}

func parseBranchHead(branch string, out []byte, err error) branchHead {
	switch {
	case err == nil:
		fields := strings.Fields(string(out))
		if len(fields) == 0 {
			return branchHead{err: fmt.Errorf("git ls-remote listed nothing for %s", branch)}
		}
		return branchHead{commit: fields[0]}
	case remoteBranchAbsent(err):
		return branchHead{}
	default:
		return branchHead{err: fmt.Errorf("git ls-remote %s: %v: %s", branch, err, strings.TrimSpace(tail(out, 400)))}
	}
}

type writerBaseline struct {
	start  string
	branch branchHead
}

func recordWriterBaseline(ctx context.Context, dir, cloneURL, token, branch string) (writerBaseline, error) {
	out, err := runGit(ctx, dir, "", "", "rev-parse", "HEAD")
	if err != nil {
		return writerBaseline{}, fmt.Errorf("git rev-parse HEAD: %v: %s", err, tail(out, 400))
	}
	return writerBaseline{
		start:  strings.TrimSpace(string(out)),
		branch: readBranchHead(ctx, dir, cloneURL, token, branch),
	}, nil
}

type deliveryCheck struct {
	writes   bool
	dir      string
	cloneURL string
	token    string
	branch   string
	baseline writerBaseline
	prErr    error
	// otherBase says which open pull request of the branch targets another
	// branch than the Work Item's base; empty when none does.
	otherBase string
	// pushRefusal says who refused the Run's newest push and why; empty when
	// it arrived, or when there was none.
	pushRefusal string
	// onlyOthersPushed is set when the branch moved during the Run and the
	// Run pushed nothing.
	onlyOthersPushed bool
}

type checkoutChanges struct {
	commits []string
	files   []string
}

func (c checkoutChanges) any() bool { return len(c.commits) > 0 || len(c.files) > 0 }

func (c checkoutChanges) describe() string {
	var parts []string
	if n := len(c.commits); n > 0 {
		parts = append(parts, fmt.Sprintf("%d commit(s) not on the forge: %s", n, strings.Join(capList(c.commits), "; ")))
	}
	if n := len(c.files); n > 0 {
		parts = append(parts, fmt.Sprintf("%d uncommitted path(s): %s", n, strings.Join(capList(c.files), ", ")))
	}
	return strings.Join(parts, ". ")
}

func capList(xs []string) []string {
	if len(xs) <= maxNamedUnpublished {
		return xs
	}
	return append(append([]string{}, xs[:maxNamedUnpublished]...), fmt.Sprintf("and %d more", len(xs)-maxNamedUnpublished))
}

func creditPushToOpenPullRequest(ctx context.Context, report harness.OutcomeReport, c deliveryCheck, updated harness.OutcomeReport) harness.OutcomeReport {
	if !c.writes || report.Outcome != work.OutcomeNoChangeNeeded || c.baseline.branch.err != nil {
		return report
	}
	head := readBranchHeadOutsideAnyRepository(ctx, c.cloneURL, c.token, c.branch)
	if head.err != nil || head.commit == "" || head.commit == c.baseline.branch.commit {
		return report
	}
	report.Outcome, report.Summary, report.Links, report.Checkpoint = updated.Outcome, updated.Summary, updated.Links, updated.Checkpoint
	return report
}

func guardUnpublishedWork(ctx context.Context, report harness.OutcomeReport, c deliveryCheck) harness.OutcomeReport {
	if !c.writes {
		return report
	}
	if report.Outcome == work.OutcomePROpened {
		return guardEmptyPullRequest(ctx, report, c)
	}
	if report.Outcome != work.OutcomeNoChangeNeeded && report.Outcome != work.OutcomePRUpdated {
		return report
	}
	stuck := func(summary, reason string) harness.OutcomeReport {
		report.Outcome = work.OutcomeStuck
		report.Summary = summary
		report.StuckReason = reason
		report.Verdict = ""
		return report
	}
	unknown := func(err error) harness.OutcomeReport {
		report.FailureReason = string(work.FailureInfraNode)
		return stuck("Ploeg could not confirm what the writer delivered",
			"Ploeg could not read the forge, so whether this Run pushed or opened a pull request is unknown: "+err.Error())
	}
	if c.prErr != nil {
		return unknown(fmt.Errorf("pull request lookup on %s: %w", c.branch, c.prErr))
	}
	if c.baseline.branch.err != nil {
		return unknown(c.baseline.branch.err)
	}
	repo, err := openWorkerRepository(ctx, c.dir, c.cloneURL, c.token)
	if err != nil {
		return stuck("could not inspect the writer's checkout for unpublished changes", err.Error())
	}
	defer repo.remove()
	after := repo.branchHead(ctx, c.branch)
	if after.err != nil {
		return unknown(after.err)
	}
	moved := after.commit != c.baseline.branch.commit
	if moved && report.Outcome == work.OutcomePRUpdated {
		if c.onlyOthersPushed {
			report.Summary = "someone else pushed to the open pull request while this agent worked; the agent pushed nothing"
			if left, err := repo.inspect(ctx, c.baseline.start, after.commit); err == nil && left.any() {
				report.Summary += ", and left its own work behind: " + left.describe()
			}
		}
		return report
	}
	if moved && c.otherBase != "" {
		return stuck(otherBaseSummary, fmt.Sprintf("the writer pushed %s (%s to %s), and %s. Point it at the right branch, or finish it yourself",
			c.branch, c.baseline.branch, after, c.otherBase))
	}
	if moved {
		return stuck("the writer pushed its branch but opened no pull request",
			fmt.Sprintf("the work is on branch %s at commit %s, but no pull request was opened for it, so there is nothing to review yet. Open one yourself, or let the agents go on from that branch",
				c.branch, after))
	}
	changes, err := repo.inspect(ctx, c.baseline.start, after.commit)
	if err != nil {
		return stuck("could not inspect the writer's checkout for unpublished changes", err.Error())
	}
	if !changes.any() {
		return report
	}
	claim := "opened no pull request"
	if report.Outcome == work.OutcomePRUpdated {
		claim = "pushed nothing to its open pull request"
	}
	summary, writer := "the writer changed the checkout but delivered none of it", "the writer "
	if c.pushRefusal != "" {
		summary, writer = "the writer's push was refused", "the writer's last push did not arrive, "+c.pushRefusal+". The writer "
	}
	return stuck(summary,
		writer+claim+", but its checkout differs from "+shortCommit(c.baseline.start)+
			" and branch "+c.branch+" on the forge did not move. "+changes.describe())
}

// parkUnchangedTimeout hands a writing Run that used up its time without
// changing anything to a person instead of starting it again: the next Run
// gets the same task and stops at the same point (ADR-0214). A Run of which
// Ploeg cannot tell what it changed keeps its retry.
func parkUnchangedTimeout(ctx context.Context, report harness.OutcomeReport, c deliveryCheck, saidLast string) harness.OutcomeReport {
	if !c.writes || report.Outcome != work.OutcomeFailed || report.FailureReason != string(work.FailureTimeout) {
		return report
	}
	if c.prErr != nil || c.baseline.branch.err != nil {
		return report
	}
	repo, err := openWorkerRepository(ctx, c.dir, c.cloneURL, c.token)
	if err != nil {
		return report
	}
	defer repo.remove()
	head := repo.branchHead(ctx, c.branch)
	if head.err != nil || head.commit != c.baseline.branch.commit {
		return report
	}
	if changes, err := repo.inspect(ctx, c.baseline.start, head.commit); err != nil || changes.any() {
		return report
	}
	report.Outcome = work.OutcomeStuck
	report.Summary = "the agent ran out of time without changing a file"
	report.StuckReason = "the agent used all its time without changing a file, and a new attempt would start from the same point. " +
		"Add to the task what it was missing"
	if saidLast != "" {
		report.StuckReason += ". Where it stopped: " + saidLast
	}
	return report
}

// guardEmptyPullRequest keeps a pull request without a change from reaching a
// person as work to review. GitHub refuses one; GitLab and Forgejo open it.
func guardEmptyPullRequest(ctx context.Context, report harness.OutcomeReport, c deliveryCheck) harness.OutcomeReport {
	head := readBranchHeadOutsideAnyRepository(ctx, c.cloneURL, c.token, c.branch)
	if head.err != nil || head.commit == "" || head.commit != c.baseline.start {
		return report
	}
	next := "When the base branch already does what the task asks, close the pull request and the task. Otherwise say on the task what is missing and start the work again"
	if left := unpublishedChanges(ctx, c, head.commit); left.any() {
		next = "What it made stayed in its checkout: " + left.describe() + ". Start the work again"
	}
	report.Outcome = work.OutcomeStuck
	report.Summary = "the writer opened a pull request without a change"
	report.StuckReason = fmt.Sprintf("the pull request is empty: branch %s is still at %s, where the writer started. %s",
		c.branch, head, next)
	report.Verdict = ""
	return report
}

func unpublishedChanges(ctx context.Context, c deliveryCheck, published string) checkoutChanges {
	repo, err := openWorkerRepository(ctx, c.dir, c.cloneURL, c.token)
	if err != nil {
		return checkoutChanges{}
	}
	defer repo.remove()
	changes, err := repo.inspect(ctx, c.baseline.start, published)
	if err != nil {
		return checkoutChanges{}
	}
	return changes
}

func shortCommit(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
