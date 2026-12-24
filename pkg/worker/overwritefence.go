package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	refusalDropsPersonsCommits refusalReason = "drops_a_persons_commits"
	overwrittenBranchRef                     = "refs/ploeg/pushed-over"
	overwrittenBaseRef                       = "refs/ploeg/pushed-over-base"
	commitFieldSeparator                     = "\x1f"
	commitRecordSeparator                    = "\x1e"
)

var (
	runTrailer            = regexp.MustCompile(`(?m)^(Ploeg-Run|Agent-Trace-Id): \S`)
	gitlabAccessTokenUser = regexp.MustCompile(`^(project|group)_[0-9]+_bot`)
)

// overwriteFence keeps a Run's forced push from removing a person's commits
// from the Run's branch. A person may push to the branch at any moment, and
// an agent that fetches before "git push --force-with-lease" passes git's
// own check without having looked at what it fetched. Commits the Run or an
// earlier Run made may be rewritten freely, and a person's commit counts as
// kept when a rebase or cherry-pick carried it along.
type overwriteFence struct {
	dir, cloneURL, base string
	token               func(context.Context) string
	identity            commitIdentity
}

type branchCommit struct {
	id, author, email, authored, subject, message string
}

func (f *overwriteFence) admit(u refUpdate) (refusalReason, error) {
	if u.creates() {
		return "", nil
	}
	dropped, err := f.dropped(u)
	if err != nil {
		return refusalUninspectablePush, fmt.Errorf("Ploeg could not check whether this push keeps the commits people pushed to %s: %v", f.branch(u), err)
	}
	if len(dropped) == 0 {
		return "", nil
	}
	named := make([]string, 0, len(dropped))
	for _, c := range dropped {
		named = append(named, fmt.Sprintf("  %s %q by %s", shortCommit(c.id), c.subject, c.author))
	}
	return refusalDropsPersonsCommits, fmt.Errorf("it would remove commits a person pushed to %[1]s:\n%[2]s\n"+
		"Keep them: run \"git fetch origin %[1]s\", then \"git rebase FETCH_HEAD\", check your change against theirs, and push again. "+
		"To undo a person's change, revert it in a commit of your own.",
		f.branch(u), strings.Join(capList(named), "\n"))
}

func (f *overwriteFence) branch(u refUpdate) string {
	return strings.TrimPrefix(u.ref, branchRefPrefix)
}

func (f *overwriteFence) dropped(u refUpdate) ([]branchCommit, error) {
	ctx, cancel := context.WithTimeout(context.Background(), deliverableCheckTimeout)
	defer cancel()
	repo, err := openWorkerRepository(ctx, f.dir, f.cloneURL, f.token(ctx))
	if err != nil {
		return nil, err
	}
	defer repo.remove()
	if repo.commitIsLocal(ctx, u.oldID) {
		if fastForward, err := repo.contains(ctx, u.newID, u.oldID); err == nil && fastForward {
			return nil, nil
		}
	}
	dropped, err := f.droppedIn(ctx, repo, u)
	if err != nil || len(dropped) == 0 || !repo.isShallow() {
		return dropped, err
	}
	return f.droppedIn(ctx, repo, u, "--unshallow")
}

// droppedIn is the person's commits u removes, read from the forge's own
// branch and base. A shallow history can only name too many, because it hides
// that a commit belongs to the base, so dropped reads the whole history
// before it refuses anything.
func (f *overwriteFence) droppedIn(ctx context.Context, repo *workerRepository, u refUpdate, fetchOptions ...string) ([]branchCommit, error) {
	if err := repo.fetchBranch(ctx, f.branch(u), overwrittenBranchRef, fetchOptions...); err != nil {
		return nil, err
	}
	if !repo.commitIsLocal(ctx, u.oldID) {
		return nil, errors.New("the branch moved again on the forge; fetch it and push again")
	}
	onBase := []string{}
	if f.base != "" {
		if err := repo.fetchBranch(ctx, f.base, overwrittenBaseRef); err != nil {
			return nil, err
		}
		onBase = append(onBase, overwrittenBaseRef)
	}
	removed, err := repo.commits(ctx, append([]string{"--no-merges", u.oldID, "--not", u.newID}, onBase...)...)
	if err != nil {
		return nil, err
	}
	added, err := repo.commits(ctx, u.newID, "--not", u.oldID)
	if err != nil {
		return nil, err
	}
	carried := map[string]int{}
	for _, c := range added {
		carried[c.authorship()]++
	}
	var dropped []branchCommit
	for _, c := range removed {
		if f.madeByARun(c) {
			continue
		}
		if carried[c.authorship()] > 0 {
			carried[c.authorship()]--
			continue
		}
		dropped = append(dropped, c)
	}
	return dropped, nil
}

func (f *overwriteFence) madeByARun(c branchCommit) bool {
	return c.email == f.identity.resolved().email || c.email == fallbackCommitEmail ||
		gitlabAccessTokenUser.MatchString(c.email) || runTrailer.MatchString(c.message)
}

// authorship is what git keeps of a commit through a rebase and a
// cherry-pick.
func (c branchCommit) authorship() string {
	return c.email + " " + c.authored + " " + c.subject
}

func (r *workerRepository) commits(ctx context.Context, revisions ...string) ([]branchCommit, error) {
	format := strings.Join([]string{"%H", "%an", "%ae", "%at", "%s", "%B"}, "%x1f") + "%x1e"
	out, err := r.local(ctx, "", append([]string{"log", "--format=" + format}, revisions...)...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git log: %v: %s", err, tail(out, 400))
	}
	var commits []branchCommit
	for _, record := range strings.Split(string(out), commitRecordSeparator) {
		fields := strings.SplitN(strings.TrimLeft(record, "\n"), commitFieldSeparator, 6)
		if len(fields) != 6 {
			continue
		}
		commits = append(commits, branchCommit{id: fields[0], author: fields[1], email: fields[2],
			authored: fields[3], subject: fields[4], message: fields[5]})
	}
	return commits, nil
}

func (r *workerRepository) isShallow() bool {
	boundary, err := os.Stat(filepath.Join(r.gitDir, "shallow"))
	return err == nil && boundary.Size() > 0
}
