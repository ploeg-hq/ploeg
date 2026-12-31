package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/runname"
	"github.com/ploeg-hq/ploeg/pkg/spendcap"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// Shifts (ADR-0010): one Team's engagement with one Work Item, working it over
// a sequence of Rounds. A Round is either a fan-out of readers or a single
// writer, never both — and because a Round materialises its Runs as rows, the
// claim predicate and the KEDA scaler query are literally the same statement.
// See migrations/0007_shifts.sql for why that matters.

// ErrBudgetExhausted means the Shift pool cannot fund another Run. This is a
// gate outcome, not a failed Run: nothing is spawned, no key is minted and no
// attempt is burned (backlog #44, #60).
var ErrBudgetExhausted = errors.New("shift budget exhausted")

// ErrBranchHeld means a Run of another Work Item holds the Lease on the
// branch this writing Run would push to. A repair Follow-Up works on its
// source's branch, so one Lease per Work Item does not keep the two apart.
var ErrBranchHeld = errors.New("another Run is writing the branch")

// minViableAuthorization is the floor below which spawning is pointless — a
// Run against a few cents dies having achieved nothing while still costing an
// attempt and a pod. ADR-0012 calls this the floor, not just a ceiling.
const minViableAuthorization = 0.05

// Role is one slot in a Round.
type Role struct {
	Name string
	// Writes distinguishes a builder from a reviewer. A writing Role takes the
	// Shift's Lease and runs alone; readers take none and run beside each other.
	Writes bool
	// Cap bounds what one Run of this Role may spend. The minted credential is
	// min(Cap, poolRemaining), so a Run can never overrun the Shift ceiling.
	Cap float64
	// Shadow marks a reading Role whose verdict and findings are recorded and
	// never act (ADR-0096).
	Shadow bool
	// Selection resolves the Harness and model a Run of this Role stores
	// (ADR-0098, ADR-0103). Zero stores neither.
	Selection RoleSelection
	// trial is the consumer's id of the trial a shadow Run is for (ADR-0224).
	trial string
}

// OpenShift begins a Shift on a queued Work Item. The unique partial index
// shifts_one_live_per_item makes a second live Shift on the same item a
// database error rather than a race two Teams can both win.
//
// A Work Item a Run created carries the budget it was allotted (ADR-0031);
// its Shift pool is the smaller of that and budget, and never unmetered.
func (s *Store) OpenShift(ctx context.Context, workItemID int64, team, branch string, budget float64) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var allowed bool
	var allotted float64
	if err := tx.QueryRow(ctx, `SELECT state='queued' AND NOT operator_owned AND team=$2, budget_usd::float8 FROM work_items WHERE id=$1 FOR UPDATE`, workItemID, team).Scan(&allowed, &allotted); err != nil {
		return 0, err
	}
	if !allowed {
		return 0, ErrExecutionConflict
	}
	if allotted > 0 && (budget <= 0 || allotted < budget) {
		budget = allotted
	}
	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO shifts (work_item_id, team, branch, budget, reads_own_work)
		VALUES ($1, $2, $3, $4, `+ownWorkActive("$1::bigint")+`) RETURNING id`,
		workItemID, team, branch, budget).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// OpenRound materialises the next Round: one pending Run per Role.
//
// Refuses to mix writers and readers. That rule is the whole of the
// concurrency control, so it is enforced here rather than trusted to callers —
// a mixed Round would put a reader beside a writer mutating the same branch.
//
// fromRound is a compare-and-swap guard: the caller names the round it
// observed, and the advance happens only if the Shift is still there. Two
// evaluators — the outcome fast-path and the sweeper — may both conclude a
// Round is complete; without the guard the second would double-advance and
// materialise a duplicate roster.
func (s *Store) OpenRound(ctx context.Context, shiftID int64, fromRound int, roles []Role) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	round, err := openRound(ctx, tx, shiftID, fromRound, roles)
	if err != nil {
		return 0, err
	}
	return round, tx.Commit(ctx)
}

// ReplaceUnclaimedRound opens the Round after fromRound with roles instead of
// the Runs of fromRound, when no worker claimed one of those yet. They finish
// with why as their summary. When a worker was first it changes nothing and
// reports false.
func (s *Store) ReplaceUnclaimedRound(ctx context.Context, shiftID int64, fromRound int, roles []Role, why string) (int, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	withdrawn, err := withdrawUnclaimedRound(ctx, tx, shiftID, fromRound, why)
	if err != nil || !withdrawn {
		return 0, false, err
	}
	round, err := openRound(ctx, tx, shiftID, fromRound, roles)
	if err != nil {
		return 0, false, err
	}
	return round, true, tx.Commit(ctx)
}

// WithdrawUnclaimedRound finishes the Runs of round with why as their summary,
// when no worker claimed one of them yet. When a worker was first it changes
// nothing and reports false.
func (s *Store) WithdrawUnclaimedRound(ctx context.Context, shiftID int64, round int, why string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	withdrawn, err := withdrawUnclaimedRound(ctx, tx, shiftID, round, why)
	if err != nil || !withdrawn {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// withdrawUnclaimedRound reports false when a worker claimed a Run of round;
// the caller then rolls tx back.
func withdrawUnclaimedRound(ctx context.Context, tx pgx.Tx, shiftID int64, round int, why string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE agent_runs SET state = 'finished', finished_at = now(), summary = $3
		WHERE shift_id = $1 AND round = $2 AND state = 'pending'`, shiftID, round, "cancelled: "+why)
	if err != nil {
		return false, err
	}
	var claimed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_runs WHERE shift_id = $1 AND round = $2 AND started_at IS NOT NULL)`,
		shiftID, round).Scan(&claimed); err != nil {
		return false, err
	}
	return !claimed && tag.RowsAffected() > 0, nil
}

// RoundUnclaimed reports whether every Run of round still waits for a worker.
func (s *Store) RoundUnclaimed(ctx context.Context, shiftID int64, round int) (bool, error) {
	var unclaimed bool
	err := s.pool.QueryRow(ctx, `SELECT count(*) > 0 AND bool_and(state = 'pending' AND carrier IS NULL)
		FROM agent_runs WHERE shift_id = $1 AND round = $2`, shiftID, round).Scan(&unclaimed)
	return unclaimed, err
}

func openRound(ctx context.Context, tx pgx.Tx, shiftID int64, fromRound int, roles []Role) (int, error) {
	if len(roles) == 0 {
		return 0, errors.New("a round needs at least one role")
	}
	writers, err := checkRoundRoles(roles)
	if err != nil {
		return 0, err
	}

	var round int
	var workItemID int64
	var team string
	if err := tx.QueryRow(ctx,
		`UPDATE shifts SET round = round + 1 WHERE id = $1 AND round = $2 AND closed_at IS NULL
		 AND NOT EXISTS(SELECT 1 FROM operator_executions e WHERE e.shift_id=shifts.id)
		 RETURNING round, work_item_id, team`, shiftID, fromRound).
		Scan(&round, &workItemID, &team); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, fmt.Errorf("shift %d is not open at round %d", shiftID, fromRound)
		}
		return 0, err
	}

	asked, err := readRunRequest(ctx, tx, workItemID)
	if err != nil {
		return 0, err
	}
	for _, r := range roles {
		if err := insertPendingRun(ctx, tx, workItemID, shiftID, team, round, r, asked); err != nil {
			return 0, err
		}
	}
	if err := startTrials(ctx, tx, workItemID, shiftID, team, round, roles, asked); err != nil {
		return 0, err
	}
	if writers == 1 {
		if err := bindPendingReviews(ctx, tx, workItemID, shiftID, round); err != nil {
			return 0, err
		}
	}
	if err := audit(ctx, tx, "team:"+team, "round.opened", &workItemID,
		map[string]any{"shift": shiftID, "round": round, "roles": roleNames(roles)}); err != nil {
		return 0, err
	}
	return round, nil
}

// checkRoundRoles enforces the Round shape both OpenRound and ReopenRound
// rely on: readers or one writer (ADR-0010), and a shadow only as a reader
// (ADR-0096). It returns the number of writers.
func checkRoundRoles(roles []Role) (int, error) {
	writers := 0
	for _, r := range roles {
		if r.Writes {
			writers++
		}
		if r.Writes && r.Shadow {
			return 0, errors.New("a shadow Role only reads (ADR-0096)")
		}
	}
	if writers > 0 && writers != len(roles) {
		return 0, errors.New("a round is either readers or one writer, never both (ADR-0010)")
	}
	if writers > 1 {
		return 0, errors.New("a round admits at most one writer (ADR-0010)")
	}
	return writers, nil
}

func roleNames(roles []Role) []string {
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		out = append(out, r.Name)
	}
	return out
}

// MaxRunAttempts bounds how many times one Role may be re-run inside a single
// Round before the Shift gives up and asks for a person. It matches
// MaxAttempts, which bounds the same thing on the pre-Shift path.
const MaxRunAttempts = 3

// FailedRun is one Role whose Run in a Round ended `failed`, with the number
// of attempts it has had there, split by who is responsible.
//
// InfraAttempts are the subset the agent had no part in — an evicted pod, a
// dead node, a gateway that never answered. They are counted apart because
// they are bounded apart: see MaxInfraFailures.
type FailedRun struct {
	Role          string
	Writes        bool
	Shadow        bool
	Attempts      int
	InfraAttempts int
	// RetryIn is how long the Role still waits for its next attempt. Zero
	// once the wait is over, and when its newest Run did not fail on
	// infrastructure: see infraRetryWait. Never zero while the connection of
	// the repository no longer works.
	RetryIn time.Duration
}

// infraRetryWait is the pause between a Role's infrastructure failure in a
// Round and its next attempt. The first retry is immediate, because an evicted
// pod usually finds a healthy node. A second failure says the outage lasts, so
// the waits then follow the steps of requeueAfterInfraFailure. Without them a
// forge that restarts burns MaxInfraFailures in under a minute.
func infraRetryWait(failures int) time.Duration {
	switch {
	case failures <= 1:
		return 0
	case failures == 2:
		return time.Minute
	case failures == 3:
		return 5 * time.Minute
	case failures == 4:
		return 15 * time.Minute
	default:
		return time.Hour
	}
}

// Exhausted reports whether the Role has used up either of its budgets in the
// Round and gets no further attempt.
func (f FailedRun) Exhausted() bool {
	return f.InfraAttempts >= MaxInfraFailures || f.AgentAttempts() >= MaxRunAttempts
}

// AgentAttempts is the number of attempts this Role actually spent on the
// work — the ones that say something about the ticket.
func (f FailedRun) AgentAttempts() int { return f.Attempts - f.InfraAttempts }

// wentQuietOnOwnComputer is the condition on agent_runs that a person's own
// computer stopped renewing the Run: they stopped the agent or closed the
// computer (ADR-0232). It says nothing about the work or the cluster, and the
// next Run starts only when they start it, so it needs neither a limit nor a
// pause.
const wentQuietOnOwnComputer = `COALESCE(carrier = '` + CarrierOwnComputer + `' AND failure_reason = '` + string(work.FailureLeaseLost) + `', false)`

// FailedRunsInRound reports the Roles whose Runs in this Round all ended
// `failed`, how many attempts each has had, and how many of those the agent
// had no part in (work.FailureReason.IsInfra), and how long each still waits
// for its next attempt.
//
// `failed` is the sweeper's verdict on a Run that stopped renewing — a dead
// pod, not a considered answer. That is exactly what distinguishes it from
// `stuck`, which says a human is needed and cannot be fixed by retrying (R4).
//
// A Role with any non-failed Outcome in the Round is excluded: it already
// succeeded on a later attempt and there is nothing to retry. A Run whose
// person's own computer went quiet is reported and not counted as an attempt.
func (s *Store) FailedRunsInRound(ctx context.Context, shiftID int64, round int) ([]FailedRun, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT role, bool_or(writes), shadow, count(*) FILTER (WHERE NOT `+wentQuietOnOwnComputer+`),
		       count(*) FILTER (WHERE failure_reason = ANY($3) AND NOT `+wentQuietOnOwnComputer+`),
		       COALESCE((array_agg(failure_reason = ANY($3) AND NOT `+wentQuietOnOwnComputer+` ORDER BY id DESC))[1], false),
		       COALESCE(EXTRACT(EPOCH FROM now() - max(finished_at)), 0)::float8,
		       COALESCE(max(finished_at) < (
		           SELECT max(t.updated_at) FROM shifts s
		           JOIN work_items i ON i.id = s.work_item_id
		           JOIN work_targets t ON t.removed_at IS NULL AND t.state = 'active' AND t.forge = i.target_forge
		               AND lower(t.repository) = lower(i.target_owner || '/' || i.target_repo)
		           WHERE s.id = $1), false),
		       EXISTS (
		           SELECT 1 FROM shifts s
		           JOIN work_items w ON w.id = s.work_item_id
		           JOIN work_targets t ON `+targetOfItem+`
		           WHERE s.id = $1 AND `+targetCutOff+`)
		FROM agent_runs
		WHERE shift_id = $1 AND round = $2 AND NOT EXISTS (
			SELECT 1 FROM agent_runs stuck WHERE stuck.shift_id = $1 AND stuck.round = $2 AND stuck.role = agent_runs.role
				AND stuck.outcome = 'stuck' AND stuck.id >= agent_runs.id AND NOT stuck.shadow
				AND EXISTS (SELECT 1 FROM agent_runs later WHERE later.shift_id = $1 AND later.round = $2 AND later.role = stuck.role AND later.id > stuck.id AND NOT later.shadow))
		GROUP BY role, shadow
		HAVING count(*) FILTER (WHERE outcome = 'failed') > 0
		   AND count(*) FILTER (WHERE outcome IS NOT NULL AND outcome <> 'failed') = 0
		ORDER BY role`, shiftID, round, work.InfraFailureReasons())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FailedRun
	for rows.Next() {
		var f FailedRun
		var lastWasInfra, targetMended, cutOff bool
		var secondsSince float64
		if err := rows.Scan(&f.Role, &f.Writes, &f.Shadow, &f.Attempts, &f.InfraAttempts, &lastWasInfra, &secondsSince, &targetMended, &cutOff); err != nil {
			return nil, err
		}
		if lastWasInfra && !targetMended {
			f.RetryIn = max(0, infraRetryWait(f.InfraAttempts)-time.Duration(secondsSince*float64(time.Second)))
		}
		if cutOff {
			f.RetryIn = max(f.RetryIn, time.Minute)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ReopenRound re-materialises Roles in the round the Shift is ALREADY on,
// without advancing the counter.
//
// This is what a crashed writer needs and what OpenRound cannot give it.
// `shifts.round` doubles as the index into the Team's plan
// (`tp.Rounds[si.Round]`), so opening a fresh Round to retry would silently
// skip the next planned one. Re-opening in place keeps the plan index true,
// keeps rounds contiguous, and leaves the attempt count derivable from the
// agent_runs rows themselves rather than held in a counter that can disagree
// with what happened — the discipline ADR-0012 sets for `reserved`.
//
// RoundComplete keys on the Shift's current round, so a pending Run inserted
// here correctly makes the Round incomplete again.
//
// The returned attempt is the number the busiest Role has now had in this
// Round, counting the row just inserted: the first retry returns 2.
func (s *Store) ReopenRound(ctx context.Context, shiftID int64, round int, roles []Role) (int, error) {
	return s.reopenRound(ctx, shiftID, round, roles, func(context.Context, pgx.Tx, int64) error { return nil })
}

// reopenRound is ReopenRound that calls before in the same transaction, with
// the Work Item, once it holds the Shift and knows the Round can open again.
func (s *Store) reopenRound(ctx context.Context, shiftID int64, round int, roles []Role, before func(ctx context.Context, tx pgx.Tx, workItemID int64) error) (int, error) {
	if len(roles) == 0 {
		return 0, errors.New("reopening a round needs at least one role")
	}
	if _, err := checkRoundRoles(roles); err != nil {
		return 0, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// The round is a compare-and-swap guard, exactly as it is in OpenRound:
	// the outcome fast path and the sweeper may both see the same failed
	// Round, and only one of them may retry it.
	var workItemID int64
	var team string
	if err := tx.QueryRow(ctx,
		`SELECT work_item_id, team FROM shifts WHERE id = $1 AND round = $2 AND closed_at IS NULL
		 AND NOT EXISTS(SELECT 1 FROM operator_executions e WHERE e.shift_id=shifts.id) FOR UPDATE`,
		shiftID, round).Scan(&workItemID, &team); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, fmt.Errorf("shift %d is not open at round %d", shiftID, round)
		}
		return 0, err
	}

	// A live Run in this Round means someone already retried, or one never
	// finished. Either way this is not ours to reopen.
	var live int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM agent_runs WHERE shift_id = $1 AND round = $2 AND state <> 'finished'`,
		shiftID, round).Scan(&live); err != nil {
		return 0, err
	}
	if live > 0 {
		return 0, fmt.Errorf("shift %d round %d still has %d live Run(s)", shiftID, round, live)
	}
	if err := before(ctx, tx, workItemID); err != nil {
		return 0, err
	}

	asked, err := readRunRequest(ctx, tx, workItemID)
	if err != nil {
		return 0, err
	}
	attempt := 0
	for _, r := range roles {
		var prior int
		if err := tx.QueryRow(ctx,
			`SELECT count(*) FROM agent_runs WHERE shift_id = $1 AND round = $2 AND role = $3 AND shadow = $4`,
			shiftID, round, r.Name, r.Shadow).Scan(&prior); err != nil {
			return 0, err
		}
		if prior+1 > attempt {
			attempt = prior + 1
		}
		if err := insertPendingRun(ctx, tx, workItemID, shiftID, team, round, r, asked); err != nil {
			return 0, err
		}
	}
	if err := audit(ctx, tx, "team:"+team, "round.reopened", &workItemID,
		map[string]any{"shift": shiftID, "round": round, "roles": roleNames(roles), "attempt": attempt}); err != nil {
		return 0, err
	}
	return attempt, tx.Commit(ctx)
}

// ClaimedRun is what a worker pod receives when it picks up its slot.
type ClaimedRun struct {
	Item       work.WorkItem
	RunToken   string
	Deadline   time.Time
	ShiftID    int64
	Role       string
	Round      int
	Writes     bool
	Branch     string
	Authorized float64 // what the minted LLM credential must be capped at
	// PreAuthor is true for a reading Run when no writing Run precedes its
	// Round in the Shift, so the branch under review may not exist yet.
	PreAuthor bool
	// Model is the model resolved for the Run when its Round opened
	// (ADR-0103); empty when it stores none.
	Model string
	// Choice is what a person chose for the Run's Role (ADR-0216, ADR-0218).
	Choice work.RoleChoice
}

// ClaimRole takes the first pending Run for a team and role.
//
// Runs of the highest-priority Work Item go first, the oldest first among
// equals. The predicate is deliberately trivial — pending runs for (team,
// role) — because PendingRuns below must mirror it exactly and that
// mirror is what KEDA scales on. A divergence there stalls work invisibly and
// forever, which is why neither query is allowed to grow a clause the other
// lacks.
//
// Budget is authorized in the same transaction (ADR-0012). Locking the Shift
// row serialises concurrent claims, so five readers starting at once cannot
// each see the full pool.
func (s *Store) ClaimRole(ctx context.Context, team, role string, ttl time.Duration, cap float64) (*ClaimedRun, error) {
	return s.ClaimRoleWithin(ctx, team, role, ttl, cap, 0)
}

// ClaimRoleWithin is ClaimRole bounded by the team's concurrency cap. With
// maxRunning > 0 it returns ErrNoWork while the team already has maxRunning
// running Runs, exactly as if the queue were empty; 0 means unlimited.
func (s *Store) ClaimRoleWithin(ctx context.Context, team, role string, ttl time.Duration, cap float64, maxRunning int) (*ClaimedRun, error) {
	return s.ClaimRoleFor(ctx, team, role, "", ttl, cap, maxRunning)
}

// ClaimRoleFor is ClaimRoleWithin for a worker that names its Harness key:
// it takes only a pending Run that stores that key or none (ADR-0099). An
// empty key claims as ClaimRoleWithin does.
//
// A Shift whose pool cannot fund its Run is passed over for the next one:
// its pool may only be held until earlier Runs settle (ADR-0048), and a
// funded Shift behind it must not wait for that. ErrBudgetExhausted means no
// pending Run could be funded. A writing Run whose branch another Run is
// writing is passed over too, until that Run ends.
func (s *Store) ClaimRoleFor(ctx context.Context, team, role, harness string, ttl time.Duration, cap float64, maxRunning int) (*ClaimedRun, error) {
	passedOver, unfunded := []int64{}, false
	for {
		claimed, shiftID, err := s.claimFirstRunOutside(ctx, passedOver, team, role, harness, ttl, cap, maxRunning)
		switch {
		case errors.Is(err, ErrBudgetExhausted):
			passedOver, unfunded = append(passedOver, shiftID), true
		case errors.Is(err, ErrBranchHeld):
			passedOver = append(passedOver, shiftID)
		case errors.Is(err, ErrNoWork) && unfunded:
			return nil, ErrBudgetExhausted
		default:
			return claimed, err
		}
	}
}

// firstPriority orders pending Runs by their Work Item's priority, so an
// urgent Work Item passes the ones that were waiting before it.
const firstPriority = `(SELECT w.priority FROM work_items w WHERE w.id = agent_runs.work_item_id) DESC`

// claimFirstRunOutside claims the first pending Run, by its Work Item's
// priority and then the oldest, of any Shift not in passedOver, in a
// transaction of its own. A claim that held one Shift's row
// lock while it waited for the next could deadlock with another claim. It
// returns the Shift of the Run it tried.
func (s *Store) claimFirstRunOutside(ctx context.Context, passedOver []int64, team, role, harness string, ttl time.Duration, cap float64, maxRunning int) (*ClaimedRun, int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if full, err := teamAtCapacity(ctx, tx, team, maxRunning); err != nil {
		return nil, 0, err
	} else if full {
		return nil, 0, ErrNoWork
	}

	var p pendingRun
	err = tx.QueryRow(ctx, `
		SELECT id, shift_id, work_item_id, run_token, round, writes, COALESCE(model_selected, '') FROM agent_runs
		WHERE team = $1 AND role = $2 AND state = 'pending' AND `+harnessPredicate+` AND `+teamSourcePredicate(ctx)+`
		  AND NOT (shift_id = ANY($4))
		ORDER BY `+firstPriority+`, id
		FOR UPDATE SKIP LOCKED
		LIMIT 1`, team, role, harness, passedOver).Scan(&p.runID, &p.shiftID, &p.workItemID, &p.token, &p.round, &p.writes, &p.model)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, ErrNoWork
	}
	if err != nil {
		return nil, 0, err
	}
	p.team, p.role = team, role
	p.spendCap, p.now = s.TeamSpendCap(team), s.spendNow()
	if pool, ok := poolClaimFrom(ctx); ok {
		p.spendCap, p.teamID = pool.SpendCap, pool.TeamID
	}
	claimed, err := startPendingRun(ctx, tx, p, ttl, cap, "team:"+team, nil)
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, p.shiftID, s.refuseOverCap(ctx, "team:"+team, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return claimed, p.shiftID, nil
}

// pendingRun is a pending Run a claim locked.
type pendingRun struct {
	runID, shiftID, workItemID int64
	team, role, token, model   string
	round                      int
	writes                     bool
	spendCap                   spendcap.Cap
	now                        time.Time
	// teamID counts a runtime Team's spend by its id, so a rename or an
	// alias never starts a fresh cap (ADR-0198).
	teamID string
}

// startPendingRun moves a locked pending Run to running inside tx: it
// authorizes its budget, takes the Lease for a writer, activates the Work
// Item and audits the claim as actor with the extra detail.
func startPendingRun(ctx context.Context, tx pgx.Tx, p pendingRun, ttl time.Duration, cap float64, actor string, detail map[string]any) (*ClaimedRun, error) {
	runID, shiftID, workItemID, token, round, writes, model, team, role := p.runID, p.shiftID, p.workItemID, p.token, p.round, p.writes, p.model, p.team, p.role
	var preAuthor bool
	if !writes {
		if err := tx.QueryRow(ctx,
			`SELECT NOT EXISTS(SELECT 1 FROM agent_runs WHERE shift_id = $1 AND round < $2 AND writes)`,
			shiftID, round).Scan(&preAuthor); err != nil {
			return nil, err
		}
	}

	choice, err := runChoice(ctx, tx, token)
	if err != nil {
		return nil, err
	}
	cap = choice.CapUSD(cap)

	// Lock the Shift so the pool arithmetic below cannot race a sibling claim.
	var budget, spent, branch = 0.0, 0.0, ""
	if err := tx.QueryRow(ctx,
		`SELECT budget, spent, branch FROM shifts WHERE id = $1 AND closed_at IS NULL FOR UPDATE`,
		shiftID).Scan(&budget, &spent, &branch); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("shift %d closed while claiming", shiftID)
		}
		return nil, err
	}
	if writes {
		if err := refuseHeldBranch(ctx, tx, workItemID, branch); err != nil {
			return nil, err
		}
	}
	var reserved float64
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(SUM(reserved), 0) FROM run_budget_holds WHERE shift_id = $1`,
		shiftID).Scan(&reserved); err != nil {
		return nil, err
	}

	authorized := budget - spent - reserved
	if budget <= 0 {
		authorized = cap
	}
	if cap > 0 && cap < authorized {
		authorized = cap
	}
	if budget > 0 && authorized < minViableAuthorization {
		return nil, ErrBudgetExhausted
	}
	if err := checkTeamSpendCap(ctx, tx, p, authorized); err != nil {
		return nil, err
	}

	deadline := time.Now().Add(ttl)
	// expires_at is the Run's own liveness deadline. It is not the Lease's:
	// readers hold no Lease, so lease expiry could never detect a dead reader.
	if _, err := tx.Exec(ctx, `
		UPDATE agent_runs r SET state = 'running', started_at = now(), authorized = $2, expires_at = $3,
			chosen_agent = (SELECT `+runChoiceSQL+`->'agent' FROM work_items w WHERE w.id = r.work_item_id)
		WHERE r.id = $1`, runID, authorized, deadline); err != nil {
		return nil, err
	}

	// Only a writer takes the Lease — that is what lets readers run beside one
	// another. The unique key on leases makes a second writer impossible even
	// if a caller opened a malformed Round.
	if writes {
		if _, err := tx.Exec(ctx,
			`INSERT INTO leases (work_item_id, shift_id, team, run_token, expires_at) VALUES ($1, $2, $3, $4, $5)`,
			workItemID, shiftID, team, token, deadline); err != nil {
			return nil, err
		}
	}

	// The target columns ride along exactly as in the legacy Claim: losing
	// them here would silently fall the worker back to its env repo, undoing
	// the Work Item's resolved Target (ADR-0014).
	var it work.WorkItem
	var tg work.Target
	if err := tx.QueryRow(ctx, `
		UPDATE work_items SET state = 'active', attempts = attempts + 1, updated_at = now()
		WHERE id = $1 AND NOT operator_owned
		RETURNING provider, external_id, revision, team, origin, priority, title, description, url,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule, route_hint,
			COALESCE(source_work_item_id::text, ''), source_branch, source_pr, kind,
			(SELECT reads_own_work FROM shifts WHERE id = $2)`,
		workItemID, shiftID).Scan(&it.Provider, &it.ExternalID, &it.Revision, &it.Team, &it.Origin,
		&it.Priority, &it.Title, &it.Description, &it.URL,
		&it.ExternalScope, &tg.Forge, &tg.Owner, &tg.Repo, &tg.BaseBranch, &it.RouteRule, &it.RouteHint,
		&it.SourceWorkItemID, &it.SourceBranch, &it.SourcePR, &it.Kind, &it.OwnWork); err != nil {
		return nil, err
	}
	it.ID = fmt.Sprint(workItemID)
	it.State = work.StateActive
	if tg.Resolved() {
		it.Target = &tg
	}
	// The branch under review of a pull request a person or a bot opened
	// exists before any Run (ADR-0109, ADR-0227); its reader never runs
	// before the author.
	if it.Origin == work.OriginPullRequest || it.OwnWork {
		preAuthor = false
	}

	claimDetail := map[string]any{
		"shift": shiftID, "role": role, "round": round,
		"writes": writes, "authorized": authorized,
	}
	for k, v := range detail {
		claimDetail[k] = v
	}
	if err := audit(ctx, tx, actor, "run.claimed", &workItemID, claimDetail); err != nil {
		return nil, err
	}
	return &ClaimedRun{
		Item: it, RunToken: token, Deadline: deadline, ShiftID: shiftID,
		Role: role, Round: round, Writes: writes, Branch: branch, Authorized: authorized,
		PreAuthor: preAuthor, Model: model, Choice: choice,
	}, nil
}

// refuseHeldBranch returns ErrBranchHeld while a Run of another Work Item with
// the same Work Target holds the Lease on branch. The advisory lock serialises
// claims on one branch, so two of them cannot both find it free.
func refuseHeldBranch(ctx context.Context, tx pgx.Tx, workItemID int64, branch string) error {
	if branch == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(hashtextextended(
			'ploeg.branch:' || target_forge || ':' || target_owner || '/' || target_repo || ':' || $2, 0))
		FROM work_items WHERE id = $1`, workItemID, branch); err != nil {
		return err
	}
	var held bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM leases l
			JOIN shifts sh ON sh.id = l.shift_id AND sh.branch = $2
			JOIN work_items other ON other.id = l.work_item_id AND other.id <> $1
			JOIN work_items mine ON mine.id = $1 AND mine.target_owner <> ''
				AND (mine.target_forge, mine.target_owner, mine.target_repo) = (other.target_forge, other.target_owner, other.target_repo))`,
		workItemID, branch).Scan(&held); err != nil {
		return err
	}
	if held {
		return ErrBranchHeld
	}
	return nil
}

// ErrLeaseLost reports that a Run no longer holds a live Lease: it was
// withdrawn, expired or settled while ploegd was working on its behalf.
var ErrLeaseLost = errors.New("run no longer holds a live lease")

// RecordForgeToken stores the per-run push credential's id on the Run's Lease,
// so the sweeper knows what to revoke when that Lease lapses (ADR-0013 tier
// 2). It returns ErrLeaseLost, and records nothing, unless the Run is still
// running and its Lease has not expired.
func (s *Store) RecordForgeToken(ctx context.Context, runToken, tokenID string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE leases SET forge_token_id = $2
		WHERE run_token = $1 AND expires_at > now()
		  AND EXISTS (SELECT 1 FROM agent_runs r WHERE r.run_token = $1 AND r.state = 'running')`,
		runToken, tokenID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// ActionSharedForgeToken is audited for a writing Run that pushes with the
// forge token its worker pod shares, because ploegd minted it none.
const ActionSharedForgeToken = "run.shared_forge_token"

// RecordSharedForgeToken audits run.shared_forge_token for a running writing
// Run.
func (s *Store) RecordSharedForgeToken(ctx context.Context, runToken string) error {
	var runID, workItemID int64
	var team, role string
	err := s.pool.QueryRow(ctx, `
		SELECT id, work_item_id, team, role FROM agent_runs WHERE run_token = $1 AND state = 'running' AND writes`,
		runToken).Scan(&runID, &workItemID, &team, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseLost
	}
	if err != nil {
		return err
	}
	return s.recordAudit(ctx, "team:"+team, ActionSharedForgeToken, workItemID, map[string]any{"run": runID, "role": role})
}

// RecordReaderForgeToken stores the read credential minted for a running
// reading Run (ADR-0192), so the Run's settlement, its expiry and the forge
// sweep can revoke it. A reader holds no Lease, so it lives on the Run.
func (s *Store) RecordReaderForgeToken(ctx context.Context, runToken, tokenID string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE agent_runs SET forge_token_id = $2
		WHERE run_token = $1 AND state = 'running' AND NOT writes`, runToken, tokenID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// RunningForgeTokens names the forge credentials running Runs hold whose id
// starts with prefix.
func (s *Store) RunningForgeTokens(ctx context.Context, prefix string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT forge_token_id FROM agent_runs WHERE state = 'running' AND starts_with(forge_token_id, $1)
		UNION SELECT forge_token_id FROM leases WHERE starts_with(forge_token_id, $1)
		ORDER BY 1`, prefix)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SwapReaderForgeToken replaces a running reading Run's read credential and
// returns the one it replaced, for the caller to revoke.
func (s *Store) SwapReaderForgeToken(ctx context.Context, runToken, tokenID string) (string, error) {
	var previous string
	err := s.pool.QueryRow(ctx, `
		WITH old AS (
			SELECT id, forge_token_id FROM agent_runs
			WHERE run_token = $1 AND state = 'running' AND NOT writes
			FOR UPDATE
		)
		UPDATE agent_runs r SET forge_token_id = $2 FROM old
		WHERE r.id = old.id
		RETURNING old.forge_token_id`, runToken, tokenID).Scan(&previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrLeaseLost
	}
	return previous, err
}

// EndedRuns returns which of runs, each a run token's first 12 characters,
// this database holds with nothing left running: the Runs whose credentials
// the gateway and forge sweeps revoke. A Run that still runs or holds a Lease
// is left out, also before its credential is recorded, because a claim
// records its Run before it mints (ADR-0192). So is a Run this database never
// held: another installation can share the gateway or the forge user, and
// revoking its credentials would stop its work.
func (s *Store) EndedRuns(ctx context.Context, runs []string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT left(run_token, 12) FROM agent_runs r
		WHERE left(run_token, 12) = ANY($1) AND finished_at IS NOT NULL AND state <> 'running'
		  AND NOT EXISTS (SELECT 1 FROM leases l WHERE l.run_token = r.run_token)`, runs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// PendingRuns is the KEDA scaler query.
//
// It MUST stay identical in predicate to ClaimRole above. Overshoot is
// harmless — a pod that finds nothing exits 0 — but undershoot stalls items
// with no error anywhere, which is the worst failure this system can have.
// TestClaimRoleAgreesWithPendingRuns exists to keep these two honest.
func (s *Store) PendingRuns(ctx context.Context, team, role string) (int, error) {
	return s.PendingRunsFor(ctx, team, role, "")
}

// PendingRunsFor is PendingRuns for the workload of one Harness key, with the
// Harness clause ClaimRoleFor uses.
func (s *Store) PendingRunsFor(ctx context.Context, team, role, harness string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM agent_runs WHERE team = $1 AND role = $2 AND state = 'pending' AND `+harnessPredicate,
		team, role, harness).Scan(&n)
	return n, err
}

// harnessPredicate also leaves out every Run a client carries (ADR-0112): a
// worker never claims one, whatever Harness it names.
const harnessPredicate = `($3 = '' OR harness_requested IS NULL OR harness_requested = $3) AND carrier IS NULL`

// ExpiredRun is a Run the sweeper reclaimed.
type ExpiredRun struct {
	// WorkItemID is zero for a chat Run, which has no Work Item (ADR-0128).
	WorkItemID int64
	ShiftID    int64
	Team, Role string
	RunToken   string
	Writes     bool
	// ForgeTokenID is the per-run forge credential minted for the Run: a
	// writer's push credential (ADR-0013 tier 2) or a reader's read
	// credential (ADR-0192). The sweeper revokes it: a partitioned pod whose
	// Run lapsed must lose the ability to push or read, not merely the right.
	ForgeTokenID string
}

// ExpireRuns reclaims live Runs past their own deadline.
//
// ExpireLeases cannot do this job any more. A reader holds no Lease
// (ADR-0010), so a reader whose pod is OOM-killed would otherwise sit
// 'running' forever — holding a budget authorization nothing ever releases,
// and leaving its Round unable to complete. Liveness is per-Run because a Run
// is what dies.
//
// Nothing here depends on the dying pod doing anything (R2). Releasing the
// budget hold needs no statement at all: `reserved` is summed over running
// Runs, and these are no longer running.
func (s *Store) ExpireRuns(ctx context.Context) ([]ExpiredRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	rows, err := tx.Query(ctx, `
		UPDATE agent_runs
		SET state = 'finished', finished_at = now(), outcome = 'failed',
		    summary = 'run deadline expired', failure_reason = 'lease_lost'
		WHERE state = 'running' AND expires_at IS NOT NULL AND expires_at < now()
		AND NOT EXISTS(SELECT 1 FROM operator_executions e WHERE e.run_id=agent_runs.id)
		RETURNING work_item_id, COALESCE(shift_id, 0), team, role, run_token, writes, forge_token_id`)
	if err != nil {
		return nil, err
	}
	var out []ExpiredRun
	for rows.Next() {
		var e ExpiredRun
		var workItemID *int64
		if err := rows.Scan(&workItemID, &e.ShiftID, &e.Team, &e.Role, &e.RunToken, &e.Writes, &e.ForgeTokenID); err != nil {
			return nil, err
		}
		if workItemID != nil {
			e.WorkItemID = *workItemID
		}
		out = append(out, e)
	}
	if rows.Err() != nil {
		return nil, rows.Err()
	}

	for i := range out {
		e := &out[i]
		// A writer also drops its Lease. The credential minted with it is
		// returned so the caller can revoke it at the forge (ADR-0013 tier 2)
		// — a zombie writer must LOSE the ability to push, not merely the
		// right to.
		var leaseTokenID string
		if err := tx.QueryRow(ctx,
			`DELETE FROM leases WHERE run_token = $1 RETURNING forge_token_id`, e.RunToken).
			Scan(&leaseTokenID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if leaseTokenID != "" {
			e.ForgeTokenID = leaseTokenID
		}
		var workItemID *int64
		if e.WorkItemID != 0 {
			workItemID = &e.WorkItemID
		}
		if err := audit(ctx, tx, "ploegd:sweeper", "run.expired", workItemID, map[string]any{
			"team": e.Team, "role": e.Role, "shift": e.ShiftID, "writes": e.Writes,
		}); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit(ctx)
}

// RoundComplete reports whether every Run in a Shift's current Round has
// finished — the signal to open the next Round or close the Shift. Derived,
// so it cannot disagree with the runs themselves.
func (s *Store) RoundComplete(ctx context.Context, shiftID int64) (bool, error) {
	var live int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM agent_runs
		WHERE shift_id = $1 AND round = (SELECT round FROM shifts WHERE id = $1)
		  AND state <> 'finished'`, shiftID).Scan(&live)
	return live == 0, err
}

// ShiftInfo identifies a live Shift for the orchestration engine.
type ShiftInfo struct {
	ID         int64
	WorkItemID int64
	Team       string
	Round      int
	Branch     string
	// Origin is the Work Item's origin. A Shift on a Work Item of
	// OriginPullRequest runs only reading Roles (ADR-0109).
	Origin work.Origin
	// Kind is the Work Item's kind. A prepare_repository Shift runs no fix
	// round (ADR-0194).
	Kind work.Kind
	// OwnWork marks a Shift that reads the pull request of a person who does
	// the Work Item themselves: it runs only reading Roles (ADR-0227).
	OwnWork bool
	// Silent marks a Shift whose findings stay in Ploeg (ADR-0237).
	Silent bool
}

// ReadsOnly reports whether the Shift reads a pull request somebody else
// writes, so nothing in it changes the branch.
func (si ShiftInfo) ReadsOnly() bool { return si.OwnWork || si.Origin == work.OriginPullRequest }

// LiveShifts enumerates every open Shift — the sweeper's worklist. Without
// this, RoundComplete wants a shiftID nobody has, and a crash between an
// outcome report and its evaluation would strand the Shift forever (R2).
func (s *Store) LiveShifts(ctx context.Context) ([]ShiftInfo, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s.id, s.work_item_id, s.team, s.round, s.branch, w.origin, w.kind, s.reads_own_work, w.silent FROM shifts s
		JOIN work_items w ON w.id = s.work_item_id
		WHERE s.closed_at IS NULL AND NOT EXISTS(SELECT 1 FROM operator_executions e WHERE e.shift_id=s.id) ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShiftInfo
	for rows.Next() {
		var si ShiftInfo
		if err := rows.Scan(&si.ID, &si.WorkItemID, &si.Team, &si.Round, &si.Branch, &si.Origin, &si.Kind, &si.OwnWork, &si.Silent); err != nil {
			return nil, err
		}
		out = append(out, si)
	}
	return out, rows.Err()
}

// targetOfItem matches the runtime Work Target t a Work Item w works in.
const targetOfItem = `t.removed_at IS NULL AND t.forge = w.target_forge
	AND lower(t.repository) = lower(w.target_owner || '/' || w.target_repo)`

// targetCutOff is the condition on t that its connection no longer works, so
// a Run on it fails before it starts.
const targetCutOff = `t.state = '` + WorkTargetInvalid + `' AND t.invalid_reason = '` + WorkTargetConnectionUnusable + `'`

// HoldForConnections keeps the queued Work Items whose repository's
// connection no longer works away from every claim, and lets the ones go
// whose connection works again. A held item spends no attempt, so an outage of
// any length leaves it queued.
func (s *Store) HoldForConnections(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `
		UPDATE work_items w SET next_eligible_at = NULL
		WHERE w.state = 'queued' AND NOT w.operator_owned AND w.next_eligible_at > now()
		  AND EXISTS (SELECT 1 FROM work_targets t WHERE `+targetOfItem+`
		      AND t.state = $1 AND t.updated_at > w.updated_at)`, WorkTargetActive); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE work_items w SET next_eligible_at = now() + INTERVAL '5 minutes'
		WHERE w.state = 'queued' AND NOT w.operator_owned
		  AND (w.next_eligible_at IS NULL OR w.next_eligible_at < now() + INTERVAL '2 minutes')
		  AND NOT EXISTS (SELECT 1 FROM shifts sh WHERE sh.work_item_id = w.id AND sh.closed_at IS NULL)
		  AND EXISTS (SELECT 1 FROM work_targets t WHERE `+targetOfItem+` AND `+targetCutOff+`)`)
	return err
}

// QueuedWithoutShift lists queued Work Items that have no live Shift — the
// sweeper's repair worklist for the window between IngestAssigned committing
// and EnsureShift running. An item in backoff after an infrastructure failure
// is listed once that ends.
//
// Asked of the database rather than by iterating configured teams, because
// under uniform dispatch every team is in scope, including one whose plan was
// removed or which never had one.
func (s *Store) QueuedWithoutShift(ctx context.Context) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id FROM work_items w
		WHERE w.state = 'queued' AND NOT w.operator_owned
		  AND (w.next_eligible_at IS NULL OR w.next_eligible_at <= now())
		  AND NOT EXISTS (
		      SELECT 1 FROM shifts sh
		      WHERE sh.work_item_id = w.id AND sh.closed_at IS NULL)
		ORDER BY w.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ShiftInfoByID reads one Shift's identity, live or closed, for a caller that
// has only the id — the settlement sweep, refreshing a report after a Run's
// account finally reconciles.
func (s *Store) ShiftInfoByID(ctx context.Context, shiftID int64) (ShiftInfo, error) {
	var si ShiftInfo
	err := s.pool.QueryRow(ctx, `
		SELECT id, work_item_id, team, round, branch, reads_own_work FROM shifts WHERE id = $1`, shiftID).
		Scan(&si.ID, &si.WorkItemID, &si.Team, &si.Round, &si.Branch, &si.OwnWork)
	return si, err
}

const liveShiftForItemQuery = `
		SELECT s.id, s.work_item_id, s.team, s.round, s.branch, w.origin, w.kind, s.reads_own_work, w.silent FROM shifts s
		JOIN work_items w ON w.id = s.work_item_id
		WHERE s.work_item_id = $1 AND s.closed_at IS NULL AND NOT EXISTS(SELECT 1 FROM operator_executions e WHERE e.shift_id=s.id)`

// LiveShiftForItem returns the live Shift on a Work Item, or nil. This is
// what makes EnsureShift idempotent: the read answers "already open", and the
// unique partial index settles the race two openers can still run into.
func (s *Store) LiveShiftForItem(ctx context.Context, workItemID int64) (*ShiftInfo, error) {
	var si ShiftInfo
	err := s.pool.QueryRow(ctx, liveShiftForItemQuery, workItemID).
		Scan(&si.ID, &si.WorkItemID, &si.Team, &si.Round, &si.Branch, &si.Origin, &si.Kind, &si.OwnWork, &si.Silent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &si, nil
}

// CloseShift ends a Shift: why is recorded, so "why did this item stop" is a
// query rather than a reconstruction, and the live-Shift slot is released for
// a later re-mandate (shift-orchestration spec).
//
// Leftover pending Runs are cancelled — finished with no outcome, because they
// never ran — so the claim predicate (and with it the KEDA scale signal) drops
// to zero instead of spawning pods for a Shift that no longer wants them.
// Running Runs are left to finish or expire on their own; settlement against a
// closed Shift stays valid.
//
// Idempotent: closing an already-closed Shift is a no-op, because the outcome
// fast-path and the sweeper may both conclude a Shift is done (R2).
//
// Reports whether THIS call won the close. CloseShift leaves the Work Item
// alone; the shift engine closes through CloseShiftAndSettle, so its item is
// never left behind a closed Shift.
func (s *Store) CloseShift(ctx context.Context, shiftID int64, reason string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	closed, _, err := closeShiftTx(ctx, tx, shiftID, nil, reason)
	if err != nil || !closed {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// CloseShiftAndSettle closes a Shift as CloseShift does and moves its Work
// Item as SettleItem does, in one transaction: after a crash there is either
// a live Shift the sweep evaluates again, or a closed Shift whose item is
// settled.
//
// round is the Round the caller judged the Shift at. Only the call that wins
// the close settles. Replaying against a Shift that is already closed — by the
// other evaluator, a withdrawal or an operator — or that opened another Round
// since changes nothing and reports closed false with the item's current state.
func (s *Store) CloseShiftAndSettle(ctx context.Context, shiftID int64, round int, closeReason string, next work.State, settleReason string) (bool, work.State, error) {
	return s.closeShiftThen(ctx, shiftID, round, closeReason, func(tx pgx.Tx, workItemID int64) (work.State, error) {
		return settleItemTx(ctx, tx, workItemID, next, settleReason)
	})
}

// CloseShiftAfterInfraFailure is CloseShiftAndSettle for a Shift whose only
// Run failed without saying anything about the work. The Work Item is queued
// again under the infrastructure budget (ADR-0021): the attempt is refunded and
// a backoff holds back its next Shift, until MaxInfraFailures makes it stale.
func (s *Store) CloseShiftAfterInfraFailure(ctx context.Context, shiftID int64, round int, closeReason, settleReason string) (bool, work.State, error) {
	return s.closeShiftThen(ctx, shiftID, round, closeReason, func(tx pgx.Tx, workItemID int64) (work.State, error) {
		return settleItemAfterInfraFailureTx(ctx, tx, workItemID, settleReason)
	})
}

func (s *Store) closeShiftThen(ctx context.Context, shiftID int64, round int, closeReason string, settle func(tx pgx.Tx, workItemID int64) (work.State, error)) (bool, work.State, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	closed, workItemID, err := closeShiftTx(ctx, tx, shiftID, &round, closeReason)
	if err != nil {
		return false, "", err
	}
	if !closed {
		var current string
		if err := tx.QueryRow(ctx,
			`SELECT state FROM work_items WHERE id = $1`, workItemID).Scan(&current); err != nil {
			return false, "", err
		}
		return false, work.State(current), nil
	}
	settled, err := settle(tx, workItemID)
	if err != nil {
		return false, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, "", err
	}
	return true, settled, nil
}

func closeShiftTx(ctx context.Context, tx pgx.Tx, shiftID int64, onlyAtRound *int, reason string) (bool, int64, error) {
	var workItemID int64
	var team string
	err := tx.QueryRow(ctx, `
		UPDATE shifts SET closed_at = now(), close_reason = $2
		WHERE id = $1 AND closed_at IS NULL AND ($3::int IS NULL OR round = $3)
		  AND NOT EXISTS(SELECT 1 FROM operator_executions e WHERE e.shift_id=shifts.id)
		RETURNING work_item_id, team`, shiftID, reason, onlyAtRound).Scan(&workItemID, &team)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.QueryRow(ctx,
			`SELECT work_item_id FROM shifts WHERE id = $1`, shiftID).Scan(&workItemID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false, 0, fmt.Errorf("shift %d does not exist", shiftID)
			}
			return false, 0, err
		}
		return false, workItemID, nil
	}
	if err != nil {
		return false, 0, err
	}

	tag, err := tx.Exec(ctx, `
		UPDATE agent_runs SET state = 'finished', finished_at = now(),
			summary = 'cancelled: shift closed (' || $2 || ')'
		WHERE shift_id = $1 AND state = 'pending'`, shiftID, reason)
	if err != nil {
		return false, 0, err
	}
	if err := audit(ctx, tx, "team:"+team, "shift.closed", &workItemID, map[string]any{
		"shift": shiftID, "reason": reason, "cancelled_pending": tag.RowsAffected(),
	}); err != nil {
		return false, 0, err
	}
	return true, workItemID, nil
}

// RunReport is one finished Run's contribution to the blackboard: who said
// what, in which Round. Serves both consumers ADR-0011 names — the PR comment
// and the next Round's prompt.
type RunReport struct {
	RunID int64
	Role  string
	// Harness and Profile are the keys the Run's worker claimed with, empty
	// when it named none.
	Harness, Profile string

	Round  int
	Writes bool
	// Shadow is a reading Run whose verdict and findings are recorded and
	// never act (ADR-0096). Every rule that reads a report for what to do
	// next skips it.
	Shadow  bool
	Outcome string // empty for a cancelled Run that never ran
	// HandsOver is a stuck Run whose Role a person gave another agent to go
	// on with, and HandedOver one whose Role that agent went on with in the
	// same Round (ADR-0222). The next agent's report says how the Round went.
	HandsOver, HandedOver bool

	Summary     string
	StuckReason string
	// Problem and Solution are a writing Run's account of its change, in its
	// own words (ADR-0042): what was wrong and what is different now.
	Problem  string
	Solution string
	Findings string
	Links    []string
	// Verdict is a reading Run's approve/request_changes (ADR-0017). Stored
	// blank for writers by ReportOutcome, so a writer cannot grade its own
	// work even if its adapter sends one.
	Verdict string
	// Verification is the worker's structured record of a writing Run's
	// checks; nil when the Run reported none, as a Run from an older worker
	// did.
	Verification *harness.Verification
	// FailureReason is why a failed Run failed (work.FailureReason); empty
	// when the Run did not fail or recorded no reason.
	FailureReason string
	// EvidenceVersion is CurrentEvidenceVersion for a Run ploegd stored after
	// it began keeping only the worker's verification record, and 0 for an
	// older Run whose prose is unverified history.
	EvidenceVersion int
	// Delivery is the worker's delivery record as ReportOutcome admitted it
	// (ADR-0059); nil for a Run from an older worker or stored before
	// ploegd kept it.
	Delivery *harness.Delivery
	// FindingItems and FindingAnswers are the Run's findings by id and its
	// answers to findings (ADR-0121), as stored; nil when it reported none.
	FindingItems   []harness.ReviewFinding
	FindingAnswers []harness.FindingAnswer
	// CommentAnswers are a writing Run's answers to the comments people left
	// on the pull request, by the forge's id of the comment (ADR-0219).
	CommentAnswers []harness.CommentAnswer
	// DoneWhen is a writing Run's proof per thing the Work Item asked
	// (ADR-0234).
	DoneWhen []harness.DoneWhen
}

// CurrentEvidenceVersion is the evidence_version ReportOutcome stores: the
// Run's verification is its structured record or nothing.
const CurrentEvidenceVersion = 1

// RoundReports returns every finished Run's report for a Shift, in Round then
// claim order. Callers filter by Round: prompt injection wants rounds before
// the one being claimed, publication wants the round that just completed.
func (s *Store) RoundReports(ctx context.Context, shiftID int64) ([]RunReport, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+runReportColumns+`
		FROM agent_runs
		WHERE shift_id = $1 AND state = 'finished'
		ORDER BY round, id`, shiftID)
	if err != nil {
		return nil, err
	}
	return collectRunReports(rows)
}

// Name is what the Run is called, as on the forge account made for it.
func (r RunReport) Name() string {
	return runname.Run{ID: r.RunID, Role: r.Role, Harness: r.Harness, Profile: r.Profile}.String()
}

const runReportColumns = `id, role, COALESCE(harness, ''), COALESCE(harness_profile, ''), round, writes, shadow, COALESCE(outcome, ''), summary, findings, links, verdict, verification,
		       COALESCE(failure_reason, ''), COALESCE(evidence_version, 0), delivery, finding_items, finding_answers,
		       COALESCE(stuck_reason, ''), problem, solution, comment_answers, done_when, ` + handsOver + `, ` + handedOver

// A stuck Run with a later Run of its Role in the same Round was handed over:
// nothing else opens a Round again for a Role that reported.
const (
	handedOver = `COALESCE(outcome = 'stuck', false) AND NOT shadow AND EXISTS (SELECT 1 FROM agent_runs later WHERE later.shift_id = agent_runs.shift_id
		AND later.round = agent_runs.round AND later.role = agent_runs.role AND later.id > agent_runs.id AND NOT later.shadow)`
	handsOver = `COALESCE(outcome = 'stuck', false) AND NOT shadow AND (harness_recorded_at IS NOT NULL OR usage IS NOT NULL)
		AND COALESCE((SELECT w.role_choices->agent_runs.role ? 'whenStuck' FROM work_items w WHERE w.id = agent_runs.work_item_id), false)
		AND NOT (` + handedOver + `)`
)

func collectRunReports(rows pgx.Rows) ([]RunReport, error) {
	defer rows.Close()
	var out []RunReport
	for rows.Next() {
		var r RunReport
		var verification, delivery, items, answers, commentAnswers, doneWhen []byte
		if err := rows.Scan(&r.RunID, &r.Role, &r.Harness, &r.Profile, &r.Round, &r.Writes, &r.Shadow, &r.Outcome, &r.Summary, &r.Findings, &r.Links, &r.Verdict, &verification,
			&r.FailureReason, &r.EvidenceVersion, &delivery, &items, &answers, &r.StuckReason, &r.Problem, &r.Solution, &commentAnswers, &doneWhen,
			&r.HandsOver, &r.HandedOver); err != nil {
			return nil, err
		}
		if items != nil {
			if err := json.Unmarshal(items, &r.FindingItems); err != nil {
				return nil, fmt.Errorf("decode run finding items: %w", err)
			}
		}
		if answers != nil {
			if err := json.Unmarshal(answers, &r.FindingAnswers); err != nil {
				return nil, fmt.Errorf("decode run finding answers: %w", err)
			}
		}
		if commentAnswers != nil {
			if err := json.Unmarshal(commentAnswers, &r.CommentAnswers); err != nil {
				return nil, fmt.Errorf("decode run comment answers: %w", err)
			}
		}
		if doneWhen != nil {
			if err := json.Unmarshal(doneWhen, &r.DoneWhen); err != nil {
				return nil, fmt.Errorf("decode run done when: %w", err)
			}
		}
		if delivery != nil {
			r.Delivery = new(harness.Delivery)
			if err := json.Unmarshal(delivery, r.Delivery); err != nil {
				return nil, fmt.Errorf("decode run delivery: %w", err)
			}
		}
		if verification != nil {
			r.Verification = new(harness.Verification)
			if err := json.Unmarshal(verification, r.Verification); err != nil {
				return nil, fmt.Errorf("decode run verification: %w", err)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ShiftsBelowFloor finds live Shifts whose pool can no longer fund the work
// still pending for them and that settling will not fund either. The sweeper
// parks these: needs_human with a reason naming the spend, no Run spawned, no
// key minted, no attempt burned (shift-orchestration spec, ADR-0048).
//
// A hold of a finished Run whose model-key account is not yet reconciled is
// awaiting settlement, not spent. While such holds that finished less than
// patience ago would lift the pool back above the floor, the Shift is left
// open: claims stay refused, and the settlement sweep decides. Each entry
// reports every awaiting hold in Unsettled, so a caller can tell a pool that
// is spent from one that is still held.
func (s *Store) ShiftsBelowFloor(ctx context.Context, patience time.Duration) ([]ShiftLedgerEntry, error) {
	if patience < 0 {
		return nil, errors.New("negative settlement patience")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT sh.id, sh.work_item_id, sh.team, sh.round, sh.budget, sh.spent,
		       COALESCE(h.reserved, 0), COALESCE(h.unsettled, 0), COALESCE(h.recent, 0)
		FROM shifts sh
		LEFT JOIN LATERAL (
			SELECT SUM(b.reserved) AS reserved,
			       SUM(b.reserved) FILTER (WHERE r.state = 'finished' AND a.state <> 'reconciled') AS unsettled,
			       SUM(b.reserved) FILTER (WHERE r.state = 'finished' AND a.state <> 'reconciled'
			                                 AND r.finished_at > now() - make_interval(secs => $1)) AS recent
			FROM run_budget_holds b
			JOIN agent_runs r USING (run_token)
			LEFT JOIN run_llm_accounts a USING (run_token)
			WHERE b.shift_id = sh.id
		) h ON true
		WHERE sh.closed_at IS NULL AND sh.budget > 0
		  AND NOT EXISTS(SELECT 1 FROM operator_executions e WHERE e.shift_id=sh.id)
		  AND EXISTS (SELECT 1 FROM agent_runs
		              WHERE shift_id = sh.id AND state = 'pending')`, patience.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShiftLedgerEntry
	for rows.Next() {
		var e ShiftLedgerEntry
		var recent float64
		if err := rows.Scan(&e.ShiftID, &e.WorkItemID, &e.Team, &e.Round,
			&e.Ledger.Budget, &e.Ledger.Spent, &e.Ledger.Reserved, &e.Unsettled, &recent); err != nil {
			return nil, err
		}
		if e.Ledger.Remaining() < minViableAuthorization && e.Ledger.Remaining()+recent < minViableAuthorization {
			out = append(out, e)
		}
	}
	return out, rows.Err()
}

// AwaitingSettlement is what finished Runs of a Shift still hold because
// their model-key account is not reconciled yet, counting only Runs that
// finished less than patience ago.
func (s *Store) AwaitingSettlement(ctx context.Context, shiftID int64, patience time.Duration) (float64, error) {
	var held float64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(b.reserved), 0)
		FROM run_budget_holds b
		JOIN agent_runs r USING (run_token)
		JOIN run_llm_accounts a USING (run_token)
		WHERE b.shift_id = $1 AND r.state = 'finished' AND a.state <> 'reconciled'
		  AND r.finished_at > now() - make_interval(secs => $2)`, shiftID, patience.Seconds()).Scan(&held)
	return held, err
}

// ShiftLedgerEntry is a Shift plus its money view, for sweeper decisions.
type ShiftLedgerEntry struct {
	ShiftID    int64
	WorkItemID int64
	Team       string
	Round      int
	Ledger     ShiftLedger
	// Unsettled is the part of Ledger.Reserved held by finished Runs whose
	// model-key account is not reconciled yet.
	Unsettled float64
}

// SettlementCouldFund reports whether releasing every unsettled hold would
// lift the pool to the floor a claim needs.
func (e ShiftLedgerEntry) SettlementCouldFund() bool {
	return e.Ledger.Remaining()+e.Unsettled >= minViableAuthorization
}

// ShiftLedger is the money view of a Shift.
type ShiftLedger struct {
	Budget, Spent, Reserved float64
}

// Remaining is what a further Run could be authorized.
func (l ShiftLedger) Remaining() float64 { return l.Budget - l.Spent - l.Reserved }

// Ledger reads a Shift's pool. Reserved is summed from running Runs rather
// than kept as a counter, so it cannot drift from what is actually in flight.
func (s *Store) Ledger(ctx context.Context, shiftID int64) (ShiftLedger, error) {
	var l ShiftLedger
	err := s.pool.QueryRow(ctx, `
		SELECT sh.budget, sh.spent,
		       COALESCE((SELECT SUM(reserved) FROM run_budget_holds
		                 WHERE shift_id = sh.id), 0)
		FROM shifts sh WHERE sh.id = $1`, shiftID).Scan(&l.Budget, &l.Spent, &l.Reserved)
	return l, err
}

// SweepDeliveries drops delivery ids older than the retention window. A forge
// stops retrying long before this; the table exists to survive a restart, not
// to be an archive.
func (s *Store) SweepDeliveries(ctx context.Context, olderThan time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM forge_deliveries WHERE seen_at < now() - $1::interval`,
		olderThan.String())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
