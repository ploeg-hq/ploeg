package store

import (
	"context"
	"slices"
)

// waitingSelection is one combination of Harness and model that pending Runs
// of a Role store, and whether a person chose either for the Work Item.
type waitingSelection struct {
	team, role, harness, model string
	harnessChosen, modelChosen bool
}

// ReselectWaitingRuns gives pending Runs the Harness and model their Role
// starts new Runs with, when configuration no longer has the ones they store.
// Each allowed Harness has its own workload and a claim selects on the stored
// one (ADR-0099), so without this a Run opened before a Team moved to another
// Harness is never claimed. It leaves a Harness or model a person chose for
// the Work Item alone, and Runs a person's own client carries. It returns how
// many Runs it changed.
func (s *Store) ReselectWaitingRuns(ctx context.Context, selection func(team, role string) RoleSelection) (int, error) {
	waiting, err := s.waitingSelections(ctx)
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, w := range waiting {
		harness, model := selection(w.team, w.role).replacing(w.harness, w.model)
		if w.harnessChosen {
			harness = w.harness
		}
		if w.modelChosen {
			model = w.model
		}
		if harness == w.harness && model == w.model {
			continue
		}
		n, err := s.reselect(ctx, w, harness, model)
		if err != nil {
			return changed, err
		}
		changed += n
	}
	return changed, nil
}

// replacing returns the Harness and model a waiting Run that stores these
// should store now: what it has while the Role still allows it, otherwise the
// Role's default. A Run never moves to a Harness a person's client carries,
// because that person has not been asked.
func (r RoleSelection) replacing(harness, model string) (string, string) {
	carried := slices.Contains(r.ClientCarried, r.DefaultHarness) || slices.Contains(r.RoutineCarried, r.DefaultHarness)
	if harness != "" && r.DefaultHarness != "" && !carried && !slices.Contains(r.Harnesses, harness) {
		harness = r.DefaultHarness
	}
	if model != "" && r.DefaultModel != "" && !slices.Contains(r.Models, model) {
		model = r.DefaultModel
	}
	return harness, model
}

const (
	waitingRuns   = `agent_runs r JOIN work_items w ON w.id = r.work_item_id WHERE r.state = 'pending' AND r.carrier IS NULL`
	harnessChosen = `COALESCE(COALESCE(w.role_choices->r.role->>'harness', w.harness_requested) = r.harness_requested, false)`
	modelChosen   = `COALESCE(COALESCE(w.role_choices->r.role->>'model', w.model_requested) = r.model_selected, false)`
)

func (s *Store) waitingSelections(ctx context.Context) ([]waitingSelection, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT r.team, r.role, COALESCE(r.harness_requested, ''), COALESCE(r.model_selected, ''), `+
		harnessChosen+`, `+modelChosen+` FROM `+waitingRuns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []waitingSelection
	for rows.Next() {
		var w waitingSelection
		if err := rows.Scan(&w.team, &w.role, &w.harness, &w.model, &w.harnessChosen, &w.modelChosen); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) reselect(ctx context.Context, from waitingSelection, harness, model string) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	rows, err := tx.Query(ctx, `UPDATE agent_runs SET harness_requested = NULLIF($5, ''), model_selected = NULLIF($6, '')
		WHERE id IN (SELECT r.id FROM `+waitingRuns+` AND r.team = $1 AND r.role = $2
			AND COALESCE(r.harness_requested, '') = $3 AND COALESCE(r.model_selected, '') = $4
			AND `+harnessChosen+` = $7 AND `+modelChosen+` = $8 ORDER BY r.id FOR UPDATE OF r SKIP LOCKED)
		RETURNING id, work_item_id`, from.team, from.role, from.harness, from.model, harness, model, from.harnessChosen, from.modelChosen)
	if err != nil {
		return 0, err
	}
	type changedRun struct{ id, workItemID int64 }
	var changed []changedRun
	for rows.Next() {
		var c changedRun
		if err := rows.Scan(&c.id, &c.workItemID); err != nil {
			rows.Close()
			return 0, err
		}
		changed = append(changed, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, c := range changed {
		if err := audit(ctx, tx, "ploegd:shift-engine", "run.reselected", &c.workItemID, map[string]any{
			"run": c.id, "role": from.role, "harness": harness, "model": model, "previousHarness": from.harness, "previousModel": from.model,
		}); err != nil {
			return 0, err
		}
	}
	return len(changed), tx.Commit(ctx)
}
