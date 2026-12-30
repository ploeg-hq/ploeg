package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// HarnessOwnComputer is the Harness key of a Run a person carries out on their
// own computer, with the agent and the subscription they have there
// (ADR-0230). Ploeg starts nothing for it and holds no credential of it.
const HarnessOwnComputer = "own-computer"

// ownComputerRun is the condition on agent_runs that a Run is one a person
// carries out on their own computer.
const ownComputerRun = `COALESCE(harness_requested = '` + HarnessOwnComputer + `', false)`

// Why a Run on a person's own computer could not be taken, handed in or handed
// back (ADR-0230).
var (
	ErrNoOwnComputerRun = errors.New("no Run of this Work Item is for a person's own computer")
	ErrRunNotTaken      = errors.New("nobody works on this Run on their own computer")
	ErrRunHandedIn      = errors.New("this Run was handed in already")
)

// OwnComputerRun is a Run its person took to their own computer.
type OwnComputerRun struct {
	ClientClaim
	// AlreadyTaken is true when the person had taken the Run before, so its
	// branch may hold their work.
	AlreadyTaken bool
}

type ownComputerPending struct {
	pendingRun
	actsFor string
	running bool
}

func lockOwnComputerRun(ctx context.Context, tx pgx.Tx, workItemID int64) (ownComputerPending, error) {
	p := ownComputerPending{pendingRun: pendingRun{workItemID: workItemID, ownComputer: true}}
	err := tx.QueryRow(ctx, `
		SELECT id, shift_id, run_token, round, writes, COALESCE(model_selected, ''), role, team, state = 'running'
		FROM agent_runs
		WHERE work_item_id = $1 AND state IN ('pending', 'running') AND `+ownComputerRun+` AND carrier = '`+CarrierClient+`'
		ORDER BY id LIMIT 1
		FOR UPDATE`, workItemID).Scan(&p.runID, &p.shiftID, &p.token, &p.round, &p.writes, &p.model, &p.role, &p.team, &p.running)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNoOwnComputerRun
	}
	if err != nil {
		return p, err
	}
	return p, tx.QueryRow(ctx, `SELECT acts_for FROM work_items WHERE id = $1`, workItemID).Scan(&p.actsFor)
}

func (p ownComputerPending) refuseOthers(person string) error {
	switch p.actsFor {
	case "":
		return ErrRunPersonUnknown
	case person:
		return nil
	default:
		return ErrNotRunPerson
	}
}

// TakeOwnComputerRun starts the Work Item's Run for the person it acts for,
// who works on it on their own computer until hold has passed. It takes a
// writer's Lease and no budget, and Ploeg hands out no credential for it.
// Taking a Run the same person already took returns it again.
func (s *Store) TakeOwnComputerRun(ctx context.Context, workItemID int64, person, actor string, hold time.Duration) (OwnComputerRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OwnComputerRun{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	p, err := lockOwnComputerRun(ctx, tx, workItemID)
	if err != nil {
		return OwnComputerRun{}, err
	}
	if err := p.refuseOthers(person); err != nil {
		return OwnComputerRun{}, err
	}
	out := OwnComputerRun{ClientClaim: ClientClaim{RunID: p.runID, Team: p.team, ActsFor: person}, AlreadyTaken: p.running}
	if p.running {
		out.ClaimedRun, err = s.takenRun(ctx, tx, p.pendingRun)
	} else {
		var claimed *ClaimedRun
		if claimed, err = startPendingRun(ctx, tx, p.pendingRun, hold, 0, actor,
			map[string]any{"carrier": CarrierClient, "harness": HarnessOwnComputer, "actsFor": person}); err == nil {
			out.ClaimedRun = *claimed
		}
	}
	if err != nil {
		return OwnComputerRun{}, err
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs WHERE shift_id = $1 AND round < $2 AND writes)`,
		p.shiftID, p.round).Scan(&out.BranchExists); err != nil {
		return OwnComputerRun{}, err
	}
	return out, tx.Commit(ctx)
}

func (s *Store) takenRun(ctx context.Context, tx pgx.Tx, p pendingRun) (ClaimedRun, error) {
	item, err := s.WorkItem(ctx, p.workItemID)
	if err != nil {
		return ClaimedRun{}, err
	}
	choice, err := runChoice(ctx, tx, p.token)
	if err != nil {
		return ClaimedRun{}, err
	}
	run := ClaimedRun{Item: item, RunToken: p.token, ShiftID: p.shiftID, Role: p.role, Round: p.round, Writes: p.writes, Model: p.model, Choice: choice}
	return run, tx.QueryRow(ctx, `SELECT r.expires_at, sh.branch FROM agent_runs r JOIN shifts sh ON sh.id = r.shift_id WHERE r.id = $1`, p.runID).
		Scan(&run.Deadline, &run.Branch)
}

// OwnComputerTaken is a running Run on a person's own computer, as ploegd
// needs it to settle the Run from what the person hands in and what the forge
// shows.
type OwnComputerTaken struct {
	ClientSessionRun
	RunID      int64
	Team, Role string
	// Delivered is the head commit of the Work Item's pull request when a Run
	// last delivered it, and empty when none did.
	Delivered string
}

// OwnComputerRunTakenBy returns the Run of the Work Item that person works on.
// runID, when it is not zero, must be that Run; ErrRunHandedIn says that it
// was and has ended.
func (s *Store) OwnComputerRunTakenBy(ctx context.Context, workItemID, runID int64, person string) (OwnComputerTaken, error) {
	var out OwnComputerTaken
	var actsFor string
	err := s.pool.QueryRow(ctx, `
		SELECT a.id, a.team, a.role, a.run_token, a.writes, w.title, COALESCE(sh.branch, ''), w.acts_for,
		       COALESCE((SELECT p.delivery->>'head' FROM agent_runs p
		                 WHERE p.work_item_id = a.work_item_id AND p.writes AND p.state = 'finished' AND p.delivery->>'observed' IN ('opened', 'updated')
		                 ORDER BY p.id DESC LIMIT 1), ''),
		       COALESCE((SELECT array_agg(DISTINCT l) FROM agent_runs p CROSS JOIN LATERAL unnest(p.links) AS l
		                 WHERE p.work_item_id = a.work_item_id AND p.state = 'finished'), '{}')
		FROM agent_runs a
		JOIN work_items w ON w.id = a.work_item_id
		LEFT JOIN shifts sh ON sh.id = a.shift_id
		WHERE a.work_item_id = $1 AND a.state = 'running' AND a.harness_requested = $2 AND ($3 = 0 OR a.id = $3)
		ORDER BY a.id LIMIT 1`, workItemID, HarnessOwnComputer, runID).
		Scan(&out.RunID, &out.Team, &out.Role, &out.RunToken, &out.Writes, &out.Title, &out.Branch, &actsFor, &out.Delivered, &out.PriorLinks)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return out, s.whyNotTaken(ctx, workItemID, runID)
	case err != nil:
		return out, err
	case actsFor != person:
		return out, ErrNotRunPerson
	}
	return out, nil
}

func (s *Store) whyNotTaken(ctx context.Context, workItemID, runID int64) error {
	var ended bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs WHERE id = $1 AND work_item_id = $2 AND state = 'finished' AND outcome <> 'failed' AND `+ownComputerRun+`)`,
		runID, workItemID).Scan(&ended)
	switch {
	case err != nil:
		return err
	case ended:
		return ErrRunHandedIn
	default:
		return ErrRunNotTaken
	}
}

// RecordHandIn audits run.handed_in: a person ended the Run they did on their
// own computer, and what Ploeg made of it.
func (s *Store) RecordHandIn(ctx context.Context, workItemID, runID int64, actor string, outcome work.Outcome, pullRequest string) error {
	return s.recordAudit(ctx, actor, "run.handed_in", workItemID, map[string]any{
		"run": runID, "harness": HarnessOwnComputer, "outcome": outcome, "pullRequest": pullRequest})
}

// OwnComputerHandBack is a person giving a Run on their own computer back.
// RunID, when it is not zero, must be the Run. ToAgent gives it to the agent
// that normally does the Role; without it the Run waits for the person again.
type OwnComputerHandBack struct {
	WorkItemID, RunID int64
	Person, Actor     string
	ToAgent           bool
	Selection         func(team, role string) RoleSelection
}

// HandBackOwnComputerRun puts the Run back to waiting, as if nobody had taken
// it: its Lease and the attempt it counted go. With ToAgent every later Run of
// the Role goes to the agent too, and a Run nobody took can be given to it as
// well. The Run's person decides, or anybody while Ploeg does not know them.
func (s *Store) HandBackOwnComputerRun(ctx context.Context, in OwnComputerHandBack) (runID int64, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	p, err := lockOwnComputerRun(ctx, tx, in.WorkItemID)
	if err != nil {
		return 0, err
	}
	if err := p.refuseOthers(in.Person); err != nil && !(in.ToAgent && errors.Is(err, ErrRunPersonUnknown)) {
		return 0, err
	}
	if (in.RunID != 0 && in.RunID != p.runID) || (!in.ToAgent && !p.running) {
		return 0, ErrRunNotTaken
	}
	if p.running {
		if err := untakeRun(ctx, tx, p.pendingRun); err != nil {
			return 0, err
		}
	}
	if err := audit(ctx, tx, in.Actor, "run.handed_back", &in.WorkItemID, map[string]any{
		"run": p.runID, "shift": p.shiftID, "role": p.role, "round": p.round, "harness": HarnessOwnComputer, "toAgent": in.ToAgent, "wasTaken": p.running,
	}); err != nil {
		return 0, err
	}
	harness := HarnessOwnComputer
	if in.ToAgent {
		if harness, err = giveToAgent(ctx, tx, p.pendingRun, in.Selection(p.team, p.role)); err != nil {
			return 0, err
		}
	}
	if harness != "" {
		err = waitForClient(ctx, tx, in.WorkItemID, p.team, p.role, harness, p.round)
	}
	if err != nil {
		return 0, err
	}
	return p.runID, tx.Commit(ctx)
}

func untakeRun(ctx context.Context, tx pgx.Tx, p pendingRun) error {
	if _, err := tx.Exec(ctx, `UPDATE agent_runs SET state = 'pending', started_at = NULL, expires_at = NULL WHERE id = $1`, p.runID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM leases WHERE run_token = $1`, p.token); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE work_items SET attempts = GREATEST(attempts - 1, 0), updated_at = now() WHERE id = $1`, p.workItemID)
	return err
}

// giveToAgent moves a waiting Run to the Harness its Role has without the
// choice for the person's own computer, and takes that choice off the Work
// Item. It returns the Harness when a person's client carries that one too,
// and "" when a worker claims the Run.
func giveToAgent(ctx context.Context, tx pgx.Tx, p pendingRun, selection RoleSelection) (string, error) {
	asked, err := forgetOwnComputer(ctx, tx, p.workItemID, p.role)
	if err != nil {
		return "", err
	}
	harness, model := selection.Resolve(asked.forRole(p.role))
	carrier := selection.carrierOf(harness)
	if _, err := tx.Exec(ctx, `UPDATE agent_runs SET harness_requested = NULLIF($2, ''), model_selected = NULLIF($3, ''), carrier = NULLIF($4, '') WHERE id = $1`,
		p.runID, harness, model, carrier); err != nil {
		return "", err
	}
	if carrier != "" {
		return harness, nil
	}
	_, err = tx.Exec(ctx, `UPDATE work_items SET updated_at = now(),
			state = CASE WHEN EXISTS (SELECT 1 FROM agent_runs WHERE shift_id = $2 AND started_at IS NOT NULL) THEN $3 ELSE $4 END
		WHERE id = $1`, p.workItemID, p.shiftID, string(work.StateActive), string(work.StateQueued))
	return "", err
}

func forgetOwnComputer(ctx context.Context, tx pgx.Tx, workItemID int64, role string) (runRequest, error) {
	asked, err := readRunRequest(ctx, tx, workItemID)
	if err != nil {
		return asked, err
	}
	if asked.harness == HarnessOwnComputer {
		asked.harness = ""
	}
	for i := range asked.roles {
		if c := &asked.roles[i]; c.Role == role && c.Harness == HarnessOwnComputer {
			c.Harness, c.Agent = "", work.ChosenAgent{}
		}
	}
	asked.roles = slices.DeleteFunc(asked.roles, work.RoleChoice.Empty)
	stored, err := encodeRoleChoices(asked.roles)
	if err != nil {
		return asked, err
	}
	_, err = tx.Exec(ctx, `UPDATE work_items SET harness_requested = NULLIF($2, ''), role_choices = $3, role_instructions = $4 WHERE id = $1`,
		workItemID, asked.harness, stored.choices, stored.instructions)
	return asked, err
}
