package shiftengine

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/forgefacts"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/target"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// ReviewWatch moves Work Items out of awaiting_review when a human merges or
// closes their pull request. Forge webhooks drive it; Reconcile asks the forge
// directly and covers deliveries that never arrived. It also follows a Work
// Item the forge CI gate parked in needs_human with its pull request open
// (ADR-0189): a merge settles it as done, and CI that passes on the head it
// was delivered at returns it to awaiting_review. The open pull request of a
// person who does the work themselves (ADR-0227) is only read: no CI gate, no
// rebase and no request for changes acts on it.
type ReviewWatch struct {
	Store *store.Store
	// Forges is keyed like Engine.Forges: by forge instance id, and by dialect
	// name for the webhook route. Both keys of one instance hold the same value.
	Forges       map[string]provider.ForgeProvider
	DefaultForge string
	Trackers     map[string]provider.TrackerProvider
	// MarkTrackerDone lets a merge set the tracker item to done, for providers
	// that map done to a status.
	MarkTrackerDone bool
	// OutcomeNotes records each settled review as a repository-level note,
	// and a merge as evidence for the Work Item's repository promotions
	// (ADR-0122). Set when the deployment writes notes.
	OutcomeNotes bool
	// CIWaits is how long an item whose head CI went back to pending may
	// stay in awaiting_review, per route, as Engine.CIWaits (ADR-0119).
	CIWaits CIWaits
	// StartsCI is Engine.StartsCI for an item in review.
	StartsCI bool
	// Conflicts is told once each time an item's pull request becomes
	// conflicted, so the Team that owns it can rebase it (ADR-0146). Nil
	// records the merge state and nothing else.
	Conflicts ConflictFollowUps
	// Requests hears a request for changes whose webhook never came. Nil
	// leaves it to the webhooks.
	Requests RequestsForChanges
	// ClaimFor is how long Reconcile claims each pull request it checks, so
	// another ploegd replica's Reconcile skips it meanwhile. Set it a little
	// under the reconcile interval; zero claims only for the call itself.
	// A conflicted poll repeated within half of it does not count again.
	ClaimFor time.Duration
	// Readiness re-inspects a target as soon as a prepare_repository pull
	// request on it merged (ADR-0194). Nil leaves it to the next inspection.
	Readiness ReadinessRecheck
	// Versions withdraws the other versions of a task once a person merged
	// one of them (ADR-0215). Nil leaves it to the sweep.
	Versions VersionSettler
	Log      *slog.Logger
}

// ReadinessRecheck inspects a registered target again and returns the
// verdict seen before and the new one; target.Gate implements it.
type ReadinessRecheck interface {
	Recheck(ctx context.Context, t work.Target) (before, after target.Readiness, seen, registered bool)
	KeyOf(t work.Target) (string, bool)
}

// ConflictFollowUps acts on a pull request the forge confirmed as
// conflicting with its base branch while its Work Item awaits review.
type ConflictFollowUps interface {
	RebaseConflicted(ctx context.Context, forge, repo, branch string, pr int, base string)
}

// RequestsForChanges acts on the requests for changes that stand on an open
// pull request and that Ploeg has not acted on yet.
type RequestsForChanges interface {
	HearRequestsForChanges(ctx context.Context, forge, repo, branch string, pr int, head string)
}

type reviewTarget struct {
	item  store.ReviewItem
	forge provider.ForgeProvider
	repo  string
	pr    int
	link  string
}

// HandleForgeEvent settles the Work Item whose pull request a merged or closed
// event names. forge is the provider key the webhook arrived on. Other event
// kinds are ignored.
func (w *ReviewWatch) HandleForgeEvent(ctx context.Context, forge string, ev provider.ForgeEvent) error {
	next, reason, ok := reviewTransition(ev.Kind)
	if !ok || ev.PR <= 0 || ev.Repo == "" {
		return nil
	}
	fp := w.Forges[forge]
	if fp == nil {
		return nil
	}
	items, err := w.Store.ReviewWatched(ctx)
	if err != nil {
		return err
	}
	targets := w.targets(items)
	for _, t := range targets {
		if t.forge != fp || t.pr != ev.PR || !strings.EqualFold(t.repo, ev.Repo) {
			continue
		}
		if err := w.settle(ctx, t, next, reason); err != nil {
			return err
		}
	}
	w.leaveOutOfFits(ctx, targets, fp, ev.Repo, ev.PR)
	return nil
}

// Reconcile claims every pull request the watch follows that no other
// replica has claimed within ClaimFor, asks the forge for its state and
// settles the ones that are no longer open. Errors are logged per item so one unreachable
// repository does not stall the rest.
func (w *ReviewWatch) Reconcile(ctx context.Context) {
	items, err := w.Store.ClaimReviewChecks(ctx, w.ClaimFor)
	if err != nil {
		w.log().Error("review reconcile: awaiting_review claim failed", "err", err)
		return
	}
	targets := w.targets(items)
	for _, t := range targets {
		if ctx.Err() != nil {
			return
		}
		read, reportsMergeability, err := provider.ReadPullRequest(ctx, t.forge, t.repo, t.pr)
		if err != nil {
			w.log().Warn("review reconcile: pull request state unavailable",
				"work_item", t.item.WorkItemID, "repo", t.repo, "pr", t.pr, "err", err)
			continue
		}
		facts := read.Facts
		ci, ciErr := w.recordFacts(ctx, t, facts)
		if t.item.CIParked {
			if facts.State == provider.PullRequestOpen {
				w.returnAfterCI(ctx, t, facts, ci, ciErr)
				continue
			}
		} else if facts.State == provider.PullRequestOpen {
			if reportsMergeability {
				w.recordMergeCheck(ctx, t, read)
			}
			if t.item.OwnWork {
				continue
			}
			if w.Requests != nil && t.item.Origin != work.OriginPullRequest && t.item.Branch != "" {
				w.Requests.HearRequestsForChanges(ctx, t.forge.Name(), t.repo, t.item.Branch, t.pr, facts.HeadSHA)
			}
			w.gateOnForgeCI(ctx, t, facts, ci, ciErr)
			continue
		}
		var kind provider.ForgeEventKind
		switch facts.State {
		case provider.PullRequestMerged:
			kind = provider.ForgePRMerged
		case provider.PullRequestClosed:
			kind = provider.ForgePRClosed
		default:
			continue
		}
		next, reason, _ := reviewTransition(kind)
		if err := w.settle(ctx, t, next, reason); err != nil {
			w.log().Error("review reconcile: settle failed", "work_item", t.item.WorkItemID, "err", err)
		}
	}
	w.keepFits(ctx, targets)
}

func reviewTransition(kind provider.ForgeEventKind) (work.State, string, bool) {
	switch kind {
	case provider.ForgePRMerged:
		return work.StateDone, "pull request merged", true
	case provider.ForgePRClosed:
		return work.StateNeedsHuman, "pull request closed without merging", true
	}
	return "", "", false
}

func (w *ReviewWatch) targets(items []store.ReviewItem) []reviewTarget {
	var out []reviewTarget
	for _, it := range items {
		if it.Target == nil {
			continue
		}
		repo := it.Target.Owner + "/" + it.Target.Repo
		link, pr := store.RunPullRequest(it.Delivery, it.Links, repo)
		if it.OwnWork {
			link, pr = it.SourceURL, it.SourcePR
		}
		if pr == 0 && it.Origin == work.OriginPullRequest {
			// The item reads a pull request someone else opened
			// (ADR-0109): a merge or close of that pull request settles it.
			pr = it.SourcePR
		}
		if pr == 0 {
			continue
		}
		forgeID := it.Target.Forge
		if forgeID == "" {
			forgeID = w.DefaultForge
		}
		fp := w.Forges[forgeID]
		if fp == nil {
			continue
		}
		out = append(out, reviewTarget{item: it, forge: fp, repo: repo, pr: pr, link: link})
	}
	return out
}

func (w *ReviewWatch) recordFacts(ctx context.Context, t reviewTarget, facts provider.PullRequestFacts) (*provider.CommitStatus, error) {
	return recordPullRequest(ctx, w.Store, w.log(), t.forge,
		forgefacts.PullRequest{Forge: t.forge.Name(), Repo: t.repo, Number: t.pr, WorkItemID: t.item.WorkItemID}, facts)
}

// recordPullRequest keeps what the forge said about a pull request, with the
// checks and the changed paths of its head. It returns the checks, and why
// they could not be read.
func recordPullRequest(ctx context.Context, st *store.Store, log *slog.Logger, fp provider.ForgeProvider, pr forgefacts.PullRequest, facts provider.PullRequestFacts) (*provider.CommitStatus, error) {
	ci, ciErr := forgefacts.CI(ctx, fp, pr.Repo, facts.HeadSHA)
	if ciErr != nil {
		log.Warn("commit status unavailable",
			"work_item", pr.WorkItemID, "repo", pr.Repo, "pr", pr.Number, "head", facts.HeadSHA, "err", ciErr)
	}
	if _, err := st.RecordPullRequestFacts(ctx, forgefacts.Facts(pr, facts, ci, time.Now())); err != nil {
		log.Error("pull request facts not recorded",
			"work_item", pr.WorkItemID, "repo", pr.Repo, "pr", pr.Number, "err", err)
		return ci, ciErr
	}
	if err := forgefacts.RecordChangedPaths(ctx, st, fp, pr, facts.HeadSHA); err != nil {
		log.Warn("changed paths not recorded; they stay unknown",
			"work_item", pr.WorkItemID, "repo", pr.Repo, "pr", pr.Number, "head", facts.HeadSHA, "err", err)
	}
	return ci, ciErr
}

// gateOnForgeCI takes an item out of awaiting_review when its head CI is no
// longer success (ADR-0119, rule 6): it waits for pending CI, re-runs a
// cancelled one once, and then moves the item to needs_human. The Shift that
// handed it to review has closed, so a red check the writer could fix opens no
// fix round here and Ploeg starts no new Shift on its own: a person decides.
// While a Follow-Up is still working on the branch the item stays in review,
// because the Follow-Up's own Shift gates on the same checks. A forge it cannot
// read leaves the item where it is.
func (w *ReviewWatch) gateOnForgeCI(ctx context.Context, t reviewTarget, facts provider.PullRequestFacts, head *provider.CommitStatus, readErr error) {
	if readErr != nil || t.item.Origin == work.OriginPullRequest || t.item.ShiftID == 0 || t.item.Target == nil || t.item.FollowUpOpen {
		return
	}
	reading, err := sortForgeCI(ctx, t.forge, t.repo, t.pr, facts, head)
	if err != nil {
		w.log().Warn("review reconcile: forge CI unreadable; the item stays in review until a read succeeds",
			"work_item", t.item.WorkItemID, "repo", t.repo, "pr", t.pr, "err", err)
		return
	}
	step, err := ciGate{store: w.Store, log: w.log(), startsCI: w.StartsCI}.decide(ctx, t.item.ShiftID, t.forge, t.repo, t.pr, reading, nil, w.CIWaits.timeout(*t.item.Target))
	if err != nil {
		w.log().Error("review reconcile: forge CI gate failed", "work_item", t.item.WorkItemID, "err", err)
		return
	}
	reason, message := step.reason, step.message
	switch step.kind {
	case ciProceed, ciHold:
		return
	case ciFix:
		reason = reasonCINotPassed
		message = "the forge's CI failed on the pull request's head after it was handed to review, and the Shift that wrote it has closed, so no fix round runs: " +
			checkList(step.reading.failing) + ". The pull request stays open and a person is asked to take over"
		aPersons, err := aPersonsChange(ctx, w.Store, t.forge, t.repo, t.item.Branch, t.pr, facts.HeadSHA)
		if err != nil {
			w.log().Warn("review reconcile: whose change the head holds is unknown", "work_item", t.item.WorkItemID, "head", facts.HeadSHA, "err", err)
		}
		if aPersons {
			message = "the forge's CI failed on a commit a person pushed after the pull request was handed to review: " +
				checkList(step.reading.failing) + ". No agent works on it, so whoever pushed it can finish it"
		}
	}
	moved, err := w.Store.LeaveReviewForCI(ctx, t.item.WorkItemID, reason, message)
	if err != nil || !moved {
		if err != nil {
			w.log().Error("review reconcile: leaving review failed", "work_item", t.item.WorkItemID, "err", err)
		}
		return
	}
	w.log().Info("review left: forge CI is not success", "work_item", t.item.WorkItemID, "repo", t.repo, "pr", t.pr,
		"head", facts.HeadSHA, "reason", reason)
	w.notifyCI(ctx, t, message)
}

// returnAfterCI moves an item the forge CI gate parked back to
// awaiting_review once the forge's CI passes on the head it was delivered at
// (ADR-0189). A new head, pushed after the delivery, does not count: nothing
// of Ploeg's reviewed it. It starts no Shift and spends nothing.
func (w *ReviewWatch) returnAfterCI(ctx context.Context, t reviewTarget, facts provider.PullRequestFacts, head *provider.CommitStatus, readErr error) {
	if readErr != nil || head == nil || head.State != provider.CommitSuccess || t.item.GatedHead == "" ||
		!strings.EqualFold(facts.HeadSHA, t.item.GatedHead) {
		return
	}
	moved, err := w.Store.ReturnToReviewAfterCI(ctx, t.item.WorkItemID, facts.HeadSHA)
	if err != nil || !moved {
		if err != nil {
			w.log().Error("review reconcile: return to review failed", "work_item", t.item.WorkItemID, "err", err)
		}
		return
	}
	w.log().Info("review re-entered: forge CI passed after the CI gate parked the item", "work_item", t.item.WorkItemID,
		"repo", t.repo, "pr", t.pr, "head", facts.HeadSHA)
	requestReviewAgain(ctx, w.Store, w.log().With("shift", t.item.ShiftID, "work_item", t.item.WorkItemID), t.item.ShiftID, t.forge, t.repo, t.pr)
	tp, externalID, _, ok := w.trackerTask(ctx, t)
	if !ok {
		return
	}
	var b strings.Builder
	b.WriteString("The forge's CI now passes on this item's pull request, so it is ready for review again.\n\n")
	if t.link != "" {
		fmt.Fprintf(&b, "**Pull request:** %s\n\n", t.link)
	}
	b.WriteString("This task waits for a review again.")
	if facts.Draft == nil || !*facts.Draft {
		b.WriteString(" Please review and merge; the agents never merge their own work.")
	}
	b.WriteString("\n")
	if err := tp.Comment(ctx, externalID, b.String()); err != nil {
		w.log().Error("tracker comment failed", "work_item", t.item.WorkItemID, "external_id", externalID, "err", err)
	}
	if err := tp.SetStatus(ctx, externalID, work.StateAwaitingReview); err != nil {
		w.log().Error("tracker status write failed", "work_item", t.item.WorkItemID, "external_id", externalID, "err", err)
	}
}

func (w *ReviewWatch) notifyCI(ctx context.Context, t reviewTarget, message string) {
	tp, externalID, version, ok := w.trackerTask(ctx, t)
	if !ok {
		return
	}
	var b strings.Builder
	b.WriteString("This item is no longer ready for review: " + untrusted.PlainText(message) + ".\n\n")
	if t.link != "" {
		fmt.Fprintf(&b, "**Pull request:** %s\n\n", t.link)
	}
	b.WriteString("This task now waits for a person. To start a new attempt, take Ploeg's account off it and assign it again.\n")
	if err := tp.Comment(ctx, externalID, b.String()); err != nil {
		w.log().Error("tracker comment failed", "work_item", t.item.WorkItemID, "external_id", externalID, "err", err)
	}
	if version {
		return
	}
	if err := tp.SetStatus(ctx, externalID, work.StateNeedsHuman); err != nil {
		w.log().Error("tracker status write failed", "work_item", t.item.WorkItemID, "external_id", externalID, "err", err)
	}
}

func (w *ReviewWatch) recordMergeCheck(ctx context.Context, t reviewTarget, read provider.PullRequestMergeability) {
	key := store.PullRequestKey{Forge: t.forge.Name(), Repo: t.repo, Number: t.pr}
	check, _, err := w.Store.RecordMergeCheck(ctx, key, t.item.WorkItemID, store.MergeObservation{
		Mergeable: read.Mergeable, HeadSHA: read.Facts.HeadSHA, BaseBranch: read.BaseBranch,
		RepeatAfter: w.ClaimFor / 2,
	}, time.Now())
	if err != nil {
		w.log().Error("review reconcile: merge state not recorded",
			"work_item", t.item.WorkItemID, "repo", t.repo, "pr", t.pr, "err", err)
		return
	}
	if !check.Entered || w.Conflicts == nil || t.item.Origin == work.OriginPullRequest || t.item.OwnWork || t.item.Branch == "" {
		return
	}
	base := read.BaseBranch
	if base == "" && t.item.Target != nil {
		base = t.item.Target.BaseBranch
	}
	w.Conflicts.RebaseConflicted(ctx, t.forge.Name(), t.repo, t.item.Branch, t.pr, base)
}

func (w *ReviewWatch) settle(ctx context.Context, t reviewTarget, next work.State, reason string) error {
	moved, err := w.Store.SettleReview(ctx, t.item.WorkItemID, next, reason)
	if err != nil || !moved {
		return err
	}
	w.log().Info("review settled", "work_item", t.item.WorkItemID, "state", string(next),
		"repo", t.repo, "pr", t.pr, "reason", reason)
	if w.OutcomeNotes && !t.item.OwnWork {
		if err := w.Store.ReviewOutcomeNote(ctx, t.item.WorkItemID, t.pr, next == work.StateDone, time.Now()); err != nil {
			w.log().Error("review outcome note not recorded; later Runs miss it", "work_item", t.item.WorkItemID, "pr", t.pr, "err", err)
		}
	}
	if next == work.StateDone && w.Versions != nil {
		w.Versions.SettleVersions(ctx)
	}
	w.notify(ctx, t, next)
	if next == work.StateDone && t.item.Kind == work.KindPrepareRepository {
		w.recheckPrepared(ctx, t)
	}
	return nil
}

// recheckPrepared re-inspects the target of a merged prepare pull request at
// once and writes target.readiness_changed when the verdict moved.
func (w *ReviewWatch) recheckPrepared(ctx context.Context, t reviewTarget) {
	if w.Readiness == nil || t.item.Target == nil {
		return
	}
	before, after, seen, registered := w.Readiness.Recheck(ctx, *t.item.Target)
	if !registered || after.Unknown || (seen && before.Ready == after.Ready) {
		return
	}
	key, _ := w.Readiness.KeyOf(*t.item.Target)
	w.log().Info("target readiness changed after its prepare pull request merged", "work_item", t.item.WorkItemID,
		"target", key, "ready", after.Ready)
	if err := w.Store.RecordReadinessChanged(ctx, t.item.WorkItemID, key, *t.item.Target, readinessWord(before, seen), readinessWord(after, true)); err != nil {
		w.log().Error("target.readiness_changed not audited", "work_item", t.item.WorkItemID, "err", err)
	}
}

func readinessWord(r target.Readiness, seen bool) string {
	switch {
	case !seen || r.Unknown:
		return "unknown"
	case r.Ready:
		return "ready"
	}
	return "not_ready"
}

func (w *ReviewWatch) notify(ctx context.Context, t reviewTarget, next work.State) {
	tp, externalID, version, ok := w.trackerTask(ctx, t)
	if !ok || (version || t.item.OwnWork) && next != work.StateDone {
		return
	}
	tellTrackerSettled(ctx, w.log().With("work_item", t.item.WorkItemID), tp, externalID, settledNotice{next: next, link: t.link, markDone: w.MarkTrackerDone, ownWork: t.item.OwnWork})
}

// settledNotice is what the tracker hears once a person merged or closed a
// pull request. rejection is the review that asked for changes nobody made
// before that, and ownWork says that no agent worked on it (ADR-0227).
type settledNotice struct {
	next      work.State
	link      string
	markDone  bool
	ownWork   bool
	rejection *store.RunReport
}

// tellTrackerSettled moves the task of a pull request that a person merged or
// closed and comments on it. The move comes first, so the comment does not
// call a task done that the tracker refused to mark done.
func tellTrackerSettled(ctx context.Context, log *slog.Logger, tp provider.TrackerProvider, externalID string, n settledNotice) {
	moved := true
	if n.next != work.StateDone || n.markDone {
		if err := tp.SetStatus(ctx, externalID, n.next); err != nil {
			moved = false
			log.Error("tracker status write failed", "external_id", externalID, "err", err)
		}
	}
	if err := tp.Comment(ctx, externalID, n.message(moved)); err != nil {
		log.Error("tracker comment failed", "external_id", externalID, "err", err)
	}
}

func (n settledNotice) message(moved bool) string {
	var b strings.Builder
	switch {
	case n.next != work.StateDone:
		b.WriteString("The pull request for this item was closed without merging.\n\n")
	case n.rejection != nil:
		b.WriteString("The pull request for this item was merged, and the last agent review of it still asks for changes.\n\n")
		if says := clipped(oneLine(n.rejection.Summary), maxStuckReasonRunes); says != "" {
			fmt.Fprintf(&b, "**The review says:** %s\n", untrusted.MarkdownLine(says))
		}
	default:
		b.WriteString("The pull request for this item was merged.\n\n")
	}
	if n.link != "" {
		fmt.Fprintf(&b, "**Pull request:** %s\n\n", n.link)
	}
	switch {
	case n.next != work.StateDone:
		b.WriteString("This task now waits for a person. To start a new attempt, take Ploeg's account off it and assign it again.\n")
	case n.markDone && !moved:
		b.WriteString("Ploeg could not mark this task done in the tracker. Please do that yourself: tasks that wait for this one do not start before.\n")
	case n.markDone && n.ownWork:
		b.WriteString("Ploeg marked the item done.\n")
	case n.markDone:
		b.WriteString("Ploeg marked the item done. If something is still missing, say so in a comment, take Ploeg's account off the task and assign it again.\n")
	default:
		b.WriteString("Ploeg marked its Work Item done. This task stays open until it is in production and its first telemetry has been seen.\n")
	}
	return b.String()
}

func (w *ReviewWatch) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}
