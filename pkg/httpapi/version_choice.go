package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/ploeg-hq/ploeg/pkg/store"
)

// VersionChooser is implemented by shiftengine.Engine. It does on the forge
// and on the tracker what a person's choice of a version asks (ADR-0233).
type VersionChooser interface {
	ReopenVersion(ctx context.Context, workItemID int64) error
	HandVersionOver(ctx context.Context, workItemID int64) store.ChosenPullRequest
	TellTaskOfChoice(ctx context.Context, workItemID int64, by string, pr store.ChosenPullRequest)
}

type chooseBody struct {
	CommandID *string `json:"commandId"`
}

// handleOperatorChoose makes one version of a task the one people go on with.
// Its pull request is open before anything is recorded, so a forge that
// refuses leaves the versions as they were.
func (s *Server) handleOperatorChoose(w http.ResponseWriter, r *http.Request) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return
	}
	id, ok := operatorID(w, r)
	if !ok {
		return
	}
	var body chooseBody
	if !decodeExecution(w, r, &body) {
		return
	}
	if body.CommandID == nil || !operatorName.MatchString(*body.CommandID) {
		operatorError(w, 400, "command_required", "Choosing a version needs a commandId of 1 to 128 identifier characters.")
		return
	}
	forge, ok := s.Engine.(VersionChooser)
	if !ok {
		operatorError(w, 503, "unavailable", "This Ploeg has no forge to prepare a version's pull request on.")
		return
	}
	ctx := context.WithoutCancel(r.Context())
	command := store.ChooseVersion{WorkItemID: id, Teams: p.Teams, CommandID: *body.CommandID, By: actor, AuditActor: operatorAuditActor(r, p, actor)}
	asked, err := s.Store.VersionToChoose(ctx, command)
	if err != nil {
		s.choiceRefused(w, id, err)
		return
	}
	if !asked.Replayed {
		err := forge.ReopenVersion(ctx, id)
		if errors.Is(err, store.ErrVersionMerged) {
			s.choiceRefused(w, id, err)
			return
		}
		if err != nil {
			s.logger().Error("version not chosen: its pull request is not open", "work_item", id, "err", err)
			operatorError(w, 502, "pull_request_not_open", "Ploeg could not make sure that this version's pull request is open. Nothing changed.")
			return
		}
	}
	choice, err := s.Store.ChooseVersion(ctx, command)
	if err != nil {
		s.choiceRefused(w, id, err)
		return
	}
	pr := forge.HandVersionOver(ctx, id)
	s.SettleVersions(ctx)
	if !choice.Already && !choice.Replayed {
		forge.TellTaskOfChoice(ctx, id, actor, pr)
		s.logger().Info("version chosen", "work_item", id, "instead_of", choice.InsteadOf, "repo", pr.Repository, "pr", pr.Number, "ready", pr.Ready)
	}
	operatorJSON(w, 200, map[string]any{"schemaVersion": "1.0", "choice": map[string]any{
		"workItemId": strconv.FormatInt(id, 10),
		"state":      choice.State,
		"insteadOf":  optionalID(choice.InsteadOf),
		"by":         actor,
		"commandId":  command.CommandID,
		"replayed":   choice.Replayed,
		"pullRequest": map[string]any{
			"repository": pr.Repository,
			"number":     pr.Number,
			"url":        optionalString(pr.URL),
			"ready":      pr.Ready,
		},
	}})
}

func (s *Server) choiceRefused(w http.ResponseWriter, id int64, err error) {
	switch {
	case errors.Is(err, store.ErrWorkItemNotFound):
		operatorError(w, 404, "not_found", "The resource was not found in the consumer's scope.")
	case errors.Is(err, store.ErrOperatorOwned):
		operatorError(w, 409, "operator_owned", "This work item is bound to an execution and has no versions.")
	case errors.Is(err, store.ErrNothingToChoose):
		operatorError(w, 409, "nothing_to_choose", "This task has one version.")
	case errors.Is(err, store.ErrVersionWithoutPullRequest):
		operatorError(w, 409, "version_without_pull_request", "This version has no pull request to go on with.")
	case errors.Is(err, store.ErrVersionMerged):
		operatorError(w, 409, "version_merged", "A version of this task is merged already.")
	case errors.Is(err, store.ErrVersionTakenBack):
		operatorError(w, 409, "version_taken_back", "Someone took this task back from Ploeg. Assign it again to go on with it.")
	case errors.Is(err, store.ErrChoiceConflict):
		operatorError(w, 409, "command_conflict", "This commandId was already used to choose another version.")
	case errors.Is(err, store.ErrChoiceReplaced):
		operatorError(w, 409, "choice_replaced", "Someone chose another version since. Refresh the task to see which one.")
	default:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not confirm the choice.", err)
	}
}

func (s *Server) awaitsChoice(ctx context.Context, workItemID string) bool {
	id, err := strconv.ParseInt(workItemID, 10, 64)
	if err != nil {
		return false
	}
	awaits, err := s.Store.AwaitsChoice(ctx, id)
	if err != nil {
		s.logger().Warn("the Run is not told whether a person still chooses between versions; it opens its pull request ready for review", "work_item", id, "err", err)
		return false
	}
	return awaits
}
