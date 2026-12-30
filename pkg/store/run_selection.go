package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// RoleSelection is what a Role may run and call when its Run is created
// (ADR-0098, ADR-0103). Harnesses are the Harness keys an admission may give
// the Role, Models the model aliases its inference policy lists. An empty
// default stores nothing on the Run.
type RoleSelection struct {
	Harnesses      []string
	DefaultHarness string
	Models         []string
	DefaultModel   string
	// ClientCarried lists the Harness keys whose Runs the person's own client
	// carries (ADR-0112): such a Run is never claimed by a worker.
	ClientCarried []string
	// RoutineCarried lists the Harness keys whose Runs ploegd starts by
	// firing the person's own routine (ADR-0197 section 7). Such a Run is
	// claimed by neither a worker nor a client.
	RoutineCarried []string
	// OwnComputer lists the Harness keys whose Run pod the person may run on
	// their own computer (ADR-0232).
	OwnComputer []string
}

// CarrierClient is the carrier of a Run the person's own client carries.
const CarrierClient = "client"

// CarrierRoutine is a Role's carrier when ploegd fires the person's own
// routine for the Run (ADR-0197 section 7), and the carrier its Runs are
// stored with: no worker and no client claims them; they wait for their
// person to fire their routine.
const CarrierRoutine = "routine"

// CarrierOwnComputer is the carrier of a Run whose pod runs on the computer
// of the person it acts for (ADR-0232). Only the sandbox that person starts
// claims it, and from then on it is a worker's Run like any other.
const CarrierOwnComputer = work.RunsOnOwnComputer

// clientStarted is the condition on agent_runs that no worker runs the Run:
// the person's client or routine does.
const clientStarted = `COALESCE(carrier IN ('` + CarrierClient + `', '` + CarrierRoutine + `'), false)`

// NeedsHumanStartFromClient is the needs_human reason code of a Work Item
// whose client-carried Run waits for its person to start it (ADR-0112).
const NeedsHumanStartFromClient = "start_from_claude_code"

// Resolve returns the Harness key and model a Run of this Role stores: the
// requested one when the Role allows it, otherwise the Role's default. Ploeg
// neither chooses nor learns the model on a person's own computer (ADR-0230).
func (r RoleSelection) Resolve(requestedHarness, requestedModel string) (harness, model string) {
	harness, model = r.DefaultHarness, r.DefaultModel
	if requestedHarness != "" && slices.Contains(r.Harnesses, requestedHarness) {
		harness = requestedHarness
	}
	if harness == HarnessOwnComputer {
		return harness, ""
	}
	if requestedModel != "" && slices.Contains(r.Models, requestedModel) {
		model = requestedModel
	}
	return harness, model
}

// Carried reports whether a person's own client or routine carries the Runs of
// this Harness, so that no worker claims them.
func (r RoleSelection) Carried(harness string) bool {
	return slices.Contains(r.ClientCarried, harness) || slices.Contains(r.RoutineCarried, harness)
}

// RunsOnOwnComputer reports whether the person may run this Harness on their
// own computer for the Role.
func (r RoleSelection) RunsOnOwnComputer(harness string) bool {
	return slices.Contains(r.OwnComputer, harness)
}

// carrierOf is the carrier a Run of this Harness is stored with, empty when a
// worker on the cluster claims it.
func (r RoleSelection) carrierOf(harness, runsOn string) string {
	switch {
	case harness == "":
		return ""
	case runsOn == work.RunsOnOwnComputer && r.RunsOnOwnComputer(harness):
		return CarrierOwnComputer
	case slices.Contains(r.RoutineCarried, harness):
		return CarrierRoutine
	case slices.Contains(r.ClientCarried, harness):
		return CarrierClient
	default:
		return ""
	}
}

// HarnessKey is the key a Harness and agent profile are selected by, as the
// chart's ploeg.qualificationHarnessName derives it: acp/<profile> for acp,
// whose empty profile is opencode, and the Harness name otherwise.
func HarnessKey(name, profile string) string {
	if name != "acp" {
		return name
	}
	if profile == "" {
		profile = "opencode"
	}
	return "acp/" + profile
}

func insertPendingRun(ctx context.Context, tx pgx.Tx, workItemID, shiftID int64, team string, round int, r Role, asked runRequest) error {
	token, err := newToken()
	if err != nil {
		return err
	}
	harness, model := r.Selection.Resolve(asked.forRole(r.Name))
	trial := r.trial
	if r.Writes {
		trial = asked.trial
	}
	carrier := r.Selection.carrierOf(harness, asked.runsOn(r.Name))
	_, err = tx.Exec(ctx, `
		INSERT INTO agent_runs (work_item_id, shift_id, team, role, round, writes, shadow, state, run_token, started_at, harness_requested, model_selected, carrier, trial)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', $8, NULL, NULLIF($9, ''), NULLIF($10, ''), NULLIF($11, ''), NULLIF($12, ''))`,
		workItemID, shiftID, team, r.Name, round, r.Writes, r.Shadow, token, harness, model, carrier, trial)
	if err != nil || carrier == "" {
		return err
	}
	return waitForPerson(ctx, tx, waitingRun{workItemID: workItemID, team: team, role: r.Name, harness: harness, carrier: carrier, round: round})
}

type waitingRun struct {
	workItemID                   int64
	team, role, harness, carrier string
	round                        int
}

func (r waitingRun) runsOn() string {
	if r.carrier == CarrierOwnComputer {
		return work.RunsOnOwnComputer
	}
	return ""
}

// waitForPerson parks a Work Item whose new Run no worker on the cluster
// claims at needs_human, naming the person it acts for: they start it from
// their own Claude Code (ADR-0112) or on their own computer (ADR-0230,
// ADR-0232).
func waitForPerson(ctx context.Context, tx pgx.Tx, run waitingRun) error {
	workItemID := run.workItemID
	var person, handedBy string
	err := tx.QueryRow(ctx, `
		UPDATE work_items SET state = 'needs_human', updated_at = now()
		WHERE id = $1 AND NOT operator_owned
		RETURNING acts_for, handed_by`, workItemID).Scan(&person, &handedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return audit(ctx, tx, "team:"+run.team, "work_item.needs_human", &workItemID, map[string]any{
		"reason": NeedsHumanStartFromClient, "runsOn": run.runsOn(), "message": ClientWaitMessage(run.harness, run.carrier, person, handedBy),
		"harness": run.harness, "actsFor": person, "handedBy": handedBy, "role": run.role, "round": run.round,
	})
}

// ClientWaitMessage is the sentence that tells people a Run of this Harness
// and carrier waits for its person (ADR-0112, ADR-0230, ADR-0232).
// operatorClientWaitJSON renders the same sentences in SQL.
func ClientWaitMessage(harness, carrier, person, handedBy string) string {
	own := harness == HarnessOwnComputer
	switch {
	case carrier == CarrierOwnComputer && person != "":
		return fmt.Sprintf(computerWaitForPerson, person)
	case carrier == CarrierOwnComputer && handedBy != "":
		return fmt.Sprintf(computerWaitForTrackerUser, handedBy)
	case carrier == CarrierOwnComputer:
		return computerWaitForNobody
	case person != "" && own:
		return fmt.Sprintf(ownComputerWaitForPerson, person)
	case person != "":
		return fmt.Sprintf(clientWaitForPerson, person)
	case handedBy != "" && own:
		return fmt.Sprintf(ownComputerWaitForTrackerUser, handedBy)
	case handedBy != "":
		return fmt.Sprintf(clientWaitForTrackerUser, handedBy)
	case own:
		return ownComputerWaitForNobody
	default:
		return clientWaitForNobody
	}
}

const (
	clientWaitForPerson      = "Start this from your Claude Code: it acts for %s, who claims it and dispatches it with their own Claude login."
	clientWaitForTrackerUser = "Start this from your Claude Code: it acts for tracker user %s, whom Ploeg cannot match to a person, so nobody can claim it until configuration maps them to one."
	clientWaitForNobody      = "Start this from your Claude Code: Ploeg does not know which person it acts for, so nobody can claim it."

	ownComputerWaitForPerson      = "This waits for %s, who works on it with the agent on their own computer."
	ownComputerWaitForTrackerUser = "This waits for tracker user %s, who chose their own computer. Ploeg cannot match them to a person, so nobody can take it until configuration maps them to one. Give it to the agent instead, or map them."
	ownComputerWaitForNobody      = "This waits for a person who works on it on their own computer, and Ploeg does not know who that is, so nobody can take it. Give it to the agent instead."

	computerWaitForPerson      = "This waits for %s, who starts the agent on their own computer."
	computerWaitForTrackerUser = "This waits for tracker user %s, who chose their own computer. Ploeg cannot match them to a person, so nobody can start it until configuration maps them to one. Run it on the cluster instead, or map them."
	computerWaitForNobody      = "This waits for a person who starts the agent on their own computer, and Ploeg does not know who that is, so nobody can start it. Run it on the cluster instead."
)

// runRequest is what a Work Item asks its Runs to use: a Harness and a model
// for every Role, and choices that go before them for the Role they name.
type runRequest struct {
	harness, model string
	roles          work.RoleChoices
	// trial is the trial this Work Item is the version of (ADR-0224).
	trial string
}

func (r runRequest) forRole(role string) (harness, model string) {
	choice := r.roles.For(role)
	return cmp.Or(choice.Harness, r.harness), cmp.Or(choice.Model, r.model)
}

func (r runRequest) runsOn(role string) string { return r.roles.For(role).RunsOn }

func readRunRequest(ctx context.Context, tx pgx.Tx, workItemID int64) (runRequest, error) {
	var r runRequest
	var stored storedChoices
	err := tx.QueryRow(ctx, `SELECT COALESCE(harness_requested, ''), COALESCE(model_requested, ''), role_choices, role_instructions, COALESCE(trial, '') FROM work_items WHERE id = $1`,
		workItemID).Scan(&r.harness, &r.model, &stored.choices, &stored.instructions, &r.trial)
	if err != nil {
		return r, err
	}
	r.roles, err = stored.decode()
	return r, err
}

// PendingHarnessRuns counts the pending Runs of a team and Role that store
// one Harness key.
type PendingHarnessRuns struct {
	Team    string
	Role    string
	Harness string
	Pending int
}

// PendingRunsByHarness counts pending Runs per team, Role and stored Harness
// key; Runs that store none are left out.
func (s *Store) PendingRunsByHarness(ctx context.Context) ([]PendingHarnessRuns, error) {
	return pendingRunsByHarness(ctx, s.pool)
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func pendingRunsByHarness(ctx context.Context, q querier) ([]PendingHarnessRuns, error) {
	rows, err := q.Query(ctx, `SELECT team, role, harness_requested, count(*) FROM agent_runs
		WHERE state = 'pending' AND harness_requested IS NOT NULL GROUP BY team, role, harness_requested ORDER BY team, role, harness_requested`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingHarnessRuns
	for rows.Next() {
		var p PendingHarnessRuns
		if err := rows.Scan(&p.Team, &p.Role, &p.Harness, &p.Pending); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ObservedHarnessVersions returns, per team, Role and Harness key, the newest
// Harness version a Run recorded.
func (s *Store) ObservedHarnessVersions(ctx context.Context, teams []string) (map[string]map[string]map[string]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (team, role, key) team, role, key, harness_version FROM (
			SELECT id, team, role, harness_version,
				CASE WHEN harness = 'acp' THEN 'acp/' || COALESCE(NULLIF(harness_profile, ''), 'opencode') ELSE harness END AS key
			FROM agent_runs WHERE harness_version IS NOT NULL AND harness IS NOT NULL AND team = ANY($1)) r
		ORDER BY team, role, key, id DESC`, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]map[string]string{}
	for rows.Next() {
		var team, role, key, version string
		if err := rows.Scan(&team, &role, &key, &version); err != nil {
			return nil, err
		}
		if out[team] == nil {
			out[team] = map[string]map[string]string{}
		}
		if out[team][role] == nil {
			out[team][role] = map[string]string{}
		}
		out[team][role][key] = version
	}
	return out, rows.Err()
}
