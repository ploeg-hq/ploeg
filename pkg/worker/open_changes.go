package worker

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/boardview"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	openChangesInterval = 5 * time.Minute
	openChangesTimeout  = 3 * time.Minute
	openChangesBaseRef  = "refs/ploeg/open-base"
	openChangesHeads    = "refs/ploeg/open/"
	fitHeadRef          = "refs/ploeg/fit"
)

// errOpenPullRequestsOff is a ploegd that does not fit this Run's pull request
// beside the others open.
var errOpenPullRequestsOff = errors.New("ploegd lists no open pull requests for this Run")

// openPullRequestAPI is the part of the Run API that lists the open pull
// requests beside the Run's own.
type openPullRequestAPI interface {
	OpenPullRequests(ctx context.Context, runToken string) (work.OpenPullRequestsResponse, error)
}

// openChanges knows the other open pull requests into the base branch of a
// writing Run (ADR-0226): which files each changes, how, and whether the Run's
// commit merges with it. It fetches them into a repository of the worker's own,
// so nothing of them is ever in the agent's checkout.
type openChanges struct {
	api      openPullRequestAPI
	runToken string
	repo     *workerRepository
	base     string
	branch   string
	token    func(context.Context) string
	log      *slog.Logger

	reading sync.Mutex
	depth   []string

	mu     sync.Mutex
	list   []openChange
	unread int
	readAt time.Time
	off    bool
	asked  []int

	stop chan struct{}
	done chan struct{}
}

// openChange is one open pull request with the commit the worker fetched and
// the files it changes since it left the base branch.
type openChange struct {
	work.OpenPullRequest
	head  string
	fork  string
	files []string
}

// newOpenChanges prepares the worker's own repository over the checkout and
// reads the open pull requests once.
func newOpenChanges(ctx context.Context, api openPullRequestAPI, runToken, checkoutDir, cloneURL, base, branch string, token func(context.Context) string, log *slog.Logger) (*openChanges, error) {
	if base == "" {
		out, err := runGit(ctx, checkoutDir, "", "", "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
		if err != nil {
			return nil, fmt.Errorf("the repository's default branch is unknown: %w", err)
		}
		base = strings.TrimPrefix(strings.TrimSpace(string(out)), "origin/")
	}
	workTree, err := filepath.Abs(checkoutDir)
	if err != nil {
		return nil, err
	}
	repo, err := openWorkerRepositoryIn(ctx, "", workTree, cloneURL, "")
	if err != nil {
		return nil, err
	}
	o := &openChanges{api: api, runToken: runToken, repo: repo, base: base, branch: branch, token: token, log: log, depth: []string{"--depth", "50"}}
	o.refresh(ctx)
	return o, nil
}

// start keeps the open pull requests current until Close.
func (o *openChanges) start() {
	if o == nil {
		return
	}
	o.stop, o.done = make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer close(o.done)
		tick := time.NewTicker(openChangesInterval)
		defer tick.Stop()
		for {
			select {
			case <-o.stop:
				return
			case <-tick.C:
				o.refresh(ctx)
			}
		}
	}()
	go func() {
		<-o.stop
		cancel()
	}()
}

// Close stops reading and removes the worker's own repository. It is safe on a
// nil openChanges.
func (o *openChanges) Close() {
	if o == nil {
		return
	}
	if o.stop != nil {
		close(o.stop)
		<-o.done
	}
	o.repo.remove()
}

// refresh reads the open pull requests again. What it knew stays when ploegd or
// the forge does not answer.
func (o *openChanges) refresh(ctx context.Context) bool {
	o.reading.Lock()
	defer o.reading.Unlock()
	if o.isOff() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, openChangesTimeout)
	defer cancel()
	resp, err := o.api.OpenPullRequests(ctx, o.runToken)
	if errors.Is(err, errOpenPullRequestsOff) {
		o.mu.Lock()
		o.off = true
		o.mu.Unlock()
		return false
	}
	if err != nil {
		o.log.Warn("open pull requests not read; the next look retries", "err", err)
		return false
	}
	prs := slices.DeleteFunc(slices.Clone(resp.PullRequests), func(pr work.OpenPullRequest) bool {
		return pr.Base != o.base || pr.Branch == o.branch || pr.Number <= 0
	})
	list, err := o.read(ctx, prs)
	if err != nil {
		o.log.Warn("open pull requests not fetched; the next look retries", "pull_requests", len(prs), "err", err)
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.readAt.IsZero() || len(list) != len(o.list) {
		o.log.Info("read the open pull requests beside this Run's", "read", len(list), "listed", len(prs), "omitted", resp.Omitted)
	}
	o.list, o.unread, o.readAt = list, len(prs)-len(list)+resp.Omitted, time.Now()
	return true
}

func (o *openChanges) isOff() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.off
}

func (o *openChanges) read(ctx context.Context, prs []work.OpenPullRequest) ([]openChange, error) {
	o.repo.token = o.token(ctx)
	if err := o.repo.fetch(ctx, o.depth, "+refs/heads/"+o.base+":"+openChangesBaseRef); err != nil {
		return nil, err
	}
	specs := make([]string, len(prs))
	for i, pr := range prs {
		specs[i] = "+refs/heads/" + pr.Branch + ":" + openHeadRef(pr.Number)
	}
	if len(specs) > 0 && o.repo.fetch(ctx, o.depth, specs...) != nil {
		for i, spec := range specs {
			if err := o.repo.fetch(ctx, o.depth, spec); err != nil {
				o.log.Info("an open pull request's branch was not fetched", "pull_request", prs[i].Number, "err", err)
				specs[i] = ""
			}
		}
	}
	fetched := slices.DeleteFunc(slices.Clone(specs), func(spec string) bool { return spec == "" })
	var list []openChange
	for i, pr := range prs {
		if specs[i] == "" {
			continue
		}
		c := openChange{OpenPullRequest: pr, head: o.repo.revParse(ctx, openHeadRef(pr.Number))}
		var err error
		if c.fork, err = o.forkPoint(ctx, openHeadRef(pr.Number), fetched...); err == nil {
			c.files, err = o.repo.changedBetween(ctx, c.fork, c.head)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			o.log.Info("an open pull request could not be compared with its base", "pull_request", pr.Number, "err", err)
			continue
		}
		list = append(list, c)
	}
	return list, nil
}

func openHeadRef(number int) string { return fmt.Sprintf("%s%d", openChangesHeads, number) }

// forkPoint is the commit head left the base branch at. A shallow history that
// does not hold it is deepened, and stays that deep.
func (o *openChanges) forkPoint(ctx context.Context, head string, fetched ...string) (string, error) {
	for _, more := range append([]string{""}, moreHistory...) {
		if more != "" {
			if !o.repo.isShallow() {
				break
			}
			if err := o.repo.fetch(ctx, []string{more}, append([]string{"+refs/heads/" + o.base + ":" + openChangesBaseRef}, fetched...)...); err != nil {
				return "", err
			}
			o.depth = nil
		}
		if out, err := o.repo.local(ctx, "", "merge-base", openChangesBaseRef, head).Output(); err == nil {
			return strings.TrimSpace(string(out)), nil
		}
	}
	return "", errors.New("it shares no commit with the base branch")
}

func (o *openChanges) known() ([]openChange, int) {
	if o == nil {
		return nil, 0
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.list), o.unread
}

// section tells the agent which pull requests are open when it starts.
func (o *openChanges) section() (string, work.BriefingSection) {
	list, _ := o.known()
	lines := make([]boardview.OpenPullRequest, len(list))
	for i, c := range list {
		lines[i] = boardview.OpenPullRequest{OpenPullRequest: c.OpenPullRequest, Files: c.files}
	}
	return boardview.OpenPullRequests(lines)
}

// changesOf are the open pull requests that change one of touched, each as what
// the agent is told: how it changed the files they share. The Cite changes with
// that text, so that a newer version is told again and the same one is not.
func (o *openChanges) changesOf(ctx context.Context, touched []string) []work.BoardChange {
	list, _ := o.known()
	var out []work.BoardChange
	for _, c := range list {
		shared := sharedPaths(touched, c.files)
		if len(shared) == 0 {
			continue
		}
		edits, err := o.repo.patchesBetween(ctx, c.fork, c.head, shared)
		if err != nil {
			o.log.Debug("an open pull request's change was not read; the next look retries", "pull_request", c.Number, "err", err)
			continue
		}
		out = append(out, boardview.OpenPullRequestChange(c.OpenPullRequest, shared, edits, changeDigest(shared, edits)))
	}
	return out
}

func changeDigest(shared []string, edits []work.FileEdit) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q", shared)
	for _, e := range edits {
		fmt.Fprintf(h, "%q", e.Patch)
	}
	return hex.EncodeToString(h.Sum(nil))[:8]
}

func sharedPaths(mine, theirs []string) []string {
	var out []string
	for _, path := range mine {
		if slices.Contains(theirs, path) {
			out = append(out, path)
		}
	}
	return out
}

// tryOut merges head on trial with each open pull request that changes a file
// it changes too. own is the Run's own pull request, 0 while it has none.
func (o *openChanges) tryOut(ctx context.Context, head string, own int) (work.Fit, error) {
	list, untried := o.known()
	fit := work.Fit{Beside: []work.PullRequestBeside{}, Untried: untried}
	fork, err := o.forkPoint(ctx, head)
	if err != nil {
		return fit, err
	}
	files, err := o.repo.changedBetween(ctx, fork, head)
	if err != nil {
		return fit, err
	}
	withBase, err := o.repo.conflictsBetween(ctx, openChangesBaseRef, head)
	if err != nil {
		return fit, err
	}
	slices.SortFunc(list, func(a, b openChange) int { return cmp.Compare(a.Number, b.Number) })
	for _, c := range list {
		shared := sharedPaths(files, c.files)
		if len(shared) == 0 {
			continue
		}
		if len(fit.Beside) == work.MaxFitTrials {
			fit.Untried++
			continue
		}
		beside, tried, err := o.tryWith(ctx, head, own, c, withBase)
		if ctx.Err() != nil {
			return fit, ctx.Err()
		}
		if err != nil || !tried {
			o.log.Info("not merged on trial with an open pull request", "pull_request", c.Number, "conflicts_with_its_base", err == nil, "err", err)
			fit.Untried++
			continue
		}
		beside.Shared = shared[:min(len(shared), work.MaxFitPaths)]
		fit.Beside = append(fit.Beside, beside)
	}
	return fit, nil
}

// tryWith leaves out files that conflict with the base branch anyway, which the
// base sync answers for. A pull request that conflicts with its own base has to
// change before anything can be said of it, and is not tried.
func (o *openChanges) tryWith(ctx context.Context, head string, own int, c openChange, withBase []string) (work.PullRequestBeside, bool, error) {
	beside := work.PullRequestBeside{Number: c.Number, URL: c.URL, Head: c.head, Draft: c.Draft}
	theirs, err := o.repo.conflictsBetween(ctx, openChangesBaseRef, c.head)
	if err != nil || len(theirs) > 0 {
		return beside, false, err
	}
	conflicts, err := o.repo.conflictsBetween(ctx, c.head, head)
	if err != nil {
		return beside, false, err
	}
	conflicts = slices.DeleteFunc(conflicts, func(p string) bool { return slices.Contains(withBase, p) })
	beside.Conflicts = conflicts[:min(len(conflicts), work.MaxFitPaths)]
	beside.GoesFirst = len(conflicts) > 0 && !c.Draft && (own == 0 || c.Number < own)
	return beside, true, nil
}

func filesOf(list []openChange) map[string]bool {
	files := map[string]bool{}
	for _, c := range list {
		for _, file := range c.files {
			files[file] = true
		}
	}
	return files
}

// beforeFinish merges what the agent made on trial with the open pull requests,
// and returns what it is asked to change when one conflicts. It asks
// once in a Run.
func (o *openChanges) beforeFinish(ctx context.Context) string {
	if o == nil || len(o.asked) > 0 || o.isOff() {
		return ""
	}
	o.refresh(ctx)
	limited, cancel := context.WithTimeout(ctx, openChangesTimeout)
	defer cancel()
	o.reading.Lock()
	defer o.reading.Unlock()
	list, _ := o.known()
	if len(list) == 0 {
		return ""
	}
	head, err := o.repo.workAsCommit(limited, filesOf(list))
	if err != nil {
		o.log.Warn("not merged on trial before the agent finished", "err", err)
		return ""
	}
	fit, err := o.tryOut(limited, head, 0)
	if err != nil {
		o.log.Warn("not merged on trial before the agent finished", "err", err)
		return ""
	}
	conflicting := fit.Conflicting()
	if len(conflicting) == 0 {
		return ""
	}
	o.asked = numbersOf(conflicting)
	o.log.Info("the change conflicts with open pull requests; the agent gets one more turn", "pull_requests", o.asked)
	var changes []work.BoardChange
	for _, b := range conflicting {
		i := slices.IndexFunc(list, func(c openChange) bool { return c.Number == b.Number })
		edits, err := o.repo.patchesBetween(limited, list[i].fork, list[i].head, b.Conflicts)
		if err != nil {
			o.log.Warn("an open pull request's change was not read", "pull_request", b.Number, "err", err)
		}
		changes = append(changes, boardview.OpenPullRequestChange(list[i].OpenPullRequest, b.Conflicts, edits, changeDigest(b.Conflicts, edits)))
	}
	return boardview.FitPrompt(changes)
}

func numbersOf(beside []work.PullRequestBeside) []int {
	out := make([]int, len(beside))
	for i, b := range beside {
		out[i] = b.Number
	}
	return out
}

// atDelivery merges the delivered head on trial with the pull requests open now
// and records the result. A conflict that is left says which goes first; the
// work still goes to review.
func (o *openChanges) atDelivery(ctx context.Context, report harness.OutcomeReport) harness.OutcomeReport {
	d := report.Delivery
	if o == nil || o.isOff() || d == nil || d.Head == "" || d.Number <= 0 || !verifiesOutcome(report.Outcome) {
		return report
	}
	if !o.refresh(ctx) {
		return report
	}
	limited, cancel := context.WithTimeout(ctx, openChangesTimeout)
	defer cancel()
	o.reading.Lock()
	defer o.reading.Unlock()
	if !o.repo.commitIsLocal(limited, d.Head) {
		if err := o.repo.fetch(limited, o.depth, "+refs/heads/"+o.branch+":"+fitHeadRef); err != nil {
			o.log.Warn("the delivered head was not merged on trial", "err", err)
			return report
		}
	}
	fit, err := o.tryOut(limited, d.Head, d.Number)
	if err != nil {
		o.log.Warn("the delivered head was not merged on trial", "err", err)
		return report
	}
	fit.Asked = o.asked
	o.log.Info("merged the delivered head on trial with the open pull requests", "head", d.Head, "result", fit.Result(), "beside", len(fit.Beside),
		"conflicting", numbersOf(fit.Conflicting()), "untried", fit.Untried)
	delivery := *d
	delivery.Fit = &fit
	report.Delivery = &delivery
	if text := harness.FitFindings(fit); text != "" {
		report.Findings = strings.TrimSpace(report.Findings + "\n\n" + text)
	}
	return report
}

func (r *workerRepository) fetch(ctx context.Context, depth []string, refspecs ...string) error {
	args := slices.Concat([]string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules"}, depth, []string{r.remote}, refspecs)
	if out, err := r.networked(ctx, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("git fetch: %v: %s", err, strings.TrimSpace(tail(out, 400)))
	}
	return nil
}

// workAsCommit is what the checkout holds now as a commit in the worker's own
// repository: its HEAD, and of files those the agent changed without committing
// them. An agent often commits only after it was reminded to.
func (r *workerRepository) workAsCommit(ctx context.Context, files map[string]bool) (string, error) {
	refs, err := readCheckoutRefs(filepath.Join(r.workTree, ".git"))
	if err != nil {
		return "", fmt.Errorf("read the checkout's refs: %w", err)
	}
	if err := r.takeIndex(); err != nil {
		return "", err
	}
	changes, err := r.changedSince(ctx, refs.head)
	if err != nil {
		return "", err
	}
	uncommitted := slices.DeleteFunc(changes.all(), func(file string) bool { return !files[file] })
	if len(uncommitted) == 0 {
		return refs.head, nil
	}
	if out, err := r.local(ctx, "", "read-tree", refs.head).CombinedOutput(); err != nil {
		return "", fmt.Errorf("git read-tree: %v: %s", err, tail(out, 400))
	}
	if out, err := r.local(ctx, r.workTree, append([]string{"--literal-pathspecs", "add", "--"}, uncommitted...)...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("git add: %v: %s", err, tail(out, 400))
	}
	tree, err := r.local(ctx, "", "write-tree").Output()
	if err != nil {
		return "", fmt.Errorf("git write-tree: %w", err)
	}
	commit, err := r.local(ctx, "", "-c", "user.name=ploeg", "-c", "user.email=ploeg@localhost", "commit-tree", strings.TrimSpace(string(tree)), "-p", refs.head, "-m", "on trial").Output()
	if err != nil {
		return "", fmt.Errorf("git commit-tree: %w", err)
	}
	return strings.TrimSpace(string(commit)), nil
}

func (r *workerRepository) changedBetween(ctx context.Context, from, to string) ([]string, error) {
	out, err := r.local(ctx, "", "diff", "--name-only", "--no-renames", "--no-ext-diff", "-z", from, to).Output()
	if err != nil {
		return nil, fmt.Errorf("git diff: %w", err)
	}
	return pathsIn(out), nil
}

// patchesBetween are how files changed between two commits, at most
// work.MaxFileEdits of them, as an agent is shown them.
func (r *workerRepository) patchesBetween(ctx context.Context, from, to string, files []string) ([]work.FileEdit, error) {
	var out []work.FileEdit
	for _, file := range files[:min(len(files), work.MaxFileEdits)] {
		patch, err := r.local(ctx, "", "-c", "core.bigFileThreshold="+largestShownFile, "--literal-pathspecs", "diff", "--no-color", "--no-renames", "--no-ext-diff", "--no-textconv", from, to, "--", file).Output()
		if err != nil {
			return nil, fmt.Errorf("git diff: %w", err)
		}
		if shown := shownPatch(string(patch)); shown != "" {
			out = append(out, work.FileEdit{Path: file, Patch: shown})
		}
	}
	return out, nil
}

// conflictsBetween are the files that need a choice when two commits are
// merged. It writes no ref and touches no working tree.
func (r *workerRepository) conflictsBetween(ctx context.Context, ours, theirs string) ([]string, error) {
	out, err := r.local(ctx, "", "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", ours, theirs).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		if named := pathsIn(out); len(named) > 1 {
			return slices.Compact(named[1:]), nil
		}
		return nil, errors.New("git merge-tree named no conflicting file")
	}
	if err != nil {
		return nil, fmt.Errorf("git merge-tree: %w", err)
	}
	return nil, nil
}
