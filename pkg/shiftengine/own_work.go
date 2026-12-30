package shiftengine

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

var (
	// ErrPullRequestElsewhere refuses a pull request whose branch lives in
	// another repository, so no Run could check it out by its name.
	ErrPullRequestElsewhere = errors.New("the pull request's branch lives in another repository")
	// ErrPullRequestNotOpen refuses a merged or closed pull request.
	ErrPullRequestNotOpen = errors.New("the pull request is not open")
	// ErrForgeUnread means the forge that holds the Work Item's repository did
	// not say what the pull request is.
	ErrForgeUnread = errors.New("the forge did not describe the pull request")
)

// OwnWorkWatch follows Work Items a person does themselves (ADR-0227). It
// finds the pull request they open from their branch, and starts the review
// they asked for in advance. Reconcile lists the open pull requests of each
// repository with such work on a timer; Consider takes one pull request a
// forge webhook named.
type OwnWorkWatch struct {
	Store *store.Store
	// Forges is keyed like Engine.Forges: by forge instance id, and by
	// dialect name for the webhook route.
	Forges       map[string]provider.ForgeProvider
	DefaultForge string
	Trackers     map[string]provider.TrackerProvider
	// MarkTrackerDone lets work a person says is done set its tracker task to
	// done, as ReviewWatch.MarkTrackerDone does for a merge.
	MarkTrackerDone bool
	// Engine opens the Shift of a review this watch queued.
	Engine *Engine
	Log    *slog.Logger
}

type watchedRepository struct{ forge, repo string }

// Reconcile looks for the pull requests of all own work that waits for one.
// Errors are logged per repository so one unreachable repository does not
// stall the rest.
func (w *OwnWorkWatch) Reconcile(ctx context.Context) {
	waiting, err := w.Store.OwnWorkToWatch(ctx)
	if err != nil {
		w.log().Error("own work: read failed", "err", err)
		return
	}
	byRepository := map[watchedRepository][]store.OwnWorkToWatch{}
	for _, own := range waiting {
		at := watchedRepository{forge: w.forgeID(own.Target), repo: own.Target.Owner + "/" + own.Target.Repo}
		byRepository[at] = append(byRepository[at], own)
	}
	for at, items := range byRepository {
		if ctx.Err() != nil {
			return
		}
		fp := w.Forges[at.forge]
		lister, ok := fp.(provider.PullRequestLister)
		if !ok {
			w.log().Debug("own work: the forge cannot list pull requests", "forge", at.forge, "repo", at.repo)
			continue
		}
		pulls, err := lister.ListOpenPullRequests(ctx, at.repo)
		if err != nil {
			w.log().Warn("own work: open pull requests unavailable", "repo", at.repo, "err", err)
			continue
		}
		for _, pr := range pulls {
			w.match(ctx, items, fp, pr)
		}
	}
}

// Consider takes a pull request a forge webhook reported as opened or pushed
// to. forge is the provider key the webhook arrived on. It reads nothing from
// the forge while no own work of that repository waits for a pull request.
func (w *OwnWorkWatch) Consider(ctx context.Context, forge, repo string, number int) {
	fp := w.Forges[forge]
	if fp == nil || number <= 0 {
		return
	}
	waiting, err := w.Store.OwnWorkToWatch(ctx)
	if err != nil {
		w.log().Error("own work: read failed", "err", err)
		return
	}
	var items []store.OwnWorkToWatch
	for _, own := range waiting {
		if w.Forges[w.forgeID(own.Target)] == fp && strings.EqualFold(own.Target.Owner+"/"+own.Target.Repo, repo) {
			items = append(items, own)
		}
	}
	lister, ok := fp.(provider.PullRequestLister)
	if len(items) == 0 || !ok {
		return
	}
	pr, err := lister.PullRequestSummary(ctx, repo, number)
	if err != nil {
		w.log().Warn("own work: pull request unreadable; the next check finds it", "repo", repo, "pr", number, "err", err)
		return
	}
	w.match(ctx, items, fp, pr)
}

func (w *OwnWorkWatch) match(ctx context.Context, items []store.OwnWorkToWatch, fp provider.ForgeProvider, pr provider.PullRequestSummary) {
	if pr.Number <= 0 || pr.FromFork || pr.HeadBranch == "" {
		return
	}
	for _, own := range items {
		if own.PullRequest == 0 && own.Branch != pr.HeadBranch || own.PullRequest != 0 && own.PullRequest != pr.Number {
			continue
		}
		followed, _, err := w.follow(ctx, own.WorkItemID, nil, "", store.OwnWorkActor, fp, pr)
		if err != nil {
			w.log().Info("own work: pull request not taken", "work_item", own.WorkItemID, "pr", pr.Number, "reason", err)
			continue
		}
		if !pr.Draft && followed.ReviewWhenOpened && followed.ReviewRequestedAt == nil {
			w.review(ctx, followed)
		}
	}
}

// Take records pull request number as the one of a person's own work, as they
// said themselves. It works on a forge that cannot list pull requests too, as
// long as it can read one.
func (w *OwnWorkWatch) Take(ctx context.Context, workItemID int64, teams []string, person, actor string, number int) (store.OwnWork, error) {
	item, err := w.Store.ScopedWorkItem(ctx, workItemID, teams)
	if err != nil {
		return store.OwnWork{}, err
	}
	if item.Target == nil {
		return store.OwnWork{}, ErrForgeUnread
	}
	fp := w.Forges[w.forgeID(*item.Target)]
	lister, ok := fp.(provider.PullRequestLister)
	if !ok {
		return store.OwnWork{}, ErrForgeUnread
	}
	repo := item.Target.Owner + "/" + item.Target.Repo
	pr, err := lister.PullRequestSummary(ctx, repo, number)
	if errors.Is(err, provider.ErrNotFound) {
		return store.OwnWork{}, provider.ErrNotFound
	}
	if err != nil {
		w.log().Warn("own work: pull request unreadable", "work_item", workItemID, "repo", repo, "pr", number, "err", err)
		return store.OwnWork{}, ErrForgeUnread
	}
	if pr.FromFork {
		return store.OwnWork{}, ErrPullRequestElsewhere
	}
	state, err := fp.PullRequestState(ctx, repo, number)
	if err != nil {
		return store.OwnWork{}, ErrForgeUnread
	}
	if state != provider.PullRequestOpen {
		return store.OwnWork{}, ErrPullRequestNotOpen
	}
	own, _, err := w.follow(ctx, workItemID, teams, person, actor, fp, pr)
	return own, err
}

func (w *OwnWorkWatch) follow(ctx context.Context, workItemID int64, teams []string, person, actor string, fp provider.ForgeProvider, pr provider.PullRequestSummary) (store.OwnWork, bool, error) {
	own, bound, err := w.Store.BindOwnPullRequest(ctx, workItemID, teams, person, actor, store.OwnPullRequest{
		Forge: fp.Name(), Number: pr.Number, URL: pr.URL, Title: pr.Title, Author: pr.Author, HeadBranch: pr.HeadBranch, HeadSHA: pr.HeadSHA,
	})
	if err != nil || !bound {
		return own, bound, err
	}
	w.log().Info("own work: pull request found", "work_item", workItemID, "pr", pr.Number, "branch", pr.HeadBranch)
	w.MoveTask(ctx, workItemID, work.StateAwaitingReview)
	return own, true, nil
}

func (w *OwnWorkWatch) review(ctx context.Context, own store.OwnWork) {
	id := own.WorkItemID
	item, err := w.Store.WorkItem(ctx, id)
	if err != nil {
		w.log().Error("own work: work item read failed", "work_item", id, "err", err)
		return
	}
	if w.Engine == nil || !w.Engine.CanReview(item.Team) {
		w.log().Info("own work: review not started: the team has no reading Role", "work_item", id, "team", item.Team)
		return
	}
	if _, err := w.Store.RequestOwnReview(ctx, store.OwnWorkCommand{WorkItemID: id, AuditActor: store.OwnWorkActor}); err != nil {
		w.log().Info("own work: review not started", "work_item", id, "reason", err)
		return
	}
	w.Start(ctx, id)
}

// Start opens the Shift of a Work Item that a person's own work just queued.
// A failure is logged: the sweep opens it then.
func (w *OwnWorkWatch) Start(ctx context.Context, workItemID int64) {
	if w.Engine == nil {
		return
	}
	item, err := w.Store.WorkItem(ctx, workItemID)
	if err == nil {
		err = w.Engine.EnsureShift(ctx, workItemID, item)
	}
	if err != nil {
		w.log().Error("own work: shift open failed; sweeper will repair", "work_item", workItemID, "err", err)
	}
}

// MoveTask moves the tracker task of a Work Item to the status its tracker
// maps state to, for a person who said so, and reports whether it did. It says
// nothing on the task: the person knows what they do. Work no tracker holds
// has no task to move.
func (w *OwnWorkWatch) MoveTask(ctx context.Context, workItemID int64, state work.State) bool {
	item, err := w.Store.WorkItem(ctx, workItemID)
	if err != nil {
		w.log().Error("own work: tracker status not written: work item read failed", "work_item", workItemID, "err", err)
		return false
	}
	tp, ok := w.Trackers[item.Provider]
	if !ok || item.ExternalID == "" {
		return false
	}
	if err := tp.SetStatus(ctx, item.ExternalID, state); err != nil {
		w.log().Warn("own work: tracker status write failed", "work_item", workItemID, "external_id", item.ExternalID, "state", string(state), "err", err)
		return false
	}
	return true
}

func (w *OwnWorkWatch) forgeID(t work.Target) string {
	if t.Forge == "" {
		return w.DefaultForge
	}
	return t.Forge
}

func (w *OwnWorkWatch) log() *slog.Logger {
	if w.Log == nil {
		return slog.Default()
	}
	return w.Log
}

// CanReview reports whether team can read a pull request somebody else
// writes: its plan has a reading Role that is not a shadow.
func (e *Engine) CanReview(team string) bool {
	_, ok, _ := e.planForItem(team, true, work.KindChange)
	return ok
}

// startHandedOver opens the Team's own plan on a Work Item whose person's
// work was given to Ploeg while si still read their pull request.
func (e *Engine) startHandedOver(ctx context.Context, si store.ShiftInfo) bool {
	queued, err := e.Store.QueueHandedOver(ctx, si.WorkItemID, si.ID)
	if err != nil {
		e.Log.Error("own work: hand-over after the review failed", "work_item", si.WorkItemID, "err", err)
		return false
	}
	if !queued {
		return false
	}
	item, err := e.Store.WorkItem(ctx, si.WorkItemID)
	if err == nil {
		err = e.EnsureShift(ctx, si.WorkItemID, item)
	}
	if err != nil {
		e.Log.Error("own work: shift open failed; sweeper will repair", "work_item", si.WorkItemID, "err", err)
	}
	return true
}
