package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// HandOver opens the Shift's current Round again for Roles whose Run ended
// stuck, each with the agent a person chose to go on with it (ADR-0222). The
// Work Item keeps that agent for every later Run of the Role, so a Role is
// handed over once.
func (s *Store) HandOver(ctx context.Context, shiftID int64, round int, roles []Role) error {
	_, err := s.reopenRound(ctx, shiftID, round, roles, func(ctx context.Context, tx pgx.Tx, workItemID int64) error {
		return handOverRoles(ctx, tx, shiftID, workItemID, round, roles)
	})
	return err
}

func handOverRoles(ctx context.Context, tx pgx.Tx, shiftID, workItemID int64, round int, roles []Role) error {
	var stored storedChoices
	if err := tx.QueryRow(ctx, `SELECT role_choices, role_instructions FROM work_items WHERE id = $1 FOR UPDATE`, workItemID).
		Scan(&stored.choices, &stored.instructions); err != nil {
		return err
	}
	choices, err := stored.decode()
	if err != nil {
		return err
	}
	for _, r := range roles {
		before := choices.For(r.Name)
		after, ok := choices.HandOver(r.Name)
		if !ok {
			return fmt.Errorf("nobody was chosen to go on with role %s of work item %d", r.Name, workItemID)
		}
		choices = after
		if err := audit(ctx, tx, "ploegd:shift-engine", "role.handed_over", &workItemID, map[string]any{
			"shift": shiftID, "round": round, "role": r.Name, "from": before.Agent, "to": choices.For(r.Name).Agent,
		}); err != nil {
			return err
		}
	}
	if stored, err = encodeRoleChoices(choices); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE work_items SET role_choices = $2, role_instructions = $3, updated_at = now() WHERE id = $1`,
		workItemID, stored.choices, stored.instructions)
	return err
}
