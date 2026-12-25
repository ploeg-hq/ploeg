package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	fastCheckScriptName = "ploeg-fast-check"
	fastCheckScriptEnv  = "PLOEG_FAST_CHECK_SCRIPT"
	rebaseGitDirPattern = "ploeg-rebase-git-"
	rebaseHeadRef       = "refs/ploeg/head"
	rebaseBaseRef       = "refs/ploeg/base"
	maxNamedConflicts   = 50
)

type baseSyncResult string

const (
	baseCurrent         baseSyncResult = "current"
	baseRebased         baseSyncResult = "rebased"
	baseMerged          baseSyncResult = "merged"
	baseConflicted      baseSyncResult = "conflicted"
	baseFastCheckFailed baseSyncResult = "fast_check_failed"
	baseUnchecked       baseSyncResult = "unchecked"
)

type baseSync struct {
	result     baseSyncResult
	base       string
	baseCommit string
	head       string
	pushed     string
	keepsMerge bool
	onlyMerges bool
	conflicts  []string
	fastCheck  *verification
	reason     string
}

type baseCandidate struct {
	pushedCandidate
	base     string
	identity commitIdentity
}

func syncWithBase(ctx context.Context, side harnessSide, c baseCandidate, env, fastCheck []string, limit time.Duration) baseSync {
	s := baseSync{base: c.base, head: c.commit}
	unchecked := func(reason string) baseSync {
		s.result, s.reason = baseUnchecked, reason
		return s
	}
	switch {
	case c.base == "":
		return unchecked("the Run's repository names no base branch")
	case c.commit == "":
		return unchecked("the forge reported no head commit for the pull request")
	}
	gitDir, err := os.MkdirTemp("", rebaseGitDirPattern)
	if err != nil {
		return unchecked("could not prepare a private git directory: " + err.Error())
	}
	defer os.RemoveAll(gitDir)
	defer os.RemoveAll(c.dir)
	repo := &workerRepository{gitDir: gitDir, workTree: c.dir, remote: c.cloneURL, token: c.token, identity: c.identity}
	if out, err := repo.local(ctx, "", "init", "--quiet", "--bare", "--template=").CombinedOutput(); err != nil {
		return unchecked(fmt.Sprintf("git init: %v: %s", err, strings.TrimSpace(tail(out, 400))))
	}
	if err := repo.fetchBranch(ctx, c.branch, rebaseHeadRef); err != nil {
		return unchecked(err.Error())
	}
	if err := repo.fetchBranch(ctx, c.base, rebaseBaseRef); err != nil {
		return unchecked(err.Error())
	}
	if head := repo.revParse(ctx, rebaseHeadRef); head != c.commit {
		return unchecked(fmt.Sprintf("branch %s is at %s, not at the pull request's head %s", c.branch, shortCommit(head), shortCommit(c.commit)))
	}
	s.baseCommit = repo.revParse(ctx, rebaseBaseRef)
	contains, err := repo.contains(ctx, rebaseHeadRef, rebaseBaseRef)
	if err != nil {
		return unchecked(err.Error())
	}
	if contains {
		s.result = baseCurrent
		return s
	}
	if s.keepsMerge, err = holdsResolvedMerge(repo.reader(ctx), rebaseHeadRef, rebaseBaseRef); err != nil {
		return unchecked(err.Error())
	}
	if err := os.RemoveAll(c.dir); err != nil {
		return unchecked("could not prepare the rebase's working tree: " + err.Error())
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return unchecked("could not prepare the rebase's working tree: " + err.Error())
	}
	if out, err := repo.inWorkTree(ctx, "checkout", "--quiet", "--detach", rebaseHeadRef).CombinedOutput(); err != nil {
		return unchecked(fmt.Sprintf("git checkout: %v: %s", err, strings.TrimSpace(tail(out, 400))))
	}
	command := "rebase"
	if s.keepsMerge {
		command = "merge"
	}
	conflicts, err := repo.takeBaseIn(ctx, command, c)
	if err == nil && len(conflicts) > 0 && command == "rebase" {
		if merged, mergeErr := repo.takeBaseIn(ctx, "merge", c); mergeErr == nil {
			command, conflicts, s.onlyMerges = "merge", merged, len(merged) == 0
		}
	}
	if err != nil {
		return unchecked(err.Error())
	}
	if len(conflicts) > 0 {
		s.result, s.conflicts = baseConflicted, conflicts
		return s
	}
	head := repo.revParse(ctx, "HEAD")
	if !objectName(head) {
		return unchecked("the " + command + " left no commit to push")
	}
	if len(fastCheck) > 0 {
		v := runVerification(ctx, side, c.dir, env, fastCheck, limit)
		s.fastCheck = &v
		if _, failed := v.failed(); failed || v.Stopped != "" {
			s.result = baseFastCheckFailed
			return s
		}
	}
	lease := fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", c.branch, c.commit)
	if out, err := repo.networked(ctx, "push", "--quiet", "--no-verify", lease, c.cloneURL, head+":refs/heads/"+c.branch).CombinedOutput(); err != nil {
		return unchecked(fmt.Sprintf("the branch was not pushed after the %s: %v: %s", command, err, strings.TrimSpace(tail(out, 400))))
	}
	s.result, s.pushed = baseRebased, head
	if command == "merge" {
		s.result = baseMerged
	}
	return s
}

// takeBaseIn rebases the branch onto its base, or merges the base into it, and
// leaves the branch as it was when that conflicts.
func (r *workerRepository) takeBaseIn(ctx context.Context, command string, c baseCandidate) (conflicts []string, err error) {
	args := []string{command, "--quiet", rebaseBaseRef}
	if command == "merge" {
		args = []string{command, "--quiet", "-m", fmt.Sprintf("Merge branch '%s' into %s", c.base, c.branch), rebaseBaseRef}
	}
	out, err := r.inWorkTree(ctx, args...).CombinedOutput()
	if err == nil {
		return nil, nil
	}
	conflicts = r.conflictedPaths(ctx)
	_ = r.inWorkTree(ctx, command, "--abort").Run()
	if len(conflicts) == 0 {
		return nil, fmt.Errorf("git %s: %v: %s", command, err, strings.TrimSpace(tail(out, 400)))
	}
	return conflicts, nil
}

func (r *workerRepository) inWorkTree(ctx context.Context, args ...string) *exec.Cmd {
	identity := append([]string{"-c", "core.bare=false"}, r.identity.gitConfig()...)
	return r.local(ctx, r.workTree, append(identity, args...)...)
}

func (r *workerRepository) revParse(ctx context.Context, ref string) string {
	out, err := r.local(ctx, "", "rev-parse", "--verify", "--quiet", ref+"^{commit}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (r *workerRepository) contains(ctx context.Context, head, base string) (bool, error) {
	err := r.local(ctx, "", "merge-base", "--is-ancestor", base, head).Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	default:
		return false, fmt.Errorf("could not compare the branch with its base: %v", err)
	}
}

func (r *workerRepository) conflictedPaths(ctx context.Context) []string {
	out, err := r.inWorkTree(ctx, "diff", "--name-only", "--diff-filter=U").Output()
	if err != nil {
		return nil
	}
	var paths []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			paths = append(paths, line)
		}
	}
	return paths
}

func (s baseSync) namedConflicts() string {
	named := s.conflicts
	more := ""
	if len(named) > maxNamedConflicts {
		more = fmt.Sprintf(" and %d more", len(named)-maxNamedConflicts)
		named = named[:maxNamedConflicts]
	}
	return strings.Join(named, ", ") + more
}

func (s baseSync) markdown() string {
	var b strings.Builder
	b.WriteString(harness.BaseSyncHeading + "\n\n")
	base := "`" + s.base + "`"
	if s.baseCommit != "" {
		base += " at `" + shortCommit(s.baseCommit) + "`"
	}
	switch s.result {
	case baseCurrent:
		b.WriteString(harness.BaseCurrentNote(shortCommit(s.head), base) + "\n")
	case baseRebased:
		fmt.Fprintf(&b, "The base branch moved after the agent pushed. Ploeg rebased `%s` onto %s and pushed `%s`.\n", shortCommit(s.head), base, shortCommit(s.pushed))
	case baseMerged:
		why := "the branch holds a merge in which conflicts were resolved"
		if s.onlyMerges {
			why = "an earlier commit of the branch conflicts with the base, and the change as a whole does not"
		}
		fmt.Fprintf(&b, "The base branch moved after the agent pushed. Ploeg merged %s into `%s` and pushed `%s`. It did not rebase, because %s.\n",
			base, shortCommit(s.head), shortCommit(s.pushed), why)
	case baseConflicted:
		fmt.Fprintf(&b, "The pull request's head `%s` conflicts with %s in %d path(s), and the agent did not resolve them: %s. Ploeg pushed nothing, and a person is asked to resolve them.\n",
			shortCommit(s.head), base, len(s.conflicts), s.namedConflicts())
	case baseFastCheckFailed:
		update := fmt.Sprintf("rebased `%s` onto %s", shortCommit(s.head), base)
		if s.byMerge() {
			update = fmt.Sprintf("merged %s into `%s`", base, shortCommit(s.head))
		}
		fmt.Fprintf(&b, "Ploeg %s, but the repository's fast check did not pass on the %s tree, so Ploeg pushed nothing and the pull request stays at `%s`.\n",
			update, s.updated(), shortCommit(s.head))
	default:
		fmt.Fprintf(&b, "Ploeg could not check the pull request against %s: %s.\n", base, s.reason)
	}
	switch {
	case s.fastCheck != nil:
		b.WriteString("\nThe repository's fast check on the " + s.updated() + " tree:\n\n" + s.fastCheck.checkTable())
	case s.pushed != "":
		b.WriteString("\nThe repository declares no fast check, so none ran on the " + s.updated() + " tree.\n")
	}
	return b.String()
}

func (s baseSync) byMerge() bool { return s.keepsMerge || s.onlyMerges }

func (s baseSync) updated() string {
	if s.byMerge() {
		return "merged"
	}
	return "rebased"
}

func withBaseSync(report harness.OutcomeReport, s baseSync) harness.OutcomeReport {
	report.Findings = strings.TrimSpace(strings.TrimSpace(report.Findings) + "\n\n" + s.markdown())
	switch s.result {
	case baseConflicted:
		report.Outcome = work.OutcomeStuck
		report.Summary = fmt.Sprintf("the pull request conflicts with %s in %d path(s): %s", s.base, len(s.conflicts), s.namedConflicts())
		report.StuckReason = fmt.Sprintf("the pull request's head %s conflicts with %s at %s in %d path(s) the agent did not resolve: %s. Resolve them on the branch, or rebase it, and hand the Work Item back",
			shortCommit(s.head), s.base, shortCommit(s.baseCommit), len(s.conflicts), s.namedConflicts())
	case baseFastCheckFailed:
		failed, _ := s.fastCheck.failed()
		why := s.fastCheck.Stopped
		if failed.Command != "" {
			why = "`" + failed.Command + "` failed"
		}
		report.Outcome = work.OutcomeStuck
		cleanly := "rebases cleanly onto"
		if s.byMerge() {
			cleanly = "merges cleanly with"
		}
		report.Summary = fmt.Sprintf("the pull request %s %s, but the fast check did not pass on the %s tree: %s", cleanly, s.base, s.updated(), why)
		report.StuckReason = report.Summary + ". The pull request was left at " + shortCommit(s.head)
	case baseRebased:
		report.Summary += " [rebased onto " + s.base + "]"
	case baseMerged:
		report.Summary += " [merged " + s.base + " into it]"
	}
	return report
}

// syncBase is the base the worker brings a delivered branch up to date
// with: the pull request's, except for a prepare Run, whose base is pinned
// to the configured one (ADR-0194).
func syncBase(pr changeRequest, ref harness.RepoRef, deliverable *deliverableFence) string {
	if deliverable != nil && ref.BaseBranch != "" {
		return ref.BaseBranch
	}
	return pullRequestBase(pr, ref)
}

func pullRequestBase(pr changeRequest, ref harness.RepoRef) string {
	if pr.BaseBranch != "" {
		return pr.BaseBranch
	}
	return ref.BaseBranch
}

func afterBaseSync(ref harness.RepoRef, token, branch string, before changeRequest, pushed string) changeRequest {
	reread, err := readChangeRequest(ref, token, branch)
	if err != nil || reread.URL == "" {
		before.HeadSHA = pushed
		return before
	}
	return reread
}

func fastCheckSection(cmds []string) string {
	if len(cmds) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("- The script named by $" + fastCheckScriptEnv + " runs this repository's fast check\n  in order and stops at the first failure:\n")
	for _, c := range cmds {
		fmt.Fprintf(&b, "      %s\n", c)
	}
	b.WriteString("  Run it after every rebase onto the base branch and before you push.\n")
	return b.String()
}
