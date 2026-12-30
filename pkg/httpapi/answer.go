package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// handleOperatorTakeAnswer settles a Work Item whose writer answered instead
// of changing something, because a person says that this answers it
// (ADR-0236). It starts nothing and spends nothing.
func (s *Server) handleOperatorTakeAnswer(w http.ResponseWriter, r *http.Request) {
	p, actor, ok := executionActor(w, r)
	if !ok {
		return
	}
	id, ok := operatorID(w, r)
	if !ok {
		return
	}
	taken, err := s.Store.TakeAnswer(r.Context(), store.TakeAnswer{WorkItemID: id, Teams: p.Teams,
		By: store.ActingPerson(r.Context(), actor), AuditActor: operatorAuditActor(r, p, actor)})
	switch {
	case errors.Is(err, store.ErrWorkItemNotFound):
		operatorError(w, 404, "not_found", "The resource was not found in the consumer's scope.")
		return
	case errors.Is(err, store.ErrNoAnswerToTake):
		operatorError(w, 409, "no_answer_to_take", "The last attempt on this work item did not end with an answer that waits for a person. Refresh it to see where it stands.")
		return
	case err != nil:
		s.operatorUnavailable(w, "unavailable", "Ploeg could not confirm the change.", err)
		return
	}
	taskDone := false
	if !taken.Replayed {
		taskDone = s.OwnWork != nil && s.OwnWork.MarkTrackerDone && s.OwnWork.MoveTask(r.Context(), id, work.StateDone)
		s.logger().Info("a person took the answer of a work item", "work_item", id, "consumer", p.Name, "task_done", taskDone)
	}
	operatorJSON(w, 200, map[string]any{"schemaVersion": "1.0", "answerTaken": map[string]any{
		"workItemId": strconv.FormatInt(id, 10),
		"state":      taken.State,
		"by":         actor,
		"taskDone":   taskDone,
		"replayed":   taken.Replayed,
	}})
}
