package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// CloseReasonNothingChanged closes a Shift whose writer changed nothing and
// left its words instead: an answer to a question, or why the code can stay
// as it is.
const CloseReasonNothingChanged = "nothing_changed"

// DoneAnswerTaken is the reason a Work Item is done without a change: a person
// took the writer's answer (ADR-0236).
const DoneAnswerTaken = "answer taken"

// ErrNoAnswerToTake refuses to settle a Work Item whose last Shift did not end
// with an answer that waits for a person.
var ErrNoAnswerToTake = errors.New("the work item has no answer that waits for a person")

// TakeAnswer is a person's word that the writer's answer settles the task.
type TakeAnswer struct {
	WorkItemID int64
	Teams      []string
	By         string
	AuditActor string
}

// AnswerTaken is a Work Item after a person took its answer. Replayed says
// that somebody did so before.
type AnswerTaken struct {
	State    work.State
	Replayed bool
}

// TakeAnswer settles a Work Item whose writer answered instead of changing
// something, and which a person says is answered (ADR-0236).
func (s *Store) TakeAnswer(ctx context.Context, cmd TakeAnswer) (AnswerTaken, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AnswerTaken{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var state work.State
	var waits, taken bool
	err = tx.QueryRow(ctx, `SELECT w.state, `+awaitsAnswerTakenSQL("w")+`,
			EXISTS (SELECT 1 FROM audit_log a WHERE a.work_item_id = w.id AND a.action = 'work_item.done' AND a.detail->>'reason' = $3)
		FROM work_items w WHERE w.id = $1 AND ($2::text[] IS NULL OR w.team = ANY($2)) FOR UPDATE OF w`,
		cmd.WorkItemID, cmd.Teams, DoneAnswerTaken).Scan(&state, &waits, &taken)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return AnswerTaken{}, ErrWorkItemNotFound
	case err != nil:
		return AnswerTaken{}, err
	case state == work.StateDone && taken:
		return AnswerTaken{State: state, Replayed: true}, nil
	case !waits:
		return AnswerTaken{}, ErrNoAnswerToTake
	}
	if _, err := tx.Exec(ctx, `UPDATE work_items SET state = 'done', next_eligible_at = NULL, updated_at = now() WHERE id = $1`, cmd.WorkItemID); err != nil {
		return AnswerTaken{}, err
	}
	if err := audit(ctx, tx, cmd.AuditActor, "work_item.done", &cmd.WorkItemID, map[string]any{
		"reason": DoneAnswerTaken, "person": cmd.By, "previous_state": string(state),
	}); err != nil {
		return AnswerTaken{}, err
	}
	return AnswerTaken{State: work.StateDone}, tx.Commit(ctx)
}

// awaitsAnswerTakenSQL is the condition that the last Shift of a row of
// work_items ended with an answer, and that a person has yet to say whether it
// settles the task.
func awaitsAnswerTakenSQL(alias string) string {
	return fmt.Sprintf(`(%[1]s.state = 'needs_human' AND NOT %[1]s.operator_owned AND NOT %[2]s
		AND COALESCE((SELECT sh.close_reason = '%[3]s' FROM shifts sh WHERE sh.work_item_id = %[1]s.id ORDER BY sh.id DESC LIMIT 1), false))`,
		alias, ownWorkActive(alias+".id"), CloseReasonNothingChanged)
}
