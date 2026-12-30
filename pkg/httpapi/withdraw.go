package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func (s *Server) withdraw(ctx context.Context, workItemID int64, teams []string, actor, reason string) (store.Withdrawal, bool, error) {
	return s.withdrawGuarded(ctx, workItemID, teams, actor, reason, store.WithdrawGuard{})
}

func (s *Server) withdrawGuarded(ctx context.Context, workItemID int64, teams []string, actor, reason string, guard store.WithdrawGuard) (store.Withdrawal, bool, error) {
	wd, err := s.Store.WithdrawWorkItemGuarded(ctx, workItemID, teams, actor, reason, guard)
	if err != nil || !wd.Withdrawn {
		return wd, true, err
	}
	blocked := true
	for _, token := range wd.StoppedRunTokens {
		if s.LLMControl == nil {
			break
		}
		if _, err := s.Store.LLMAccount(ctx, token); err != nil {
			continue
		}
		if err := s.LLMControl.Block(ctx, token); err != nil {
			blocked = false
			s.Log.Error("withdrawn run key block unresolved; the block sweep will retry", "work_item", workItemID)
		}
	}
	s.revokeFinishedRunCredentials(ctx, "withdrawn work item "+strconv.FormatInt(workItemID, 10), wd.ForgeTokenIDs...)
	s.Log.Info("work item withdrawn", "id", workItemID, "reason", reason, "shift", wd.ShiftID,
		"cancelled_runs", wd.CancelledRuns, "stopped_runs", len(wd.StoppedRunTokens), "keys_blocked", blocked)
	return wd, blocked, nil
}

// StopRunCredentials blocks the model keys of runTokens and revokes
// forgeTokenIDs, for Runs ploegd stopped outside a withdrawal (an expired
// drain, ADR-0198). A key the block cannot reach is retried by the block
// sweep.
func (s *Server) StopRunCredentials(ctx context.Context, reason string, runTokens, forgeTokenIDs []string) {
	for _, token := range runTokens {
		if s.LLMControl == nil {
			break
		}
		if _, err := s.Store.LLMAccount(ctx, token); err != nil {
			continue
		}
		if err := s.LLMControl.Block(ctx, token); err != nil {
			s.Log.Error("stopped run key block unresolved; the block sweep will retry", "reason", reason)
		}
	}
	s.revokeFinishedRunCredentials(ctx, reason, forgeTokenIDs...)
}

func (s *Server) trackerUnassigned(ctx context.Context, name string, ev provider.TrackerEvent) error {
	id, item, err := s.Store.TrackerWorkItemID(ctx, name, ev.ExternalID)
	if errors.Is(err, store.ErrWorkItemNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	team := ev.Team
	scope := ev.Scope.ID
	if scope == "" {
		scope = item.ExternalScope
	}
	if pinned, ok := s.pinnedTeam(scope); ok {
		team = pinned
	}
	if team != item.Team {
		s.Log.Info("unassignment ignored: the removed assignee is not the item's team",
			"provider", name, "external_id", ev.ExternalID, "team", item.Team, "assignee_team", team)
		return nil
	}
	_, _, err = s.withdraw(ctx, id, nil, "webhook:"+name, store.CloseReasonWithdrawnUnassigned)
	if errors.Is(err, store.ErrOperatorOwned) {
		s.Log.Info("unassignment ignored: the item is bound to an operator execution",
			"provider", name, "external_id", ev.ExternalID)
		return nil
	}
	if err != nil {
		return err
	}
	return s.withdrawVersions(ctx, id, "webhook:"+name, store.CloseReasonWithdrawnUnassigned)
}

// trackerClosed withdraws a Work Item whose tracker task was closed before any
// Run started, and settles a stopped one (needs_human, awaiting_review)
// without a tracker comment. A running Run is left to finish: stopping it
// takes an unassignment or an operator cancel. The close is recorded, so the
// engine opens no further Run and does not reopen the task.
func (s *Server) trackerClosed(ctx context.Context, name string, ev provider.TrackerEvent) error {
	id, item, err := s.Store.TrackerWorkItemID(ctx, name, ev.ExternalID)
	if errors.Is(err, store.ErrWorkItemNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if item.State == work.StateNeedsHuman || item.State == work.StateAwaitingReview {
		wd, err := s.Store.SettleClosedInTracker(ctx, id, "webhook:"+name)
		if errors.Is(err, store.ErrOperatorOwned) {
			return nil
		}
		if err == nil && wd.Withdrawn {
			s.Log.Info("work item settled: its task was closed in the tracker", "id", id, "previous_state", string(item.State))
		}
		return err
	}
	if item.State == work.StateActive {
		s.Log.Info("task closed while agents work on it: no further Run opens", "provider", name, "external_id", ev.ExternalID)
		return s.Store.NoteTaskClosed(ctx, id, "webhook:"+name)
	}
	if item.State != work.StateQueued {
		return nil
	}
	started, err := s.Store.WorkItemStarted(ctx, id)
	if err != nil {
		return err
	}
	if started {
		s.Log.Info("close ignored: the item has a running Run", "provider", name, "external_id", ev.ExternalID)
		return nil
	}
	_, _, err = s.withdraw(ctx, id, nil, "webhook:"+name, store.CloseReasonWithdrawnClosed)
	if errors.Is(err, store.ErrOperatorOwned) {
		return nil
	}
	return err
}

// givenAfterItClosed reports whether a person gave a finished task to Ploeg
// again: the event is then an edit of a task that was already closed. A read
// that fails keeps the event a close.
func (s *Server) givenAfterItClosed(ctx context.Context, name string, ev provider.TrackerEvent) bool {
	if ev.Item == nil || ev.Item.ClosedAt.IsZero() {
		return false
	}
	id, _, err := s.Store.TrackerWorkItemID(ctx, name, ev.ExternalID)
	if errors.Is(err, store.ErrWorkItemNotFound) {
		return false
	}
	var given bool
	if err == nil {
		given, err = s.Store.GivenToPloegAfter(ctx, id, ev.Item.ClosedAt)
	}
	if err != nil {
		s.Log.Error("closed tracker task: hand-over read failed", "provider", name, "external_id", ev.ExternalID, "err", err)
	}
	return given
}

func (s *Server) handleOperatorCancel(w http.ResponseWriter, r *http.Request) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return
	}
	id, ok := operatorID(w, r)
	if !ok {
		return
	}
	var guard store.WithdrawGuard
	if r.ContentLength != 0 {
		var body cancelBody
		if !decodeExecution(w, r, &body) {
			return
		}
		if body.CommandID == nil || !operatorName.MatchString(*body.CommandID) {
			operatorError(w, 400, "command_required", "A cancel body needs a commandId of 1 to 128 identifier characters.")
			return
		}
		guard.CommandID = *body.CommandID
		if guard.ExpectedShiftID, ok = parseExpectedShift(w, body.ExpectedShiftID, "invalid_request"); !ok {
			return
		}
	}
	if acting := r.Header.Get("X-Ploeg-Acting-User"); acting != "" {
		actor = acting
	}
	auditActor := "operator:" + p.Name + ":" + actor
	wd, blocked, err := s.withdrawGuarded(r.Context(), id, p.Teams, auditActor, store.CloseReasonWithdrawnByOperator, guard)
	if err == nil && waitsForItsTask(wd) && s.taskOutOfReach(r.Context(), id) {
		guard.TaskOutOfReach = true
		wd, blocked, err = s.withdrawGuarded(r.Context(), id, p.Teams, auditActor, store.CloseReasonWithdrawnByOperator, guard)
	}
	switch {
	case errors.Is(err, store.ErrWorkItemNotFound):
		operatorError(w, 404, "not_found", "The resource was not found in the consumer's scope.")
		return
	case errors.Is(err, store.ErrOperatorOwned):
		operatorError(w, 409, "operator_owned", "This work item is bound to an execution. Cancel the execution instead.")
		return
	case errors.Is(err, store.ErrShiftMismatch):
		operatorError(w, 409, "shift_changed", "The work item's open Shift is not the one expected. Nothing was withdrawn; refresh it and try again.")
		return
	case err != nil:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not confirm the cancellation.", err)
		return
	}
	var prepared *store.PrepareCancelled
	if wd.Withdrawn {
		if !guard.TaskOutOfReach && !wd.OwnWork {
			s.notifyWithdrawn(r.Context(), id, actor)
		}
		prepared = s.closePreparePullRequest(r.Context(), id, actor)
	}
	var shift *string
	if wd.ShiftID != 0 {
		value := strconv.FormatInt(wd.ShiftID, 10)
		shift = &value
	}
	cancellation := map[string]any{
		"workItemId":    strconv.FormatInt(id, 10),
		"state":         string(wd.State),
		"withdrawn":     wd.Withdrawn,
		"shiftId":       shift,
		"cancelledRuns": wd.CancelledRuns,
		"stoppedRuns":   len(wd.StoppedRunTokens),
		"keysBlocked":   blocked,
		"commandId":     optionalString(wd.CommandID),
		"replayed":      wd.Replayed,
	}
	if prepared != nil {
		state := "open"
		if prepared.Closed {
			state = "closed"
		}
		cancellation["pullRequest"] = map[string]any{"url": prepared.PullRequestURL, "state": state}
	}
	operatorJSON(w, 200, map[string]any{
		"schemaVersion": "1.0",
		"cancellation":  cancellation,
	})
}

// waitsForItsTask reports whether a cancel left a stopped item alone because
// closing its tracker task settles it.
func waitsForItsTask(wd store.Withdrawal) bool {
	if wd.Withdrawn || wd.Replayed {
		return false
	}
	return wd.State == work.StateNeedsHuman || wd.State == work.StateAwaitingReview || wd.State == work.StateStale
}

// taskOutOfReach reports whether Ploeg can no longer read the item's tracker
// task. A tracker answers a deleted task and a hidden one alike, so only a
// person's cancel acts on this, never the sweep.
func (s *Server) taskOutOfReach(ctx context.Context, workItemID int64) bool {
	item, err := s.Store.WorkItem(ctx, workItemID)
	if err != nil {
		s.Log.Error("cancel: work item read failed", "work_item", workItemID, "err", err)
		return false
	}
	tracker, ok := s.Trackers[item.Provider]
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, trackerReadWait)
	defer cancel()
	_, err = tracker.FetchItem(ctx, item.ExternalID)
	if err != nil {
		s.Log.Info("cancel: tracker task read failed", "work_item", workItemID, "out_of_reach", provider.OutOfReach(err), "err", err)
	}
	return provider.OutOfReach(err)
}

func (s *Server) notifyWithdrawn(ctx context.Context, workItemID int64, actor string) {
	item, err := s.Store.WorkItem(ctx, workItemID)
	if err != nil {
		return
	}
	tp, ok := s.Trackers[item.Provider]
	if !ok {
		return
	}
	body := "Ploeg stopped working this item: " + work.PersonName(actor) + " cancelled it.\n\nTake Ploeg's account off the task and assign it again to start a new attempt."
	if err := tp.Comment(ctx, item.ExternalID, body); err != nil {
		s.Log.Error("tracker comment failed", "work_item", workItemID, "err", err)
	}
}
