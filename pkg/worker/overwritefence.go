package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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
// kept when a rebase or cherry-pick carried it along. A Run's commit that a
// person amended while this Run worked still has the Run as its author, so it
// is told apart by who pushed it: neither on the branch at start, nor in a
// push of this Run. It counts as kept only when the same change is still there.
// A merge in which a person resolved conflicts counts as kept only when the
// files it resolved are unchanged, because no rebase carries a merge along.
// The commits up to landed are on the base already, squashed or not, so a Run
// that starts afresh on the base loses nobody's work.
type overwriteFence struct {
	dir, cloneURL, base, start, landed string
	token                              func(context.Context) string
	identity                           commitIdentity

	mu     sync.Mutex
	pushed []string
}

type branchCommit struct {
	id, author, email, authored, committer, subject, message string
	merge                                                    bool
}

func (f *overwriteFence) admit(u refUpdate) (refusalReason, error) {
	reason, err := f.admitUpdate(u)
	if err == nil {
		f.mu.Lock()
		f.pushed = append(f.pushed, u.newID)
		f.mu.Unlock()
	}
	return reason, err
}

func (f *overwriteFence) admitUpdate(u refUpdate) (refusalReason, error) {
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
	if dropped[len(dropped)-1].merge {
		return refusalDropsPersonsCommits, fmt.Errorf("it would remove commits a person pushed to %[1]s, with the conflicts they resolved in a merge:\n%[2]s\n"+
			"A rebase leaves a merge out. Keep it: run \"git fetch origin %[1]s\", then \"git checkout -B %[1]s FETCH_HEAD\", "+
			"\"git cherry-pick\" the commits you made in this Run, and push without force. "+
			"When the base branch moved, take it in with \"git merge\", never with \"git rebase\".",
			f.branch(u), strings.Join(capList(named), "\n"))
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
	if f.landed != "" && repo.commitIsLocal(ctx, f.landed) {
		onBase = append(onBase, f.landed)
	}
	removed, err := repo.commits(ctx, append([]string{"--no-merges", u.oldID, "--not", u.newID}, onBase...)...)
	if err != nil {
		return nil, err
	}
	added, err := repo.commits(ctx, u.newID, "--not", u.oldID)
	if err != nil {
		return nil, err
	}
	amended, err := f.amendedByAPerson(ctx, repo, u)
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
			if amended[c.id] {
				c.author = c.committer
				dropped = append(dropped, c)
			}
			continue
		}
		if carried[c.authorship()] > 0 {
			carried[c.authorship()]--
			continue
		}
		dropped = append(dropped, c)
	}
	merges, err := f.droppedMerges(ctx, repo, u, onBase)
	return append(dropped, merges...), err
}

// droppedMerges is the merges u removes in which a person resolved conflicts
// that are not resolved the same way in u.
func (f *overwriteFence) droppedMerges(ctx context.Context, repo *workerRepository, u refUpdate, onBase []string) ([]branchCommit, error) {
	removed, err := repo.commits(ctx, append([]string{"--merges", u.oldID, "--not", u.newID}, onBase...)...)
	if err != nil {
		return nil, err
	}
	var dropped []branchCommit
	for _, c := range removed {
		if f.madeByARun(c) {
			continue
		}
		resolved, err := resolvedIn(repo.reader(ctx), c.id)
		if err != nil {
			return nil, err
		}
		if len(resolved) == 0 || repo.sameFiles(ctx, c.id, u.newID, resolved) {
			continue
		}
		c.merge = true
		dropped = append(dropped, c)
	}
	return dropped, nil
}

func (r *workerRepository) sameFiles(ctx context.Context, one, other string, paths []string) bool {
	return r.local(ctx, "", append([]string{"--literal-pathspecs", "diff", "--quiet", one, other, "--"}, paths...)...).Run() == nil
}

// amendedByAPerson is the ids of the commits somebody else than this Run put
// on the branch while it worked and whose change u no longer has. It is empty
// when the checkout lacks the commit the Run started from.
func (f *overwriteFence) amendedByAPerson(ctx context.Context, repo *workerRepository, u refUpdate) (map[string]bool, error) {
	known := []string{}
	if f.start != "" {
		if !repo.commitIsLocal(ctx, f.start) {
			return nil, nil
		}
		known = append(known, f.start)
	}
	f.mu.Lock()
	for _, id := range f.pushed {
		if repo.commitIsLocal(ctx, id) {
			known = append(known, id)
		}
	}
	f.mu.Unlock()
	lost, err := repo.commits(ctx, "--no-merges", "--cherry-pick", "--right-only", u.newID+"..."+u.oldID)
	if err != nil {
		return nil, err
	}
	putByOthers, err := repo.commits(ctx, append([]string{"--no-merges", u.oldID, "--not"}, known...)...)
	if err != nil {
		return nil, err
	}
	isLost := map[string]bool{}
	for _, c := range lost {
		isLost[c.id] = true
	}
	amended := map[string]bool{}
	for _, c := range putByOthers {
		amended[c.id] = isLost[c.id]
	}
	return amended, nil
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
	format := strings.Join([]string{"%H", "%an", "%ae", "%at", "%cn", "%s", "%B"}, "%x1f") + "%x1e"
	out, err := r.local(ctx, "", append([]string{"log", "--format=" + format}, revisions...)...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git log: %v: %s", err, tail(out, 400))
	}
	var commits []branchCommit
	for _, record := range strings.Split(string(out), commitRecordSeparator) {
		fields := strings.SplitN(strings.TrimLeft(record, "\n"), commitFieldSeparator, 7)
		if len(fields) != 7 {
			continue
		}
		commits = append(commits, branchCommit{id: fields[0], author: fields[1], email: fields[2],
			authored: fields[3], committer: fields[4], subject: fields[5], message: fields[6]})
	}
	return commits, nil
}

func (r *workerRepository) isShallow() bool {
	boundary, err := os.Stat(filepath.Join(r.gitDir, "shallow"))
	return err == nil && boundary.Size() > 0
}
