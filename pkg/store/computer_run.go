package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// Why a Run could not be started on a person's own computer, or moved back to
// the cluster (ADR-0232).
var (
	ErrNoComputerRun      = errors.New("no Run of this Work Item waits for a person's own computer")
	ErrComputerRunStarted = errors.New("the Run already runs on a person's own computer")
)

// computerSessionOutlives is how long a computer's sandbox still reaches
// ploegd after its Run ended, to send again what got no answer.
const computerSessionOutlives = 5 * time.Minute

// ComputerSession is one start of a Run pod on a person's own computer
// (ADR-0232).
type ComputerSession struct {
	ID             string
	RunID, ShiftID int64
	WorkItemID     int64
	Team, Role     string
	Harness, Model string
	Round          int
	Writes         bool
	Person         string
	ClaimBy        time.Time
	// Ticket is what the sandbox proves itself with. Only
	// StartComputerSession returns it, once; the store keeps its hash.
	Ticket string
}

type computerRun struct {
	pendingRun
	harness, actsFor string
	running          bool
}

func lockComputerRun(ctx context.Context, tx pgx.Tx, workItemID int64) (computerRun, error) {
	r := computerRun{pendingRun: pendingRun{workItemID: workItemID}}
	err := tx.QueryRow(ctx, `
		SELECT id, shift_id, run_token, round, writes, COALESCE(model_selected, ''), role, team, COALESCE(harness_requested, ''), state = 'running'
		FROM agent_runs
		WHERE work_item_id = $1 AND state IN ('pending', 'running') AND carrier = '`+CarrierOwnComputer+`'
		ORDER BY id LIMIT 1
		FOR UPDATE`, workItemID).Scan(&r.runID, &r.shiftID, &r.token, &r.round, &r.writes, &r.model, &r.role, &r.team, &r.harness, &r.running)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNoComputerRun
	}
	if err != nil {
		return r, err
	}
	return r, tx.QueryRow(ctx, `SELECT acts_for FROM work_items WHERE id = $1`, workItemID).Scan(&r.actsFor)
}

func (r computerRun) startableBy(person string) error {
	switch {
	case r.actsFor == "":
		return ErrRunPersonUnknown
	case r.actsFor != person:
		return ErrNotRunPerson
	case r.running:
		return ErrComputerRunStarted
	default:
		return nil
	}
}

// StartComputerSession gives the person the Work Item's Run acts for a ticket
// with which one sandbox on their computer claims that Run before claimWithin
// is over. A new ticket ends the one before it. The Run waits until the
// sandbox claims it, so a computer that never gets that far costs nothing.
func (s *Store) StartComputerSession(ctx context.Context, workItemID int64, person, actor string, claimWithin time.Duration) (ComputerSession, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ComputerSession{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	run, err := lockComputerRun(ctx, tx, workItemID)
	if err != nil {
		return ComputerSession{}, err
	}
	if err := run.startableBy(person); err != nil {
		return ComputerSession{}, err
	}
	if err := endComputerSessions(ctx, tx, run.runID); err != nil {
		return ComputerSession{}, err
	}
	out := ComputerSession{ID: randomHex(16), RunID: run.runID, ShiftID: run.shiftID, WorkItemID: workItemID, Team: run.team, Role: run.role,
		Harness: run.harness, Model: run.model, Round: run.round, Writes: run.writes, Person: person, Ticket: randomHex(32), ClaimBy: time.Now().Add(claimWithin)}
	if _, err := tx.Exec(ctx, `INSERT INTO computer_sessions (id, run_id, person, ticket_hash, claim_by) VALUES ($1, $2, $3, $4, $5)`,
		out.ID, out.RunID, person, ticketHash(out.Ticket), out.ClaimBy); err != nil {
		return ComputerSession{}, err
	}
	if err := audit(ctx, tx, actor, "run.started_on_own_computer", &workItemID, map[string]any{
		"run": run.runID, "shift": run.shiftID, "role": run.role, "round": run.round, "harness": run.harness, "actsFor": person, "session": out.ID,
	}); err != nil {
		return ComputerSession{}, err
	}
	return out, tx.Commit(ctx)
}

func endComputerSessions(ctx context.Context, tx pgx.Tx, runID int64) error {
	_, err := tx.Exec(ctx, `UPDATE computer_sessions SET ended_at = now() WHERE run_id = $1 AND ended_at IS NULL`, runID)
	return err
}

func randomHex(bytes int) string {
	raw := make([]byte, bytes)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func ticketHash(ticket string) []byte {
	sum := sha256.Sum256([]byte(ticket))
	return sum[:]
}

const liveComputerSession = `c.ended_at IS NULL AND r.carrier = '` + CarrierOwnComputer + `' AND (
	(r.state = 'pending' AND c.claimed_at IS NULL AND c.claim_by > now())
	OR (r.state = 'running' AND c.claimed_at IS NOT NULL)
	OR (r.state = 'finished' AND c.claimed_at IS NOT NULL AND r.finished_at > now() - make_interval(secs => $2)))`

// ComputerSessionOf returns the live session a ticket belongs to, and
// ErrNoComputerRun when it has none: it never existed, a newer start replaced
// it, nobody claimed with it in time or its Run ended.
func (s *Store) ComputerSessionOf(ctx context.Context, ticket string) (ComputerSession, error) {
	var out ComputerSession
	err := s.pool.QueryRow(ctx, `
		SELECT c.id, c.person, c.claim_by, r.id, COALESCE(r.shift_id, 0), r.work_item_id, r.team, r.role, r.round, r.writes, COALESCE(r.harness_requested, ''), COALESCE(r.model_selected, '')
		FROM computer_sessions c JOIN agent_runs r ON r.id = c.run_id
		WHERE c.ticket_hash = $1 AND `+liveComputerSession, ticketHash(ticket), computerSessionOutlives.Seconds()).
		Scan(&out.ID, &out.Person, &out.ClaimBy, &out.RunID, &out.ShiftID, &out.WorkItemID, &out.Team, &out.Role, &out.Round, &out.Writes, &out.Harness, &out.Model)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNoComputerRun
	}
	return out, err
}

// ClaimComputerRun starts the one Run the session was made for, as a worker's
// claim on the cluster starts one: the same budget, Lease and place under the
// Team's concurrency cap. It is ErrNoWork when the Run is gone, somebody
// claimed with this session before, or the Team is full.
func (s *Store) ClaimComputerRun(ctx context.Context, sessionID, team, role, harness string, ttl time.Duration, cap float64, maxRunning int) (*ClaimedRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if full, err := teamAtCapacity(ctx, tx, team, maxRunning); err != nil {
		return nil, err
	} else if full {
		return nil, ErrNoWork
	}
	p := pendingRun{team: team, role: role, spendCap: s.TeamSpendCap(team), now: s.spendNow()}
	var person string
	err = tx.QueryRow(ctx, `
		SELECT r.id, r.shift_id, r.work_item_id, r.run_token, r.round, r.writes, COALESCE(r.model_selected, ''), c.person
		FROM computer_sessions c JOIN agent_runs r ON r.id = c.run_id
		WHERE c.id = $1 AND `+liveComputerSession+` AND r.state = 'pending'
		  AND r.team = $3 AND r.role = $4 AND r.harness_requested = $5
		FOR UPDATE OF r, c`, sessionID, computerSessionOutlives.Seconds(), team, role, harness).
		Scan(&p.runID, &p.shiftID, &p.workItemID, &p.token, &p.round, &p.writes, &p.model, &person)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoWork
	}
	if err != nil {
		return nil, err
	}
	actor := "team:" + team
	claimed, err := startPendingRun(ctx, tx, p, ttl, cap, actor, map[string]any{"carrier": CarrierOwnComputer, "actsFor": person, "session": sessionID})
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, s.refuseOverCap(ctx, actor, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE computer_sessions SET claimed_at = now() WHERE id = $1`, sessionID); err != nil {
		return nil, err
	}
	return claimed, tx.Commit(ctx)
}

// MoveToCluster is a person having the cluster do a Role that waits for their
// own computer.
type MoveToCluster struct {
	WorkItemID    int64
	Person, Actor string
	Selection     func(team, role string) RoleSelection
}

// MoveComputerRunToCluster gives a Run that waits for its person's computer to
// the cluster, now and in later Rounds. The Run's person decides, or anybody
// while Ploeg does not know them. A Run that runs is ErrComputerRunStarted.
func (s *Store) MoveComputerRunToCluster(ctx context.Context, in MoveToCluster) (runID int64, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	run, err := lockComputerRun(ctx, tx, in.WorkItemID)
	if err != nil {
		return 0, err
	}
	if err := run.startableBy(in.Person); err != nil && !errors.Is(err, ErrRunPersonUnknown) {
		return 0, err
	}
	if run.running {
		return 0, ErrComputerRunStarted
	}
	if err := endComputerSessions(ctx, tx, run.runID); err != nil {
		return 0, err
	}
	if err := forgetRunsOn(ctx, tx, in.WorkItemID, run.role); err != nil {
		return 0, err
	}
	if err := audit(ctx, tx, in.Actor, "run.moved_to_cluster", &in.WorkItemID, map[string]any{
		"run": run.runID, "shift": run.shiftID, "role": run.role, "round": run.round, "harness": run.harness,
	}); err != nil {
		return 0, err
	}
	carrier := in.Selection(run.team, run.role).carrierOf(run.harness, "")
	if _, err := tx.Exec(ctx, `UPDATE agent_runs SET carrier = NULLIF($2, '') WHERE id = $1`, run.runID, carrier); err != nil {
		return 0, err
	}
	if carrier != "" {
		err = waitForPerson(ctx, tx, waitingRun{workItemID: in.WorkItemID, team: run.team, role: run.role, harness: run.harness, carrier: carrier, round: run.round})
	} else {
		err = stopWaitingForPerson(ctx, tx, in.WorkItemID, run.shiftID)
	}
	if err != nil {
		return 0, err
	}
	return run.runID, tx.Commit(ctx)
}

func stopWaitingForPerson(ctx context.Context, tx pgx.Tx, workItemID, shiftID int64) error {
	_, err := tx.Exec(ctx, `UPDATE work_items SET updated_at = now(),
			state = CASE WHEN EXISTS (SELECT 1 FROM agent_runs WHERE shift_id = $2 AND started_at IS NOT NULL) THEN $3 ELSE $4 END
		WHERE id = $1`, workItemID, shiftID, string(work.StateActive), string(work.StateQueued))
	return err
}

func forgetRunsOn(ctx context.Context, tx pgx.Tx, workItemID int64, role string) error {
	asked, err := readRunRequest(ctx, tx, workItemID)
	if err != nil {
		return err
	}
	for i := range asked.roles {
		if asked.roles[i].Role == role {
			asked.roles[i].RunsOn = ""
		}
	}
	stored, err := encodeRoleChoices(slices.DeleteFunc(asked.roles, work.RoleChoice.Empty))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE work_items SET role_choices = $2, role_instructions = $3 WHERE id = $1`, workItemID, stored.choices, stored.instructions)
	return err
}
