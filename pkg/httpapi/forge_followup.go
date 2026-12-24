package httpapi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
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
			s.keepPersonsComment(ctx, providerName, ev)
		}
	case provider.ForgePROpened, provider.ForgePRSynchronized:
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
	if found && owner.Origin == work.OriginPullRequest {
		// The branch belongs to a pull request someone else opened, which a
		// Team reads and never writes to (ADR-0109): no repair, no rework.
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
	s.queueRepair(ctx, owner, store.RepairRequest{
		SourceWorkItemID: owner.WorkItemID, Provider: providerName, Repo: ev.Repo,
		Branch: ev.Branch, PR: ev.PR, Detail: ev.Body, Cap: policy.RepairCap(),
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

// sameRequestWithin is how much later than the last recorded request for
// changes the forge must date a request for it to be another one. It covers
// the delivery of a webhook and clocks that differ.
const sameRequestWithin = time.Minute

// repeatedRequestForChanges is ev as the review it stands for when its
// reviewer asked for changes again, and false when they did something else.
func (s *Server) repeatedRequestForChanges(ctx context.Context, fp provider.ForgeProvider, ev provider.ForgeEvent) (provider.ForgeEvent, bool) {
	reader, can := fp.(provider.ChangesRequestReader)
	if !can || ev.Actor == "" || s.isForgeBot(ev.Actor) {
		return ev, false
	}
	recorded, owned, err := s.Store.LastChangesRequested(ctx, fp.Name(), ev.Repo, ev.PR, ev.Actor)
	if err != nil || !owned {
		if err != nil {
			s.Log.Error("last request for changes not read; a repeated one is missed", "repo", ev.Repo, "pr", ev.PR, "err", err)
		}
		return ev, false
	}
	request, err := reader.LastRequestForChanges(ctx, ev.Repo, ev.PR, ev.Actor)
	if err != nil {
		s.Log.Error("newest request for changes not read from the forge; a repeated one is missed",
			"provider", fp.Name(), "repo", ev.Repo, "pr", ev.PR, "err", err)
		return ev, false
	}
	if request == nil || !request.At.After(recorded.Add(sameRequestWithin)) {
		return ev, false
	}
	ev.Kind, ev.Review, ev.ReviewID = provider.ForgeReviewSubmitted, provider.ForgeReviewChangesRequested, request.ID
	return ev, true
}

func (s *Server) reworkOnChangesRequested(ctx context.Context, providerName string, ev provider.ForgeEvent) {
	if ev.Actor == "" || s.isForgeBot(ev.Actor) {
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
	action, err := s.Store.RecordChangesRequested(ctx, store.ChangesRequested{
		WorkItemID: owner.WorkItemID, Provider: providerName, Repo: ev.Repo, PR: ev.PR,
		Reviewer: ev.Actor, Body: ev.Body, HeadSHA: ev.PullRequest.HeadSHA, ReviewID: ev.ReviewID, MaxReworks: policy.ReworkCap(),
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
}

// keepPersonsComment stores a comment for the next Run that works on the pull
// request, from the same people whose request for changes sends work back
// (ADR-0151). A comment by anyone else is left on the forge.
func (s *Server) keepPersonsComment(ctx context.Context, providerName string, ev provider.ForgeEvent) {
	if ev.Actor == "" || s.isForgeBot(ev.Actor) || strings.TrimSpace(ev.Body) == "" {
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
	if err := s.Store.RecordReviewComment(ctx, store.ReviewComment{
		WorkItemID: owner.WorkItemID, Provider: providerName, Repo: ev.Repo, PR: ev.PR,
		Author: ev.Actor, Body: ev.Body, HeadSHA: ev.PullRequest.HeadSHA, CommentID: ev.ReviewID,
	}); err != nil {
		s.Log.Error("recording a comment failed; the next Run is not told about it", "work_item", owner.WorkItemID, "pr", ev.PR, "err", err)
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

func (s *Server) isForgeBot(login string) bool {
	if strings.HasPrefix(login, provider.RunActorPrefix) {
		return true
	}
	for _, bot := range s.ForgeBots {
		if strings.EqualFold(strings.TrimSpace(bot), login) {
			return true
		}
	}
	return false
}

func reviewBriefing(notes []store.ReviewNote) []harness.Finding {
	out := make([]harness.Finding, 0, len(notes))
	var comments []provider.BoardComment
	var newest store.ReviewNote
	for _, n := range notes {
		if n.Comment {
			comments, newest = append(comments, provider.BoardComment{Author: n.Reviewer, At: n.ReceivedAt, Text: transcript.WithoutKeys(n.Body)}), n
			continue
		}
		body := "(the review requested changes without a summary; read the pull request's review comments)"
		if text := strings.TrimSpace(transcript.WithoutKeys(n.Body)); text != "" {
			body = untrusted.Frame(untrusted.SourceForgeReview, text)
		}
		role := "human review by " + n.Reviewer
		if n.PR > 0 {
			role = fmt.Sprintf("human review by %s on pull request #%d", n.Reviewer, n.PR)
		}
		out = append(out, harness.Finding{Role: role, Round: n.Round, Findings: body})
	}
	if quoted := quoteComments(comments, "What people wrote on the pull request without requesting changes, oldest first."); quoted != "" {
		out = append(out, harness.Finding{Role: fmt.Sprintf("human comments on pull request #%d", newest.PR), Round: newest.Round,
			Findings: untrusted.Frame(untrusted.SourceForgeReview, quoted)})
	}
	return out
}

// forgeCIBriefing tells a fix round's writer which of the forge's checks
// failed on the pull request's head (ADR-0119). The forge serves no log
// through Ploeg, so each check names where its log is.
func forgeCIBriefing(failures []store.CIFailure, round int) harness.Finding {
	var b strings.Builder
	b.WriteString("The forge's CI failed on the pull request's head, so the pull request is not ready for review. Fix what these checks report and push to the same branch. The checks, as the forge reported them:\n\n")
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
	b.WriteString(untrusted.Frame(untrusted.SourceForgeCI, checks.String()))
	return harness.Finding{Role: "forge CI", Round: round - 1, Findings: b.String()}
}
