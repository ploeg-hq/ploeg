package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/boardview"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/shiftengine"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func (s *Server) actOnForgeEvent(ctx context.Context, providerName string, ev provider.ForgeEvent) {
	switch ev.Kind {
	case provider.ForgeCheckFailed:
		s.repairFailedCheck(ctx, providerName, ev)
	case provider.ForgeReviewSubmitted:
		switch ev.Review {
		case provider.ForgeReviewChangesRequested:
			s.reworkOnChangesRequested(ctx, providerName, ev)
		case provider.ForgeReviewCommented:
			if s.isPloegsOwnComment(ctx, ev) {
				return
			}
			s.keepPersonsComment(ctx, providerName, ev)
			if s.callsAgent(ctx, providerName, ev) {
				s.reworkOnChangesRequested(ctx, providerName, requestInComment(ev))
			} else if ev.Submitted {
				s.reworkOnChangesRequested(ctx, providerName, ev)
			}
			s.HearRequestsForChanges(ctx, providerName, ev.Repo, ev.Branch, ev.PR, ev.PullRequest.HeadSHA)
		}
	case provider.ForgeReviewerUpdated:
		s.HearRequestsForChanges(ctx, providerName, ev.Repo, ev.Branch, ev.PR, ev.PullRequest.HeadSHA)
	case provider.ForgePROpened, provider.ForgePRSynchronized:
		if s.OwnWork != nil && ev.PR > 0 && ev.Repo != "" {
			s.OwnWork.Consider(ctx, providerName, ev.Repo, ev.PR)
		}
		if s.PullRequestReads != nil && ev.PR > 0 && ev.Repo != "" {
			s.PullRequestReads.Consider(ctx, providerName, ev.Repo, ev.PR, ev.Actor)
		}
	}
}

func (s *Server) forgeEventOwner(ctx context.Context, providerName string, ev provider.ForgeEvent) (store.BranchOwner, bool) {
	owner, found, err := s.Store.FindBranchOwner(ctx, ev.Repo, ev.Branch)
	if err != nil {
		s.Log.Error("forge event: branch owner lookup failed", "provider", providerName, "kind", ev.Kind,
			"repo", ev.Repo, "branch", ev.Branch, "err", err)
		return store.BranchOwner{}, false
	}
	if !found {
		s.Log.Debug("forge event is not on a Ploeg branch", "provider", providerName, "kind", ev.Kind,
			"repo", ev.Repo, "branch", ev.Branch)
	}
	if found && (owner.Origin == work.OriginPullRequest || owner.OwnWork) {
		// The branch belongs to a pull request a person or a bot opened,
		// which a Team reads and never writes to (ADR-0109, ADR-0225): no
		// repair, no rework.
		s.Log.Debug("forge event is on a pull request Ploeg only reads", "provider", providerName, "kind", ev.Kind,
			"repo", ev.Repo, "branch", ev.Branch, "work_item", owner.WorkItemID)
		return owner, false
	}
	return owner, found
}

func (s *Server) repairFailedCheck(ctx context.Context, providerName string, ev provider.ForgeEvent) {
	owner, ok := s.forgeEventOwner(ctx, providerName, ev)
	if !ok {
		return
	}
	policy := s.FollowUps[owner.Team]
	if !policy.RepairFailedChecks {
		return
	}
	rebased, err := shiftengine.RebasedByAPerson(ctx, s.Store, s.Forges[providerName], ev.Repo, ev.Branch, ev.PR, ev.PullRequest.HeadSHA)
	if err != nil {
		s.Log.Warn("whether a person only rebased the pull request is unknown; a commit no Run delivered is left to them",
			"work_item", owner.WorkItemID, "pr", ev.PR, "head", ev.PullRequest.HeadSHA, "err", err)
	}
	s.queueRepair(ctx, owner, store.RepairRequest{
		SourceWorkItemID: owner.WorkItemID, Provider: providerName, Repo: ev.Repo,
		Branch: ev.Branch, PR: ev.PR, HeadSHA: ev.PullRequest.HeadSHA, Rebased: rebased, Detail: ev.Body, Cap: policy.RepairCap(),
	})
}

// RebaseConflicted queues a rebase Follow-Up on a pull request a Team owns
// once the forge has confirmed that it conflicts with its base branch, when
// that Team sets forgeFollowUps.rebaseOnConflict (ADR-0146).
func (s *Server) RebaseConflicted(ctx context.Context, forge, repo, branch string, pr int, base string) {
	owner, ok := s.forgeEventOwner(ctx, forge, provider.ForgeEvent{Kind: provider.ForgeMergeStateDirty, Repo: repo, Branch: branch, PR: pr})
	if !ok {
		return
	}
	policy := s.FollowUps[owner.Team]
	if !policy.RebaseOnConflict {
		s.Log.Info("pull request conflicts with its base; the Team does not rebase on conflict", "work_item", owner.WorkItemID,
			"team", owner.Team, "repo", repo, "pr", pr, "base", base)
		return
	}
	s.queueRepair(ctx, owner, store.RepairRequest{
		SourceWorkItemID: owner.WorkItemID, Provider: forge, Repo: repo,
		Branch: branch, PR: pr, Cap: policy.RepairCap(), Kind: store.RepairConflict, Base: base,
	})
}

func (s *Server) queueRepair(ctx context.Context, owner store.BranchOwner, req store.RepairRequest) {
	id, item, result, err := s.Store.CreateRepairFollowUp(ctx, req)
	if err != nil {
		s.Log.Error("repair follow-up failed", "source", owner.WorkItemID, "branch", req.Branch, "kind", string(req.Kind), "err", err)
		return
	}
	if result != store.FollowUpCreated {
		s.Log.Info("repair follow-up not created", "source", owner.WorkItemID, "branch", req.Branch,
			"pr", req.PR, "kind", string(req.Kind), "reason", string(result))
		if result == store.FollowUpCapped && req.Kind == store.RepairConflict {
			s.sayConflictIsLeft(ctx, owner, req)
		}
		return
	}
	s.Log.Info("repair follow-up queued", "id", id, "source", owner.WorkItemID, "team", item.Team,
		"branch", req.Branch, "pr", req.PR, "kind", string(req.Kind))
	if s.Engine != nil {
		if err := s.Engine.EnsureShift(ctx, id, item); err != nil {
			s.Log.Error("shift open failed; sweeper will repair", "id", id, "err", err)
		}
	}
}

const conflictLeftMarker = "<!-- ploeg:conflict-left -->"

// sayConflictIsLeft tells the people on a pull request that nobody resolves
// its conflict any more. Its task still asks them to merge it. It says so
// once: every merge into the base branch can confirm the conflict again.
func (s *Server) sayConflictIsLeft(ctx context.Context, owner store.BranchOwner, req store.RepairRequest) {
	fp := s.Forges[req.Provider]
	if fp == nil {
		return
	}
	comments, err := fp.Comments(ctx, req.Repo, req.PR)
	if err != nil {
		s.Log.Error("the pull request was not told that its conflict is left to a person: comments not read", "repo", req.Repo, "pr", req.PR, "err", err)
		return
	}
	for _, c := range comments {
		if strings.HasPrefix(strings.TrimSpace(c.Body), conflictLeftMarker) {
			return
		}
	}
	restart := "take Ploeg's account off the task and assign it again"
	if work.HeldByNoTracker(owner.Provider) {
		restart = "restart it in the application you follow this work in"
	}
	body := fmt.Sprintf(conflictLeftMarker+"\nThis pull request conflicts with `%s` again and no agent starts on it: its Team allows %d repair(s) per pull request and they are used.\n\n"+
		"Resolve the conflict on the branch, or %s to start a new attempt.\n", untrusted.PlainText(req.Base), req.Cap, restart)
	if err := fp.Comment(ctx, req.Repo, req.PR, body); err != nil {
		s.Log.Error("the pull request was not told that its conflict is left to a person", "repo", req.Repo, "pr", req.PR, "err", err)
	}
}

// sameRequestWithin is how much later than the last recorded request for
// changes the forge must date a request for it to be another one. It covers
// the delivery of a webhook and clocks that differ.
const sameRequestWithin = time.Minute

// heardWithin is how long a review without a verdict still starts an agent
// when no webhook named it. An older one was dealt with, or is too old to
// surprise its author with an agent.
const heardWithin = 24 * time.Hour

// HearRequestsForChanges acts on the requests for changes that stand on a pull
// request and that no webhook named, on a forge that lets Ploeg read them back.
func (s *Server) HearRequestsForChanges(ctx context.Context, forge, repo, branch string, pr int, head string) {
	fp := s.Forges[forge]
	reader, can := fp.(provider.ChangesRequestReader)
	if !can {
		return
	}
	owner, ok := s.forgeEventOwner(ctx, forge, provider.ForgeEvent{Kind: provider.ForgeReviewerUpdated, Repo: repo, Branch: branch, PR: pr})
	if !ok || !s.FollowUps[owner.Team].ReworkOnChangesRequested {
		return
	}
	requests, err := reader.OpenRequestsForChanges(ctx, repo, pr)
	if err != nil {
		s.Log.Warn("requests for changes not read from the forge; one without a webhook waits for the next check",
			"provider", forge, "repo", repo, "pr", pr, "err", err)
		return
	}
	for _, request := range requests {
		if s.isForgeBot(ctx, request.Reviewer) {
			continue
		}
		if request.WithoutVerdict {
			if time.Since(request.At) <= heardWithin {
				s.hearSubmittedReview(ctx, forge, owner, provider.ForgeEvent{Kind: provider.ForgeReviewSubmitted,
					Review: provider.ForgeReviewCommented, Submitted: true, ReviewID: request.ID, Repo: repo, PR: pr, Branch: branch,
					Actor: request.Reviewer, PullRequest: provider.PullRequestFacts{HeadSHA: head}})
			}
			continue
		}
		recorded, owned, err := s.Store.LastChangesRequested(ctx, fp.Name(), repo, pr, request.Reviewer)
		if err != nil {
			s.Log.Error("last request for changes not read", "repo", repo, "pr", pr, "err", err)
			return
		}
		if !owned || !request.At.After(recorded.Add(sameRequestWithin)) {
			continue
		}
		ev := provider.ForgeEvent{Kind: provider.ForgeReviewSubmitted, Review: provider.ForgeReviewChangesRequested, ReviewID: request.ID,
			Repo: repo, PR: pr, Branch: branch, Actor: request.Reviewer, PullRequest: provider.PullRequestFacts{HeadSHA: head}}
		if s.recordForgeEvent(ctx, fp, forge, ev) {
			s.reworkOnChangesRequested(ctx, forge, ev)
		}
	}
}

func (s *Server) hearSubmittedReview(ctx context.Context, forge string, owner store.BranchOwner, ev provider.ForgeEvent) {
	heard, err := s.Store.ReviewStored(ctx, owner.WorkItemID, forge, ev.Repo, ev.PR, store.SubmittedReviewPrefix+ev.ReviewID)
	if err != nil {
		s.Log.Error("whether a review was heard is unknown; the next check looks again", "repo", ev.Repo, "pr", ev.PR, "err", err)
		return
	}
	if heard {
		return
	}
	if _, refused := s.reworkRefusal(ctx, forge, s.FollowUps[owner.Team], ev); refused {
		return
	}
	if s.recordForgeEvent(ctx, s.Forges[forge], forge, ev) {
		s.reworkOnChangesRequested(ctx, forge, ev)
	}
}

// requestInComment is the request for changes a comment that calls an agent
// stands for. The comment is stored by itself, so the request repeats none of
// its text. A forge that gives a comment no id sends it once per head.
func requestInComment(ev provider.ForgeEvent) provider.ForgeEvent {
	id := ev.ReviewID
	if id == "" {
		sum := sha256.Sum256([]byte(ev.Actor + "\x00" + ev.PullRequest.HeadSHA + "\x00" + ev.Body))
		id = hex.EncodeToString(sum[:])
	}
	ev.ReviewID, ev.Body = store.CommentRequestPrefix+id, ""
	return ev
}

// asSubmitted is a review without a verdict as a request for changes. Its
// summary is stored as a comment, so the request repeats none of its text.
func asSubmitted(ev provider.ForgeEvent) provider.ForgeEvent {
	id := ev.ReviewID
	if id == "" {
		sum := sha256.Sum256([]byte(ev.Actor + "\x00" + ev.PullRequest.HeadSHA + "\x00" + ev.Body))
		id = hex.EncodeToString(sum[:])
	}
	ev.ReviewID, ev.Body = store.SubmittedReviewPrefix+id, ""
	return ev
}

// asksIn are the comments that make a review without a verdict a request for
// changes. A reply to somebody is part of a talk between people, unless it
// calls an agent. Nil, for any comment of the reviewer, when the forge did not
// say what the review holds or gave its summary no id.
func (s *Server) asksIn(ctx context.Context, providerName string, ev provider.ForgeEvent, comments []provider.ReviewComment) []string {
	if comments == nil || ev.ReviewID == "" && strings.TrimSpace(ev.Body) != "" {
		return nil
	}
	ids := []string{}
	if ev.ReviewID != "" {
		ids = append(ids, ev.ReviewID)
	}
	for _, c := range comments {
		said := ev
		said.Body = c.Body
		if !c.Reply || s.callsAgent(ctx, providerName, said) {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// reworkOnChangesRequested sends work back for a person who requested changes,
// in a review, with the comments of one, or in a comment that calls an agent.
// All take the same rights and count towards the same cap.
func (s *Server) reworkOnChangesRequested(ctx context.Context, providerName string, ev provider.ForgeEvent) {
	if ev.Actor == "" || s.isForgeBot(ctx, ev.Actor) {
		return
	}
	owner, ok := s.forgeEventOwner(ctx, providerName, ev)
	if !ok {
		return
	}
	policy := s.FollowUps[owner.Team]
	if !policy.ReworkOnChangesRequested {
		return
	}
	if s.Engine == nil {
		s.Log.Warn("changes requested but no shift engine is configured; review not acted on",
			"work_item", owner.WorkItemID, "pr", ev.PR)
		return
	}
	if refusal, refused := s.reworkRefusal(ctx, providerName, policy, ev); refused {
		s.Log.Warn("changes requested by a reviewer who may not send work back; review refused",
			"work_item", owner.WorkItemID, "team", owner.Team, "pr", ev.PR, "reviewer", ev.Actor, "reason", string(refusal))
		if err := s.Store.RecordReworkRefused(ctx, store.RefusedRework{
			WorkItemID: owner.WorkItemID, Provider: providerName, Repo: ev.Repo, PR: ev.PR,
			Reviewer: ev.Actor, Reason: refusal,
		}); err != nil {
			s.Log.Error("recording a refused review failed", "work_item", owner.WorkItemID, "pr", ev.PR, "err", err)
		}
		return
	}
	comments := s.takeInRequestedChanges(ctx, providerName, owner.WorkItemID, ev)
	inComment, called := strings.CutPrefix(ev.ReviewID, store.CommentRequestPrefix)
	commentID := ""
	if called && ev.Review == provider.ForgeReviewCommented {
		commentID = inComment
	}
	withoutVerdict := ev.Submitted && !called
	var asksIn []string
	if withoutVerdict {
		asksIn = s.asksIn(ctx, providerName, ev, comments)
	}
	if ev.ReviewID == "" {
		ev.ReviewID = s.requestIDOnForge(ctx, providerName, ev)
	}
	if withoutVerdict {
		ev = asSubmitted(ev)
	}
	action, err := s.Store.RecordChangesRequested(ctx, store.ChangesRequested{
		WorkItemID: owner.WorkItemID, Provider: providerName, Repo: ev.Repo, PR: ev.PR,
		Reviewer: ev.Actor, Body: ev.Body, HeadSHA: ev.PullRequest.HeadSHA, ReviewID: ev.ReviewID, CommentID: commentID,
		WithoutVerdict: withoutVerdict, AsksIn: asksIn, MaxReworks: policy.ReworkCap(),
	})
	if err != nil {
		s.Log.Error("recording requested changes failed", "work_item", owner.WorkItemID, "pr", ev.PR, "err", err)
		return
	}
	s.Log.Info("changes requested", "work_item", owner.WorkItemID, "team", owner.Team, "pr", ev.PR,
		"reviewer", ev.Actor, "action", string(action))
	switch action {
	case store.ReviewCapped:
		s.Log.Warn("changes requested but the Work Item reached its rework cap; a person decides what happens next",
			"work_item", owner.WorkItemID, "team", owner.Team, "pr", ev.PR, "max_reworks", policy.ReworkCap())
		s.answerUnstartedRequest(ctx, providerName, ev, fmt.Sprintf(
			"requests for changes already sent this work back %d times, the most its Team allows", policy.ReworkCap()), restartWithRequest(owner))
	case store.ReviewRecorded:
		if why, next := stoppedWork(owner); why != "" {
			s.answerUnstartedRequest(ctx, providerName, ev, why, next)
		}
	case store.ReviewLiveShift:
		if err := s.Engine.EvaluateItem(ctx, owner.WorkItemID); err != nil {
			s.Log.Error("shift evaluate failed; sweeper will repair", "work_item", owner.WorkItemID, "err", err)
		}
	case store.ReviewRequeued:
		item, err := s.Store.WorkItem(ctx, owner.WorkItemID)
		if err != nil {
			s.Log.Error("work item read failed; sweeper will open the shift", "work_item", owner.WorkItemID, "err", err)
			return
		}
		if err := s.Engine.EnsureShift(ctx, owner.WorkItemID, item); err != nil {
			s.Log.Error("shift open failed; sweeper will repair", "work_item", owner.WorkItemID, "err", err)
		}
	}
	switch action {
	case store.ReviewJoined, store.ReviewLiveShift, store.ReviewRequeued:
		var ids []string
		for _, c := range comments {
			ids = append(ids, c.ID)
		}
		if commentID != "" {
			ids = append(ids, commentID)
		}
		s.acknowledgeComments(ctx, providerName, ev, ids)
	}
}

const (
	acknowledgedAtOnce   = 20
	acknowledgeAllWithin = 5 * time.Second
)

// acknowledgeComments marks the comments an agent gets, so their author sees
// at once that they were heard. An agent that answers takes minutes. Of many
// comments the newest are marked: every one is in the agent's briefing.
func (s *Server) acknowledgeComments(ctx context.Context, providerName string, ev provider.ForgeEvent, ids []string) {
	fp, can := s.Forges[providerName].(provider.CommentAcknowledger)
	if !can {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, acknowledgeAllWithin)
	defer cancel()
	slices.Reverse(ids)
	marked := map[string]bool{}
	for _, id := range ids {
		if id == "" || marked[id] || len(marked) == acknowledgedAtOnce {
			continue
		}
		marked[id] = true
		if err := fp.AcknowledgeComment(ctx, ev.Repo, ev.PR, id); err != nil {
			s.Log.Warn("a comment an agent gets was not marked as seen", "provider", providerName, "repo", ev.Repo, "pr", ev.PR, "comment", id, "err", err)
		}
	}
}

// requestIDOnForge is the forge's own id for the review a webhook reported
// without one. The same request read back from the forge carries that
// id, so whichever of the two comes second is known as the same request. Empty
// when the forge has no such id or does not answer.
func (s *Server) requestIDOnForge(ctx context.Context, providerName string, ev provider.ForgeEvent) string {
	reader, can := s.Forges[providerName].(provider.ChangesRequestReader)
	if !can {
		return ""
	}
	requests, err := reader.OpenRequestsForChanges(ctx, ev.Repo, ev.PR)
	if err != nil {
		s.Log.Warn("request for changes not found on the forge; it may be counted twice", "provider", providerName,
			"repo", ev.Repo, "pr", ev.PR, "reviewer", ev.Actor, "err", err)
		return ""
	}
	for _, request := range requests {
		if strings.EqualFold(request.Reviewer, ev.Actor) && request.WithoutVerdict == ev.Submitted {
			return request.ID
		}
	}
	return ""
}

// restartWithRequest is how a person starts a new attempt that gets the
// request for changes. A tracker sends no event when Ploeg's account is
// assigned to a task it is still on, and work no tracker holds has no task.
func restartWithRequest(owner store.BranchOwner) string {
	restart := "Take Ploeg's account off the task and assign it again"
	if work.HeldByNoTracker(owner.Provider) {
		restart = "Restart it in the application you follow this work in"
	}
	return keptRequest(restart)
}

func keptRequest(restart string) string {
	return "Ploeg kept the request. " + restart + " to start a new attempt; its agents get the request with it."
}

// stoppedWork says why nothing starts by itself on this work, and what starts
// it. Both are empty for work that goes on.
func stoppedWork(owner store.BranchOwner) (why, next string) {
	untracked := work.HeldByNoTracker(owner.Provider)
	switch owner.State {
	case work.StateNeedsHuman, work.StateStale:
		return "this work already waits for a person", restartWithRequest(owner)
	case work.StateDone:
		why, next = "this work is finished", restartWithRequest(owner)
	case work.StateWithdrawn:
		why, next = "the task was taken off Ploeg", keptRequest("Assign the task to Ploeg again")
		if untracked {
			why = "this work was cancelled"
		}
	default:
		return "", ""
	}
	if untracked {
		next = "Start new work for it in the application you follow this work in."
	}
	return why, next
}

// answerUnstartedRequest tells the reviewer on the pull request that their
// request for changes put nobody to work, and what does.
func (s *Server) answerUnstartedRequest(ctx context.Context, providerName string, ev provider.ForgeEvent, why, next string) {
	fp := s.Forges[providerName]
	if fp == nil {
		return
	}
	body := fmt.Sprintf("No agent starts on the changes `%s` asked for: %s.\n\n%s\n", untrusted.PlainText(ev.Actor), why, next)
	if err := fp.Comment(ctx, ev.Repo, ev.PR, body); err != nil {
		s.Log.Error("the reviewer was not told that no agent starts", "repo", ev.Repo, "pr", ev.PR, "err", err)
	}
}

// keepPersonsComment stores a comment for the next Run that works on the pull
// request, from the same people whose request for changes sends work back
// (ADR-0151). A comment by anyone else is left on the forge.
func (s *Server) keepPersonsComment(ctx context.Context, providerName string, ev provider.ForgeEvent) {
	if ev.Actor == "" || strings.TrimSpace(ev.Body) == "" {
		return
	}
	owner, ok := s.forgeEventOwner(ctx, providerName, ev)
	if !ok {
		return
	}
	policy := s.FollowUps[owner.Team]
	if !policy.ReworkOnChangesRequested {
		return
	}
	if refusal, refused := s.reworkRefusal(ctx, providerName, policy, ev); refused {
		s.Log.Info("comment on the pull request left out of the next Run's briefing", "work_item", owner.WorkItemID,
			"pr", ev.PR, "author", ev.Actor, "reason", string(refusal))
		return
	}
	s.recordComment(ctx, providerName, owner.WorkItemID, ev, provider.ReviewComment{ID: ev.ReviewID, Body: ev.Body, Place: ev.Place}, ev.Edited)
}

func (s *Server) recordComment(ctx context.Context, providerName string, workItemID int64, ev provider.ForgeEvent, c provider.ReviewComment, edited bool) {
	body := c.Body
	if c.Place != nil {
		body = fmt.Sprintf("On %s:\n\n%s", c.Place, body)
	}
	if err := s.Store.RecordReviewComment(ctx, store.ReviewComment{
		WorkItemID: workItemID, Provider: providerName, Repo: ev.Repo, PR: ev.PR,
		Author: ev.Actor, Body: body, HeadSHA: ev.PullRequest.HeadSHA, CommentID: c.ID, Edited: edited,
	}); err != nil {
		s.Log.Error("recording a comment failed; the next Run is not told about it", "work_item", workItemID, "pr", ev.PR, "err", err)
	}
}

// takeInRequestedChanges stores the comments a request for changes belongs
// with before it starts an agent, and returns them, oldest first. Their own
// webhooks may still be on the way, or never come. Nil when the forge did not
// tell.
func (s *Server) takeInRequestedChanges(ctx context.Context, providerName string, workItemID int64, ev provider.ForgeEvent) []provider.ReviewComment {
	reader, can := s.Forges[providerName].(provider.ReviewCommentReader)
	if !can {
		return nil
	}
	comments, err := reader.ReviewCommentsBy(ctx, ev.Repo, ev.PR, ev.Actor)
	if err != nil {
		s.Log.Warn("comments of a request for changes not read; an agent that starts before their webhooks arrive misses them",
			"work_item", workItemID, "pr", ev.PR, "reviewer", ev.Actor, "err", err)
		return nil
	}
	said := []provider.ReviewComment{}
	for _, c := range comments {
		if strings.TrimSpace(c.Body) != "" {
			s.recordComment(ctx, providerName, workItemID, ev, c, true)
			said = append(said, c)
		}
	}
	return said
}

const takenBackTimeout = 10 * time.Second

// forgetCommentsTakenBack keeps the comments that people deleted or resolved
// since they wrote them out of the briefing of a Run that is being claimed. A
// forge that does not answer leaves them in. It goes before the claim's time is
// recorded, so a replay of the briefing leaves out the same comments.
func (s *Server) forgetCommentsTakenBack(ctx context.Context, run *store.ClaimedRun) {
	ctx, cancel := context.WithTimeout(ctx, takenBackTimeout)
	defer cancel()
	notes, err := s.Store.ShiftReviews(ctx, run.ShiftID, run.Round)
	if err != nil {
		s.Log.Error("comments people took back not looked for: reviews read failed", "shift", run.ShiftID, "err", err)
		return
	}
	type pullRequest struct {
		forge, repo string
		number      int
	}
	comments := map[pullRequest]map[string]int64{}
	for _, n := range notes {
		if !n.Comment || n.CommentID == "" {
			continue
		}
		pr := pullRequest{n.Provider, n.Repo, n.PR}
		if comments[pr] == nil {
			comments[pr] = map[string]int64{}
		}
		comments[pr][n.CommentID] = n.ID
	}
	for pr, stored := range comments {
		reader, can := s.Forges[pr.forge].(provider.TakenBackCommentReader)
		if !can {
			continue
		}
		gone, err := reader.CommentsTakenBack(ctx, pr.repo, pr.number, slices.Sorted(maps.Keys(stored)))
		if err != nil {
			s.Log.Warn("comments people took back not read; the Run is briefed with every comment",
				"provider", pr.forge, "repo", pr.repo, "pr", pr.number, "err", err)
			continue
		}
		for _, id := range gone {
			if err := s.Store.TakeBackComment(ctx, stored[id]); err != nil {
				s.Log.Error("a comment people took back stays in the briefing", "repo", pr.repo, "pr", pr.number, "err", err)
			}
		}
	}
}

func (s *Server) reworkRefusal(ctx context.Context, providerName string, policy work.ForgeFollowUps, ev provider.ForgeEvent) (store.ReworkRefusal, bool) {
	if policy.ListsReworkReviewer(ev.Actor) {
		return "", false
	}
	fp, ok := s.Forges[providerName]
	if !ok {
		return store.ReworkPermissionUnknown, true
	}
	writes, err := provider.HasWriteAccess(ctx, fp, ev.Repo, ev.Actor)
	if err != nil {
		safeErr := strings.ReplaceAll(err.Error(), "\n", "")
		safeErr = strings.ReplaceAll(safeErr, "\r", "")
		s.Log.Warn("reviewer write access unreadable", "provider", providerName, "repo", ev.Repo,
			"reviewer", ev.Actor, "err", safeErr)
		return store.ReworkPermissionUnknown, true
	}
	if !writes {
		return store.ReworkReviewerNotAllowed, true
	}
	return "", false
}

func (s *Server) isForgeBot(ctx context.Context, login string) bool {
	if strings.HasPrefix(login, provider.RunActorPrefix) {
		return true
	}
	return slices.ContainsFunc(s.forgeLogins(ctx), func(bot string) bool {
		return strings.EqualFold(strings.TrimSpace(bot), login)
	})
}

func (s *Server) isPloegsOwnComment(ctx context.Context, ev provider.ForgeEvent) bool {
	return ev.Review == provider.ForgeReviewCommented && (s.isForgeBot(ctx, ev.Actor) || isPloegsOwnNote(ev.Body))
}

// forgeLogins are the accounts Ploeg acts as: the configured ones, and the
// service accounts it made when a forge was connected on screen.
func (s *Server) forgeLogins(ctx context.Context) []string {
	made, err := s.Store.ConnectedServiceAccounts(ctx)
	if err != nil {
		s.Log.Error("service accounts of the connections not read; what they write may count as a person's", "err", err)
	}
	return slices.Concat(s.ForgeBots, made)
}

// isPloegsOwnNote recognises a report or finding Ploeg posted, whatever
// account posted it: a static forge need not name its account.
func isPloegsOwnNote(body string) bool {
	return strings.HasPrefix(strings.TrimSpace(body), ploegMarkerPrefix)
}

func reviewBriefing(notes []store.ReviewNote) []harness.Finding {
	out := make([]harness.Finding, 0, len(notes))
	var comments []provider.BoardComment
	var newest store.ReviewNote
	commented, called := map[string]bool{}, map[string]bool{}
	answerable := false
	for _, n := range notes {
		commented[n.Reviewer] = commented[n.Reviewer] || n.Comment
		answerable = answerable || n.Comment && n.CommentID != ""
	}
	for _, n := range notes {
		if n.Comment {
			comments, newest = append(comments, provider.BoardComment{ID: n.CommentID, Author: n.Reviewer, At: n.ReceivedAt, Text: transcript.WithoutKeys(n.Body)}), n
			continue
		}
		body := fmt.Sprintf("(the review requested changes without a summary; read the pull request's review comments. "+
			"When none says what must change, change nothing and ask %s in \"questions\".)", n.Reviewer)
		if commented[n.Reviewer] {
			body = "(the review requested changes without a summary; the reviewer's comments on the pull request are among these findings)"
		}
		if n.InComment || n.WithoutVerdict {
			if called[n.Reviewer] {
				continue
			}
			called[n.Reviewer] = true
			how := "called on you in a comment on the pull request"
			if n.WithoutVerdict {
				how = "reviewed the pull request and left comments"
			}
			body = askedInComments(n.Reviewer, how, commented[n.Reviewer], answerable)
		}
		if text := strings.TrimSpace(transcript.WithoutKeys(n.Body)); text != "" {
			body = untrusted.Frame(untrusted.SourceForgeReview, text)
		}
		role := "human review by " + n.Reviewer
		if n.PR > 0 {
			role = fmt.Sprintf("human review by %s on pull request #%d", n.Reviewer, n.PR)
		}
		out = append(out, harness.Finding{Role: role, Round: n.Round, Findings: body})
	}
	if quoted, ids := quoteAnswerableComments(comments, "What people wrote on the pull request, oldest first."); quoted != "" {
		out = append(out, harness.Finding{Role: fmt.Sprintf("human comments on pull request #%d", newest.PR), Round: newest.Round,
			Findings: untrusted.Frame(untrusted.SourceForgeReview, quoted), CommentIDs: ids})
	}
	return out
}

// answerableOnly clears the id of each comment no answer can stand under: the
// forge takes none, or its id is no id the outcome contract accepts.
func (s *Server) answerableOnly(notes []store.ReviewNote) []store.ReviewNote {
	for i, n := range notes {
		if _, can := s.Forges[n.Provider].(provider.CommentAnswerer); !can || !harness.CommentIDPattern.MatchString(n.CommentID) {
			notes[i].CommentID = ""
		}
	}
	return notes
}

func askedInComments(person, how string, stands, answerable bool) string {
	if !stands {
		return fmt.Sprintf("(%s %s and took that back since. Change nothing for it.)", person, how)
	}
	where := "in \"solution\""
	if answerable {
		where = "under that comment"
	}
	return fmt.Sprintf("(%s %s. What they wrote is among these findings. "+
		"Do what it asks. Where it asks a question, answer that %s and change nothing for it. "+
		"When you cannot tell what they want changed, ask %s in \"questions\".)", person, how, where, person)
}

const (
	ciLogJobs    = 3
	ciLogBytes   = 16 << 10
	ciLogTimeout = 20 * time.Second
)

// ciJobLogs reads the end of the log of the first ciLogJobs failing checks
// whose log the forge serves, by check name (ADR-0190 section 4). A log that
// cannot be read is left out: the briefing still names the check.
func (s *Server) ciJobLogs(ctx context.Context, target *work.Target, failures []store.CIFailure) map[string]string {
	if target == nil {
		return nil
	}
	forge := target.Forge
	if forge == "" && s.ClaimForges != nil {
		forge = s.ClaimForges.Default
	}
	reader, can := s.Forges[forge].(provider.CIJobLogReader)
	if !can {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, ciLogTimeout)
	defer cancel()
	repo := target.Owner + "/" + target.Repo
	logs := map[string]string{}
	for _, f := range failures {
		if len(logs) == ciLogJobs {
			break
		}
		text, err := reader.CIJobLog(ctx, repo, provider.CommitCheck{Context: f.Context, TargetURL: f.TargetURL}, ciLogBytes)
		if err != nil {
			s.Log.Warn("forge CI log not read; the briefing names the check without it", "repo", repo, "check", f.Context, "err", err)
			continue
		}
		if text = strings.TrimSpace(transcript.WithoutKeys(text)); text != "" {
			logs[f.Context] = text
		}
	}
	return logs
}

// forgeCIBriefing tells a fix round's writer which of the forge's checks
// failed on the pull request's head (ADR-0119), with the end of the log of
// each check in logs. Every check names where its log is.
func forgeCIBriefing(failures []store.CIFailure, logs map[string]string, round int) harness.Finding {
	return failingChecks("The forge's CI failed on the pull request's head, so the pull request is not ready for review. Fix what these checks report and push to the same branch. The checks, as the forge reported them:", failures, logs, round)
}

// repairedCIBriefing tells the reviewer after fix round round which checks that
// round had to repair. A reviewer in a sandbox without the project's toolchain
// otherwise approves the repair without knowing what was broken.
func repairedCIBriefing(failures []store.CIFailure, logs map[string]string, round int) harness.Finding {
	return failingChecks("The forge's CI failed on the commit before this one, and the writer's last round had to repair that. For each error below, find its cause in the code and check that the change takes it away, also where the same mistake stands elsewhere. Request changes when it does not. CI runs again on the new commit and you may not see its result, so do not write that these checks pass. The checks, as the forge reported them on the earlier commit:", failures, logs, round)
}

func failingChecks(lead string, failures []store.CIFailure, logs map[string]string, round int) harness.Finding {
	var b strings.Builder
	b.WriteString(lead + "\n\n")
	var checks strings.Builder
	for _, f := range failures {
		fmt.Fprintf(&checks, "- `%s`: %s", f.Context, f.State)
		if d := strings.TrimSpace(f.Description); d != "" {
			fmt.Fprintf(&checks, " (%s)", d)
		}
		if f.TargetURL != "" {
			fmt.Fprintf(&checks, ", log: %s", f.TargetURL)
		}
		checks.WriteString("\n")
	}
	for _, f := range failures {
		if text, read := logs[f.Context]; read {
			fmt.Fprintf(&checks, "\nThe end of the log of `%s`:\n\n%s\n", f.Context, text)
		}
	}
	b.WriteString(untrusted.Frame(untrusted.SourceForgeCI, checks.String()))
	return harness.Finding{Role: boardview.ForgeCIRole, Round: round - 1, Findings: b.String()}
}
