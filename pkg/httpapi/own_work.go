package httpapi

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/shiftengine"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

type ownWorkTask struct {
	Connection string `json:"connection"`
	ExternalID string `json:"externalId"`
}

type ownWorkBody struct {
	RequestID        string       `json:"requestId"`
	WorkItemID       string       `json:"workItemId"`
	Team             string       `json:"team"`
	Target           string       `json:"target"`
	Task             *ownWorkTask `json:"task"`
	Title            string       `json:"title"`
	Description      string       `json:"description"`
	Branch           string       `json:"branch"`
	ReviewWhenOpened bool         `json:"reviewWhenOpened"`
}

type ownWorkSpendBody struct {
	BudgetUSD *float64 `json:"budgetUsd"`
}

type ownPullRequestBody struct {
	Number int `json:"number"`
}

const ownWorkRule = "Supply a requestId and what the work is: the workItemId of a Work Item, or a team and a registered target key with either a task (connection and externalId) or a title of 1 to 200 characters. A description is at most 110000 characters and a branch is a valid branch name."

func (s *Server) registerOwnWork(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/operator/own-work", s.handleStartOwnWork)
	mux.HandleFunc("POST /api/v1/operator/work-items/{id}/own-work/pull-request", s.handleOwnPullRequest)
	mux.HandleFunc("POST /api/v1/operator/work-items/{id}/own-work/review", s.handleOwnReview)
	mux.HandleFunc("POST /api/v1/operator/work-items/{id}/own-work/hand-over", s.handleOwnHandOver)
	mux.HandleFunc("POST /api/v1/operator/work-items/{id}/own-work/finish", s.handleFinishOwnWork)
}

// handleStartOwnWork records that the person a request names does the work
// themselves (ADR-0225). It starts no agent and spends nothing.
func (s *Server) handleStartOwnWork(w http.ResponseWriter, r *http.Request) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return
	}
	var body ownWorkBody
	if !decodeExecution(w, r, &body) {
		return
	}
	start, ok := s.startOwnWork(w, r, p, body)
	if !ok {
		return
	}
	start.Consumer, start.RequestID, start.Teams = p.Name, body.RequestID, p.Teams
	start.Person, start.AuditActor = store.ActingPerson(r.Context(), actor), operatorAuditActor(r, p, actor)
	start.Branch, start.ReviewWhenOpened, start.BudgetUSD = body.Branch, body.ReviewWhenOpened, p.BudgetLimitUSD
	own, err := s.Store.StartOwnWork(r.Context(), start)
	if s.ownWorkError(w, err) {
		return
	}
	status := http.StatusOK
	if own.Created {
		status = http.StatusCreated
	}
	if !own.Replayed {
		s.Log.Info("a person does a work item themselves", "work_item", own.WorkItemID, "consumer", p.Name, "new", own.Created)
		if s.OwnWork != nil {
			s.OwnWork.MoveTask(r.Context(), own.WorkItemID, work.StateActive)
		}
	}
	s.answerOwnWork(w, r, status, own)
}

func (s *Server) startOwnWork(w http.ResponseWriter, r *http.Request, p OperatorPrincipal, body ownWorkBody) (store.StartOwnWork, bool) {
	var start store.StartOwnWork
	if !validOwnWork(body) {
		operatorError(w, 400, "invalid_own_work", ownWorkRule)
		return start, false
	}
	if body.WorkItemID != "" {
		id, err := strconv.ParseInt(body.WorkItemID, 10, 64)
		if err != nil {
			s.ownWorkError(w, store.ErrWorkItemNotFound)
			return start, false
		}
		start.WorkItemID = id
		return start, true
	}
	route := store.AdmitOperatorWorkItem{Team: body.Team, Target: body.Target}
	if !s.admissionTeam(w, p, &route) {
		return start, false
	}
	target, registered := s.Readiness.Target(body.Target)
	if !registered {
		operatorError(w, 422, "unknown_target", "The target is not a registered target key.")
		return start, false
	}
	start.Item = work.WorkItem{Title: strings.TrimSpace(body.Title), Description: body.Description}
	if body.Task != nil {
		var ok bool
		if start.Item, ok = s.taskSomebodyDoes(w, r, *body.Task); !ok {
			return start, false
		}
	}
	start.Item.Team, start.Item.Target = route.Team, &target
	return start, true
}

func validOwnWork(b ownWorkBody) bool {
	if !operatorName.MatchString(b.RequestID) || len(b.Description) > maxAdmissionDescription || len(b.Title) > 200 {
		return false
	}
	if b.Branch != "" && !work.ValidBranch(b.Branch) {
		return false
	}
	if b.WorkItemID != "" {
		return admissionVersionOf.MatchString(b.WorkItemID) && b.Team == "" && b.Target == "" && b.Task == nil && b.Title == "" && b.Description == ""
	}
	if !operatorName.MatchString(b.Team) || !operatorName.MatchString(b.Target) {
		return false
	}
	return (b.Task == nil) == (strings.TrimSpace(b.Title) != "")
}

// taskSomebodyDoes reads the tracker task a person does themselves. Its own
// title and description are what the Work Item says, as for an assignment.
func (s *Server) taskSomebodyDoes(w http.ResponseWriter, r *http.Request, task ownWorkTask) (work.WorkItem, bool) {
	id, valid := trackerID(task.ExternalID)
	if !valid {
		operatorError(w, 400, "invalid_own_work", ownWorkRule)
		return work.WorkItem{}, false
	}
	_, tracker, ok := s.trackerNamed(w, r, task.Connection)
	if !ok {
		return work.WorkItem{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), trackerReadWait)
	defer cancel()
	item, err := tracker.FetchItem(ctx, id)
	if err != nil {
		trackerReadFailed(w, err)
		return work.WorkItem{}, false
	}
	if item.Closed {
		operatorError(w, 409, "task_closed", "The task is closed in its tracker. Open it again to work on it.")
		return work.WorkItem{}, false
	}
	if err := readPeopleComments(ctx, tracker, &item); err != nil {
		s.Log.Warn("comments on the tracker item not read", "provider", tracker.Name(), "external_id", id, "err", err)
	}
	return item, true
}

// handleOwnPullRequest records which pull request holds the person's work,
// for one Ploeg did not find by its branch.
func (s *Server) handleOwnPullRequest(w http.ResponseWriter, r *http.Request) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return
	}
	id, ok := operatorID(w, r)
	if !ok {
		return
	}
	var body ownPullRequestBody
	if !decodeExecution(w, r, &body) {
		return
	}
	if body.Number <= 0 || body.Number > math.MaxInt32 {
		operatorError(w, 400, "invalid_pull_request", "number is the number of an open pull request.")
		return
	}
	if s.OwnWork == nil {
		operatorError(w, 503, "forge_unavailable", "Ploeg has no forge configured to read the pull request from.")
		return
	}
	own, err := s.OwnWork.Take(r.Context(), id, p.Teams, store.ActingPerson(r.Context(), actor), operatorAuditActor(r, p, actor), body.Number)
	if s.ownWorkError(w, err) {
		return
	}
	s.answerOwnWork(w, r, http.StatusOK, own)
}

// handleOwnReview has the Team's reading Roles read the person's pull
// request. One that already runs answers with replayed true.
func (s *Server) handleOwnReview(w http.ResponseWriter, r *http.Request) {
	cmd, item, ok := s.ownWorkSpend(w, r)
	if !ok {
		return
	}
	if s.Engine == nil || !s.Engine.CanReview(item.Team) {
		operatorError(w, 422, "team_cannot_review", "Team "+item.Team+" has no reading Role in its plan, so nobody can read the pull request.")
		return
	}
	own, err := s.Store.RequestOwnReview(r.Context(), cmd)
	if errors.Is(err, store.ErrOwnReviewRunning) {
		own, err = s.Store.OwnWork(r.Context(), cmd.WorkItemID)
		own.Replayed = true
	}
	if s.ownWorkError(w, err) {
		return
	}
	if !own.Replayed {
		s.Log.Info("review of a person's own pull request queued", "work_item", own.WorkItemID, "pr", own.PullRequest)
		own = s.openOwnShift(r.Context(), own)
	}
	s.answerOwnWork(w, r, http.StatusOK, own)
}

// handleOwnHandOver gives the person's work to the Team's agents, who go on
// with their branch when it has a pull request.
func (s *Server) handleOwnHandOver(w http.ResponseWriter, r *http.Request) {
	cmd, item, ok := s.ownWorkSpend(w, r)
	if !ok {
		return
	}
	if s.Engine == nil || !s.Engine.Dispatches(item.Team) {
		operatorError(w, 422, "team_not_dispatched", "The team has no plan and uniform dispatch is off, so no Shift can run this work.")
		return
	}
	if item.Target != nil {
		if key, registered := s.Readiness.KeyOf(*item.Target); registered {
			if v := s.Readiness.Admit(r.Context(), key); !v.Ready && !v.Unknown {
				refuseTargetNotReady(w, key, v, v.PrepareAvailable())
				return
			}
		}
	}
	own, err := s.Store.HandOverOwnWork(r.Context(), cmd)
	if s.ownWorkError(w, err) {
		return
	}
	s.Log.Info("a person handed their work over", "work_item", own.WorkItemID, "team", item.Team, "pr", own.PullRequest)
	s.answerOwnWork(w, r, http.StatusOK, s.openOwnShift(r.Context(), own))
}

// handleFinishOwnWork settles work its person says is done, with or without a
// pull request.
func (s *Server) handleFinishOwnWork(w http.ResponseWriter, r *http.Request) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return
	}
	id, ok := operatorID(w, r)
	if !ok {
		return
	}
	own, err := s.Store.FinishOwnWork(r.Context(), store.OwnWorkCommand{WorkItemID: id, Teams: p.Teams,
		Person: store.ActingPerson(r.Context(), actor), AuditActor: operatorAuditActor(r, p, actor)})
	if s.ownWorkError(w, err) {
		return
	}
	if !own.Replayed && s.OwnWork != nil && s.OwnWork.MarkTrackerDone {
		s.OwnWork.MoveTask(r.Context(), id, work.StateDone)
	}
	s.answerOwnWork(w, r, http.StatusOK, own)
}

// ownWorkSpend reads a command on own work that lets agents spend: the Team
// must take work, and act for a person when Runs prove who they act for.
func (s *Server) ownWorkSpend(w http.ResponseWriter, r *http.Request) (store.OwnWorkCommand, work.WorkItem, bool) {
	var cmd store.OwnWorkCommand
	p, actor, ok := executionActor(w, r)
	if !ok {
		return cmd, work.WorkItem{}, false
	}
	id, ok := operatorID(w, r)
	if !ok {
		return cmd, work.WorkItem{}, false
	}
	var body ownWorkSpendBody
	if r.ContentLength != 0 && !decodeExecution(w, r, &body) {
		return cmd, work.WorkItem{}, false
	}
	cmd = store.OwnWorkCommand{WorkItemID: id, Teams: p.Teams, Person: store.ActingPerson(r.Context(), actor),
		AuditActor: operatorAuditActor(r, p, actor), BudgetUSD: p.BudgetLimitUSD}
	if body.BudgetUSD != nil {
		budget := *body.BudgetUSD
		if math.IsNaN(budget) || math.IsInf(budget, 0) || budget <= 0 {
			operatorError(w, 400, "invalid_budget", "budgetUsd must be a positive amount.")
			return cmd, work.WorkItem{}, false
		}
		if budget > p.BudgetLimitUSD {
			operatorError(w, 400, "budget_above_limit", "budgetUsd exceeds the consumer's maxBudgetUsd.")
			return cmd, work.WorkItem{}, false
		}
		cmd.BudgetUSD = budget
	}
	item, err := s.Store.ScopedWorkItem(r.Context(), id, p.Teams)
	if s.ownWorkError(w, err) {
		return cmd, item, false
	}
	if rt, live := s.runtimeTeam(item.Team); live && !takesNewWork(w, rt) {
		return cmd, item, false
	}
	if s.TransactionTokens != nil && s.teamSponsor(item.Team) == "" {
		operatorError(w, 409, "team_without_sponsor", unsponsoredTeam(item.Team))
		return cmd, item, false
	}
	return cmd, item, true
}

func (s *Server) openOwnShift(ctx context.Context, own store.OwnWork) store.OwnWork {
	if s.OwnWork == nil {
		return own
	}
	s.OwnWork.Start(ctx, own.WorkItemID)
	if current, err := s.Store.OwnWork(ctx, own.WorkItemID); err == nil {
		return current
	}
	return own
}

func (s *Server) ownWorkError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrWorkItemNotFound):
		operatorError(w, 404, "not_found", "The resource was not found in the consumer's scope.")
	case errors.Is(err, store.ErrOperatorOwned):
		operatorError(w, 409, "operator_owned", "This work item is bound to an execution, which has a branch and a session of its own.")
	case errors.Is(err, store.ErrRequestConflict):
		operatorError(w, 409, "request_conflict", "This requestId already started other work. Use a new requestId for new work.")
	case errors.Is(err, store.ErrPloegWorksOnIt):
		operatorError(w, 409, "agents_work_on_it", "Agents work on this work item or are about to. Take it over or cancel it first.")
	case errors.Is(err, store.ErrAwaitsReview):
		operatorError(w, 409, "awaits_review", "An agent's pull request for this work item waits for review. Review it, or ask for changes there.")
	case errors.Is(err, store.ErrAnotherPersonsWork):
		operatorError(w, 409, "another_persons_work", "Another person does this work item themselves.")
	case errors.Is(err, store.ErrNotOwnWork):
		operatorError(w, 409, "not_own_work", "No person does this work item themselves now.")
	case errors.Is(err, store.ErrNoOwnPullRequest):
		operatorError(w, 409, "no_pull_request", "Ploeg knows no open pull request of this work yet. Open one from the work's branch, or name its number.")
	case errors.Is(err, store.ErrOwnReviewRunning):
		operatorError(w, 409, "review_running", "A review of this pull request is running. Wait until it is done.")
	case errors.Is(err, store.ErrNotRequeueable):
		operatorError(w, 409, "state_changed", "The work item changed meanwhile. Refresh it and try again.")
	case errors.Is(err, store.ErrPullRequestTaken):
		operatorError(w, 409, "pull_request_taken", "This pull request belongs to another work item.")
	case errors.Is(err, shiftengine.ErrPullRequestNotOpen):
		operatorError(w, 409, "pull_request_not_open", "This pull request is merged or closed. Name an open one.")
	case errors.Is(err, shiftengine.ErrPullRequestElsewhere):
		operatorError(w, 422, "pull_request_from_fork", "This pull request comes from a fork, which Ploeg cannot check out. Push the branch to the repository itself.")
	case errors.Is(err, provider.ErrNotFound):
		operatorError(w, 404, "pull_request_not_found", "The work item's repository has no pull request with this number.")
	case errors.Is(err, shiftengine.ErrForgeUnread):
		operatorError(w, 502, "forge_unavailable", "The forge did not say what this pull request is; try again later.")
	default:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not confirm the change.", err)
	}
	return true
}

func (s *Server) answerOwnWork(w http.ResponseWriter, r *http.Request, status int, own store.OwnWork) {
	item, err := s.Store.WorkItem(r.Context(), own.WorkItemID)
	if err != nil {
		s.operatorUnavailable(w, "unavailable", "Ploeg could not read the work item.", err)
		return
	}
	out := map[string]any{
		"workItemId":        strconv.FormatInt(own.WorkItemID, 10),
		"team":              item.Team,
		"state":             string(own.State),
		"by":                own.Person,
		"branch":            own.Branch,
		"target":            nil,
		"startedAt":         own.StartedAt.UTC(),
		"pullRequest":       nil,
		"reviewWhenOpened":  own.ReviewWhenOpened,
		"reviewRequestedAt": utcOrNil(own.ReviewRequestedAt),
		"handedOverAt":      utcOrNil(own.HandedOverAt),
		"canReview":         s.Engine != nil && s.Engine.CanReview(item.Team),
	}
	if t := item.Target; t != nil {
		out["target"] = store.OperatorTarget{Forge: t.Forge, Owner: t.Owner, Repo: t.Repo, BaseBranch: t.BaseBranch}
	}
	if own.PullRequest != 0 {
		out["pullRequest"] = store.OperatorOwnPullRequest{Number: own.PullRequest, URL: own.PullRequestURL}
	}
	operatorJSON(w, status, map[string]any{"schemaVersion": "1.0", "ownWork": out, "created": own.Created, "replayed": own.Replayed})
}

func utcOrNil(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	utc := at.UTC()
	return &utc
}

func (s *Server) sayWhoCanReview(item *store.OperatorItem) {
	if item.OwnWork != nil {
		item.OwnWork.CanReview = s.Engine != nil && s.Engine.CanReview(item.Team)
	}
}
