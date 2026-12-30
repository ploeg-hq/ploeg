package httpapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// WorkItemRequeuer restarts stopped work from a chosen Round (ADR-0044). The
// shift engine implements it; without one, a requeue only queues the item
// for the pre-Shift dispatch path, from Round 1.
type WorkItemRequeuer interface {
	Requeue(ctx context.Context, workItemID int64, teams []string, actor, requester string,
		cmd store.RequeueCommand, poolLimitUSD float64) (store.Requeued, error)
}

type requeueBody struct {
	FromRound     *int     `json:"fromRound"`
	PoolUSD       *float64 `json:"poolUsd"`
	Note          *string  `json:"note"`
	CommandID     *string  `json:"commandId"`
	ExpectedState *string  `json:"expectedState"`
	Resume        *bool    `json:"resume"`
}

const maxRequeueNote = 4096

func (s *Server) handleOperatorRequeue(w http.ResponseWriter, r *http.Request) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return
	}
	id, ok := operatorID(w, r)
	if !ok {
		return
	}
	cmd := store.RequeueCommand{FromRound: 1}
	if r.ContentLength != 0 {
		var body requeueBody
		if !decodeExecution(w, r, &body) {
			return
		}
		var ok bool
		if cmd, ok = requeueCommand(w, body); !ok {
			return
		}
	}
	cmd.Person = actor
	if acting := r.Header.Get("X-Ploeg-Acting-User"); acting != "" {
		actor = acting
	}
	auditActor := "operator:" + p.Name + ":" + actor
	var res store.Requeued
	var err error
	if requeuer, ok := s.Engine.(WorkItemRequeuer); ok {
		res, err = requeuer.Requeue(r.Context(), id, p.Teams, auditActor, actor, cmd, p.BudgetLimitUSD)
	} else {
		res, err = s.requeueWithoutShifts(r.Context(), id, p.Teams, auditActor, cmd, p.BudgetLimitUSD)
	}
	if s.requeueError(w, err) {
		return
	}
	if !res.Replayed {
		s.notifyRequeued(r.Context(), res, actor)
	}
	operatorJSON(w, 200, map[string]any{"schemaVersion": "1.0", "requeue": map[string]any{
		"workItemId":      strconv.FormatInt(res.WorkItemID, 10),
		"team":            res.Team,
		"state":           string(res.State),
		"fromRound":       res.FromRound,
		"poolUsd":         res.PoolUSD,
		"shiftId":         optionalID(res.ShiftID),
		"previousShiftId": optionalID(res.PreviousShiftID),
		"commandId":       optionalString(res.CommandID),
		"replayed":        res.Replayed,
		"resume":          cmd.Resume,
	}})
}

func requeueCommand(w http.ResponseWriter, body requeueBody) (store.RequeueCommand, bool) {
	cmd := store.RequeueCommand{FromRound: 1, PoolUSD: body.PoolUSD}
	if body.CommandID == nil || !operatorName.MatchString(*body.CommandID) {
		operatorError(w, 400, "command_required", "A requeue body needs a commandId of 1 to 128 identifier characters.")
		return cmd, false
	}
	cmd.CommandID = *body.CommandID
	if body.FromRound != nil {
		if *body.FromRound < 1 {
			operatorError(w, 400, "invalid_requeue", "fromRound counts from 1.")
			return cmd, false
		}
		cmd.FromRound = *body.FromRound
	}
	if body.PoolUSD != nil && (math.IsNaN(*body.PoolUSD) || math.IsInf(*body.PoolUSD, 0) || *body.PoolUSD < 0) {
		operatorError(w, 400, "invalid_requeue", "poolUsd must be a non-negative amount.")
		return cmd, false
	}
	if body.Resume != nil && *body.Resume {
		if body.FromRound != nil {
			operatorError(w, 400, "invalid_requeue", "A resume reopens the Round that asked; leave out fromRound.")
			return cmd, false
		}
		cmd.Resume = true
	}
	if body.Note != nil {
		cmd.Note = strings.TrimSpace(*body.Note)
		if utf8.RuneCountInString(cmd.Note) > maxRequeueNote {
			operatorError(w, 400, "invalid_requeue", "A note is at most 4096 characters.")
			return cmd, false
		}
	}
	if body.ExpectedState != nil {
		expected, ok := work.ParseState(*body.ExpectedState)
		if !ok {
			operatorError(w, 400, "invalid_requeue", "expectedState is not a Work Item state.")
			return cmd, false
		}
		cmd.ExpectedState = string(expected)
	}
	return cmd, true
}

func (s *Server) requeueWithoutShifts(ctx context.Context, id int64, teams []string, actor string,
	cmd store.RequeueCommand, poolLimitUSD float64) (store.Requeued, error) {
	item, err := s.Store.ScopedWorkItem(ctx, id, teams)
	if err != nil {
		return store.Requeued{WorkItemID: id}, err
	}
	if cmd.FromRound != 1 {
		return store.Requeued{WorkItemID: id}, store.ErrRoundNotInPlan
	}
	req := store.RequeueRequest{WorkItemID: id, Teams: teams, Team: item.Team, Actor: actor, Command: cmd, Branch: work.Branch(item), Person: cmd.Person}
	if cmd.PoolUSD != nil {
		req.PoolUSD = *cmd.PoolUSD
	}
	if req.PoolUSD > poolLimitUSD {
		return store.Requeued{WorkItemID: id}, store.ErrPoolAboveLimit
	}
	return s.Store.RequeueWorkItem(ctx, req)
}

func (s *Server) requeueError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrWorkItemNotFound):
		operatorError(w, 404, "not_found", "The resource was not found in the consumer's scope.")
	case errors.Is(err, store.ErrOperatorOwned):
		operatorError(w, 409, "operator_owned", "This work item is bound to an execution and is restarted through it.")
	case errors.Is(err, store.ErrOwnWork):
		operatorError(w, 409, "own_work", "A person does this work item themselves. They hand it over to Ploeg to have agents work on it.")
	case errors.Is(err, store.ErrStateMismatch):
		operatorError(w, 409, "state_changed", "The work item is no longer in the expected state. Refresh it and try again.")
	case errors.Is(err, store.ErrNotRequeueable):
		operatorError(w, 409, "not_requeueable", "Only a needs_human, stale or awaiting_review work item with no open Shift can be requeued.")
	case errors.Is(err, store.ErrRequeueConflict):
		operatorError(w, 409, "command_conflict", "This commandId was already used for a different requeue.")
	case errors.Is(err, store.ErrNothingToReview):
		operatorError(w, 422, "nothing_to_review", "The Rounds before fromRound include a writing Round, and no earlier Shift opened or updated a pull request.")
	case errors.Is(err, store.ErrRoundNotInPlan):
		operatorError(w, 422, "round_not_in_plan", "fromRound is not a Round in the team's current plan.")
	case errors.Is(err, store.ErrNothingToResume):
		operatorError(w, 409, "nothing_to_resume", "The work item's last Shift did not stop on a question to a person or for a person who took it over, or the Team's plan has no Round to reopen.")
	case errors.Is(err, store.ErrQuestionUnanswered):
		operatorError(w, 409, "question_unanswered", "A question of the parked Round has no answer yet. Answer it first.")
	case errors.Is(err, store.ErrPoolAboveLimit):
		operatorError(w, 400, "pool_above_limit", "The pool exceeds the consumer's maxBudgetUsd.")
	case errors.Is(err, store.ErrNotTaker):
		operatorError(w, 409, "taken_over_by_another", "Another person took this work item over; only they hand it back.")
	default:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not confirm the requeue.", err)
	}
	return true
}

func (s *Server) notifyRequeued(ctx context.Context, res store.Requeued, actor string) {
	item, err := s.Store.WorkItem(ctx, res.WorkItemID)
	if err != nil {
		return
	}
	tp, ok := s.Trackers[item.Provider]
	if !ok {
		return
	}
	text := fmt.Sprintf("Restarted from Round %d by %s.", res.FromRound, work.PersonName(actor))
	answered, err := s.Store.AnsweredOffTracker(ctx, res.WorkItemID, res.PreviousShiftID)
	if err != nil {
		s.Log.Error("restart comment: answers not read", "work_item", res.WorkItemID, "err", err)
	}
	if answered {
		text += " Ploeg's question was answered outside this task. The next run reads that answer and the comments here."
	}
	if err := tp.Comment(ctx, item.ExternalID, text); err != nil {
		s.Log.Error("tracker comment failed", "work_item", res.WorkItemID, "err", err)
	}
}

// restartBriefing renders what a Run of a requeued Shift is told about the
// attempt before it (ADR-0044). The person's note is not in it: it is
// briefed with the operator notes.
func restartBriefing(b store.RestartBrief) harness.Finding {
	var text strings.Builder
	fmt.Fprintf(&text, "A person (%s) restarted this Work Item at round %d.", b.Actor, b.FromRound)
	if b.PreviousShiftID != 0 {
		reason := b.PreviousCloseReason
		if reason == "" {
			reason = "no close reason recorded"
		}
		fmt.Fprintf(&text, " The previous Shift (%d) closed: %s.", b.PreviousShiftID, reason)
	}
	if len(b.FailedRuns) > 0 {
		text.WriteString("\n\nRuns of the previous Shift that did not finish their work:\n")
		for _, f := range b.FailedRuns {
			role := f.Role
			if role == "" {
				role = "writer"
			}
			fmt.Fprintf(&text, "\n- %s, round %d, %s", role, f.Round, f.Outcome)
			if f.FailureReason != "" {
				fmt.Fprintf(&text, ": %s", f.FailureReason)
			}
			if summary := strings.TrimSpace(f.Summary); summary != "" {
				fmt.Fprintf(&text, ". Summary: %s", summary)
			}
		}
	}
	if h := b.HandedBack; h != nil {
		fmt.Fprintf(&text, "\n\n%s had taken over a Run and handed the Work Item back to round %d on branch %s. "+
			"The first writing Run stands on the branch as they left it and is told the commits they added.", h.Actor, h.Round, h.Branch)
	}
	return harness.Finding{Role: "operator restart", Round: b.FromRound, Findings: text.String()}
}

func optionalID(id int64) *string {
	if id == 0 {
		return nil
	}
	value := strconv.FormatInt(id, 10)
	return &value
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
