package store

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	// AuditTrialStarted is the audit action of a task that an agent on trial
	// does as well (ADR-0224).
	AuditTrialStarted = "trial.started"
	trialActor        = "ploegd:trials"
)

// startTrials lets the agent that is tried next to a Role of the Round that
// just opened do the same work (ADR-0224): a reading Role gets a shadow Run
// beside its own, a writing Role another version of the task. A task is tried
// once, and a trial that had its tasks takes no more.
func startTrials(ctx context.Context, tx pgx.Tx, workItemID, shiftID int64, team string, round int, roles []Role, asked runRequest) error {
	for _, r := range roles {
		trial := asked.roles.For(r.Name).Trial
		if trial == nil || r.Shadow || !canTry(r, *trial, asked) {
			continue
		}
		wanted, err := wantsTask(ctx, tx, team, workItemID, *trial)
		if err != nil {
			return err
		}
		if !wanted {
			continue
		}
		detail := map[string]any{"shift": shiftID, "round": round, "role": r.Name, "trial": trial.Ref, "agent": trial.Agent}
		if r.Writes {
			version, err := insertTriedVersion(ctx, tx, workItemID, r.Name, *trial, asked.roles)
			if err != nil {
				return err
			}
			if version == 0 {
				continue
			}
			detail["version"] = version
		} else if err := tryBeside(ctx, tx, workItemID, shiftID, team, round, r, *trial, asked); err != nil {
			return err
		}
		if err := audit(ctx, tx, trialActor, AuditTrialStarted, &workItemID, detail); err != nil {
			return err
		}
	}
	return nil
}

// canTry reports whether a worker can run what the trial asks for on this
// Role today. Unlike a choice that stands on a Role, a trial never falls back
// to the Role's default: that would show another agent than the one it names.
// A reading Role without a cap reserves the whole budget of the Shift, so
// nothing could run beside it.
func canTry(r Role, trial work.RoleTrial, asked runRequest) bool {
	harness, _ := asked.trying(trial).forRole(r.Name)
	offered := func(chosen string, offers []string) bool { return chosen == "" || slices.Contains(offers, chosen) }
	return !r.Selection.Carried(harness) && offered(trial.Harness, r.Selection.Harnesses) && offered(trial.Model, r.Selection.Models) &&
		(r.Writes || r.Cap > 0)
}

// trying is the request with the tried agent in place of the one that stands
// on the Role.
func (r runRequest) trying(trial work.RoleTrial) runRequest {
	r.roles = work.RoleChoices{trial.RoleChoice}
	return r
}

// wantsTask reports whether the trial takes this Work Item, which never holds
// for work a person does themselves (ADR-0227). A Run that Ploeg
// withdrew before a worker started it does not count. It holds the trial until
// the transaction ends, so two Shifts cannot both take its last task.
func wantsTask(ctx context.Context, tx pgx.Tx, team string, workItemID int64, trial work.RoleTrial) (bool, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "trial:"+team+":"+trial.Ref); err != nil {
		return false, err
	}
	var wanted bool
	err := tx.QueryRow(ctx, `WITH tried AS (
			SELECT COALESCE(w.version_of, w.id) AS task FROM work_items w WHERE w.team = $1 AND w.trial = $2
			UNION SELECT COALESCE(w.version_of, w.id) FROM agent_runs r JOIN work_items w ON w.id = r.work_item_id
				WHERE r.team = $1 AND r.trial = $2 AND (r.state <> 'finished' OR r.started_at IS NOT NULL))
		SELECT origin IN ('`+string(work.OriginAssignment)+`', '`+string(work.OriginOperator)+`') AND kind = '`+string(work.KindChange)+`'
			AND version_of IS NULL AND id NOT IN (SELECT task FROM tried) AND (SELECT count(*) FROM tried) < $3
			AND NOT `+ownWorkActive("work_items.id")+`
		FROM work_items WHERE id = $4`, team, trial.Ref, trial.Tasks, workItemID).Scan(&wanted)
	return wanted, err
}

// tryBeside adds a shadow Run of the tried agent to a reading Round. The Shift
// may spend what that Run may spend on top of its own budget, so the trial
// takes nothing from the work.
func tryBeside(ctx context.Context, tx pgx.Tx, workItemID, shiftID int64, team string, round int, r Role, trial work.RoleTrial, asked runRequest) error {
	r.Shadow, r.trial = true, trial.Ref
	if _, err := tx.Exec(ctx, `UPDATE shifts SET budget = budget + $2 WHERE id = $1 AND budget > 0
		AND NOT EXISTS (SELECT 1 FROM agent_runs WHERE shift_id = $1 AND trial = $3)`, shiftID, trial.CapUSD(r.Cap), trial.Ref); err != nil {
		return err
	}
	return insertPendingRun(ctx, tx, workItemID, shiftID, team, round, r, asked.trying(trial))
}

// insertTriedVersion queues the task once more with the tried agent on role,
// as another version of it (ADR-0215). It returns 0 when the task already has
// its maximum number of versions.
func insertTriedVersion(ctx context.Context, tx pgx.Tx, first int64, role string, trial work.RoleTrial, choices work.RoleChoices) (int64, error) {
	stored, err := encodeRoleChoices(choices.Tried(role))
	if err != nil {
		return 0, err
	}
	var id int64
	var team, title, externalID string
	err = tx.QueryRow(ctx, `INSERT INTO work_items (provider, external_id, revision, team, state, origin, priority, title, description, url,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule, route_hint, estimate_seconds,
			budget_usd, harness_requested, model_requested, acts_for, acts_for_proof, acts_for_act, handed_by, version_of, trial, role_choices, role_instructions)
		SELECT $2, $3, revision, team, 'queued', origin, priority, title, description, url,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule, route_hint, estimate_seconds,
			budget_usd, harness_requested, model_requested, acts_for, acts_for_proof, acts_for_act, handed_by, id, $4, $5, $6
		FROM work_items f WHERE id = $1 AND (SELECT count(*) FROM work_items v WHERE v.version_of = f.id) < $7
		ON CONFLICT (provider, external_id) DO NOTHING
		RETURNING id, team, title, external_id`,
		first, work.ProviderPloeg, versionExternalID(first, "trial-"+trial.Ref), trial.Ref, stored.choices, stored.instructions, MaxVersions-1).
		Scan(&id, &team, &title, &externalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return id, audit(ctx, tx, trialActor, "work_item.queued", &id, map[string]any{"external_id": externalID, "team": team, "title": title,
		"state": string(work.StateQueued), "harness": trial.Harness, "version_of": first, "trial": trial.Ref})
}
