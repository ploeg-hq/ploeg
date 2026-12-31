// Package store is Ploeg's Postgres data layer: work items, leases,
// checkpoints, runs, and the audit log. Every mutation commits its audit row
// in the same transaction (backlog #25); the lease columns are the lock,
// never a held transaction (backlog #23).
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ploeg-hq/ploeg/pkg/followup"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/spendcap"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// ErrNoWork is returned by Claim when no claimable item exists for the team.
var ErrNoWork = errors.New("no claimable work item")

// ErrUnknownRun is returned when a run token does not match a live lease/run.
var ErrUnknownRun = errors.New("unknown or finished run")

// ExpiredLease carries the result of a single expired lease for callers
// that need the run token for post-expiry cleanup (e.g. LiteLLM key revoke).
type ExpiredLease struct {
	WorkItemID    int64
	Team          string
	RunToken      string
	InfraFailures int
}

// MaxAttempts is the retry threshold after which a repeatedly released item
// goes stale instead of re-queuing (R5).
const MaxAttempts = 3

// MaxInfraFailures is the cap on consecutive infrastructure failures (lease
// expiry without outcome). Beyond this the item goes stale with audit reason
// infra_cap instead of re-queuing (VIK-596).
const MaxInfraFailures = 10

type Store struct {
	pool      *pgxpool.Pool
	spendCaps spendcap.Caps
	clock     func() time.Time
}

// New opens a connection pool on databaseURL shaped by poolCfg; a setting
// the URL names itself wins over poolCfg.
func New(ctx context.Context, databaseURL string, poolCfg PoolConfig) (*Store, error) {
	cfg, err := poolConfig(databaseURL, poolCfg)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

const migrationLockKey = `hashtextextended('ploeg.schema-migrations', 0)`

const migrationLockTimeout = 5 * time.Second

// Migrate applies embedded migrations in filename order, tracked in
// schema_migrations. Safe to run on every boot and from several processes at
// once: it holds a session advisory lock on one connection for the whole
// check-and-apply loop, so concurrent callers apply each migration once.
// That connection runs without a statement timeout until it is released, so
// a long migration is never cut off by the pool's statement_timeout.
// Each migration waits at most migrationLockTimeout for a table lock and
// fails instead of queueing live traffic behind it; the next boot retries.
func (s *Store) Migrate(ctx context.Context) (err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, `SET statement_timeout = 0`); err != nil {
		_ = conn.Hijack().Close(context.WithoutCancel(ctx))
		return fmt.Errorf("migration statement timeout: %w", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(`+migrationLockKey+`)`); err != nil {
		_ = conn.Hijack().Close(context.WithoutCancel(ctx))
		return fmt.Errorf("migration lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, unlockErr := conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(`+migrationLockKey+`); RESET statement_timeout`); unlockErr != nil {
			_ = conn.Hijack().Close(unlockCtx)
			if err == nil {
				err = fmt.Errorf("migration unlock: %w", unlockErr)
			}
			return
		}
		conn.Release()
	}()
	return applyMigrations(ctx, conn.Conn(), embeddedMigrations(), migrationLockTimeout)
}

func embeddedMigrations() fs.FS {
	migrations, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		panic(err)
	}
	return migrations
}

func applyMigrations(ctx context.Context, conn *pgx.Conn, migrations fs.FS, lockTimeout time.Duration) error {
	if _, err := conn.Exec(ctx,
		`CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	entries, err := fs.ReadDir(migrations, ".")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		var applied bool
		if err := conn.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name = $1)`, name).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		sql, err := fs.ReadFile(migrations, name)
		if err != nil {
			return err
		}
		if err := applyMigration(ctx, conn, name, string(sql), lockTimeout); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration(ctx context.Context, conn *pgx.Conn, name, sql string, lockTimeout time.Duration) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout', $1, true)`,
		fmt.Sprintf("%dms", lockTimeout.Milliseconds())); err != nil {
		return fmt.Errorf("migration %s: lock_timeout: %w", name, err)
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		return fmt.Errorf("migration %s: %w", name, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ($1)`, name); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func audit(ctx context.Context, tx pgx.Tx, actor, action string, workItemID *int64, detail any) error {
	b, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	if b, err = attributedDetail(ctx, actor, b); err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO audit_log (actor, action, work_item_id, detail) VALUES ($1, $2, $3, $4)`,
		actor, action, workItemID, b)
	return err
}

// IngestAssigned mirrors a tracker item and queues it for a team: upsert on
// (provider, external id). Re-assignment of a live item (queued/active) only
// refreshes the mirror; re-assignment of a finished item (done, stale,
// needs_human, awaiting_review, withdrawn) is a fresh human mandate — it re-queues the item and resets
// the attempt budget (VIK-588). An assignment ends the work a person does on
// the item themselves (ADR-0227). The version a person chose is the item, so it
// keeps its own agents and the others stay as they are, until it is done and
// the assignment starts the task anew (ADR-0233). The returned state is the
// item's actual post-upsert state so callers can log the truth.
func (s *Store) IngestAssigned(ctx context.Context, item work.WorkItem) (int64, work.State, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var t work.Target
	if item.Target != nil {
		t = *item.Target
	}
	choices, err := encodeRoleChoices(item.RoleChoices)
	if err != nil {
		return 0, "", err
	}
	var id int64
	var state string
	var chosen bool
	err = tx.QueryRow(ctx, `
		INSERT INTO work_items (provider, external_id, revision, team, state, origin, priority, title, description, url,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule, route_hint,
			tracker_created_at, estimate_seconds, harness_requested, role_choices, role_instructions)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22)
		ON CONFLICT (provider, external_id) DO UPDATE SET
			revision = EXCLUDED.revision,
			tracker_created_at = COALESCE(EXCLUDED.tracker_created_at, work_items.tracker_created_at),
			estimate_seconds = COALESCE(EXCLUDED.estimate_seconds, work_items.estimate_seconds),
			team     = CASE WHEN work_items.operator_owned THEN work_items.team ELSE EXCLUDED.team END,
			priority = EXCLUDED.priority,
			title    = EXCLUDED.title,
			description = EXCLUDED.description,
			url      = EXCLUDED.url,
			external_scope = EXCLUDED.external_scope,
			-- Never re-target a live run: the worker has already cloned, and a
			-- review round that silently moved repo would orphan its own branch
			-- and PR (R12). A re-target takes effect on the NEXT dispatch.
			target_forge       = CASE WHEN work_items.operator_owned OR work_items.state = 'active' THEN work_items.target_forge       ELSE EXCLUDED.target_forge       END,
			target_owner       = CASE WHEN work_items.operator_owned OR work_items.state = 'active' THEN work_items.target_owner       ELSE EXCLUDED.target_owner       END,
			target_repo        = CASE WHEN work_items.operator_owned OR work_items.state = 'active' THEN work_items.target_repo        ELSE EXCLUDED.target_repo        END,
			target_base_branch = CASE WHEN work_items.operator_owned OR work_items.state = 'active' THEN work_items.target_base_branch ELSE EXCLUDED.target_base_branch END,
			route_rule         = CASE WHEN work_items.operator_owned OR work_items.state = 'active' THEN work_items.route_rule         ELSE EXCLUDED.route_rule         END,
			route_hint         = CASE WHEN work_items.operator_owned OR work_items.state = 'active' THEN work_items.route_hint         ELSE EXCLUDED.route_hint         END,
			harness_requested  = CASE WHEN work_items.operator_owned OR work_items.state = 'active' OR work_items.chosen_at IS NOT NULL AND work_items.state <> 'done' THEN work_items.harness_requested  ELSE EXCLUDED.harness_requested  END,
			role_choices       = CASE WHEN work_items.operator_owned OR work_items.state = 'active' OR work_items.chosen_at IS NOT NULL AND work_items.state <> 'done' THEN work_items.role_choices       ELSE EXCLUDED.role_choices       END,
			role_instructions  = CASE WHEN work_items.operator_owned OR work_items.state = 'active' OR work_items.chosen_at IS NOT NULL AND work_items.state <> 'done' THEN work_items.role_instructions  ELSE EXCLUDED.role_instructions  END,
			next_eligible_at  = CASE WHEN work_items.operator_owned THEN work_items.next_eligible_at ELSE NULL END,
			chosen_at = CASE WHEN work_items.state <> 'done' THEN work_items.chosen_at END,
			chosen_by = CASE WHEN work_items.state <> 'done' THEN work_items.chosen_by END,
			updated_at = now()
		RETURNING id, state, chosen_at IS NOT NULL`,
		item.Provider, item.ExternalID, item.Revision, item.Team,
		string(work.StateQueued), string(work.OriginAssignment), item.Priority, item.Title, item.Description, item.URL,
		item.ExternalScope, t.Forge, t.Owner, t.Repo, t.BaseBranch, item.RouteRule, item.RouteHint,
		trackerCreated(item), trackerEstimate(item), nullable(item.Harness), choices.choices, choices.instructions).Scan(&id, &state, &chosen)
	if err != nil {
		return 0, "", err
	}
	if err := endOwnWorkByAssignment(ctx, tx, id, "webhook:"+item.Provider); err != nil {
		return 0, "", err
	}
	before := state
	if state, err = queueAssigned(ctx, tx, id, state); err != nil {
		return 0, "", err
	}
	if state == string(work.StateQueued) && !chosen {
		if err := ingestVersions(ctx, tx, id, item, before != state); err != nil {
			return 0, "", err
		}
	}
	action := "work_item.refreshed"
	if state == string(work.StateQueued) {
		action = "work_item.queued"
	}
	detail := map[string]any{"external_id": item.ExternalID, "team": item.Team, "title": item.Title, "state": state,
		"external_scope": item.ExternalScope}
	if t.Resolved() {
		detail["target"] = t.Key()
		detail["route_rule"] = item.RouteRule
	}
	if item.RouteHint != "" {
		detail["route_hint"] = item.RouteHint
	}
	if item.Harness != "" {
		detail["harness"] = item.Harness
	}
	if len(item.RoleChoices) > 0 {
		detail["roles"] = item.RoleChoices.WithoutInstructions()
	}
	if err := audit(ctx, tx, "webhook:"+item.Provider, action, &id, detail); err != nil {
		return 0, "", err
	}
	return id, work.State(state), tx.Commit(ctx)
}

func trackerCreated(item work.WorkItem) *time.Time {
	if item.TrackerCreatedAt.IsZero() {
		return nil
	}
	at := item.TrackerCreatedAt.UTC()
	return &at
}

func trackerEstimate(item work.WorkItem) *int64 {
	if item.EstimateSeconds == nil || *item.EstimateSeconds < 0 {
		return nil
	}
	return item.EstimateSeconds
}

// RefuseRoute records a tracker item that routing refused (ADR-0038): an
// audit row and no Work Item, so nothing is queued anywhere. code is a
// target.Refusal code and allowed the repo/ labels the board allows.
func (s *Store) RefuseRoute(ctx context.Context, item work.WorkItem, code, reason string, allowed []string, prepareAvailable bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if allowed == nil {
		allowed = []string{}
	}
	detail := map[string]any{"external_id": item.ExternalID, "team": item.Team, "title": item.Title,
		"external_scope": item.ExternalScope, "labels": item.Labels, "reason": reason,
		"code": code, "allowed_labels": allowed, "prepare_available": prepareAvailable}
	if err := audit(ctx, tx, "webhook:"+item.Provider, "work_item.route_refused", nil, detail); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Claimed is what a worker gets back from Claim: the item plus the run token
// it must use for renew/checkpoint/outcome calls.
type Claimed struct {
	Item     work.WorkItem
	RunToken string
	Deadline time.Time
}

// Claim atomically leases the highest-priority queued item for a team using
// FOR UPDATE SKIP LOCKED, committed immediately (backlog #23). Returns
// ErrNoWork when the queue is empty — the empty-handed worker convention
// (backlog #49).
func (s *Store) Claim(ctx context.Context, team string, ttl time.Duration) (*Claimed, error) {
	return s.ClaimWithin(ctx, team, ttl, 0)
}

const nextClaimableQuery = `
			SELECT id FROM work_items
			WHERE team = $1 AND state = 'queued' AND NOT operator_owned AND (next_eligible_at IS NULL OR next_eligible_at <= now())
			  AND NOT EXISTS (SELECT 1 FROM shifts sh WHERE sh.work_item_id = work_items.id AND sh.closed_at IS NULL)
			ORDER BY priority DESC, created_at
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		`

// ClaimWithin is Claim bounded by the team's concurrency cap. With
// maxRunning > 0 it returns ErrNoWork while the team already has maxRunning
// running Runs, exactly as if the queue were empty; 0 means unlimited.
//
// A Work Item with a live Shift is never claimed here: its Runs are claimed
// through ClaimRoleWithin, against the Shift's pool.
func (s *Store) ClaimWithin(ctx context.Context, team string, ttl time.Duration, maxRunning int) (*Claimed, error) {
	token, err := newToken()
	if err != nil {
		return nil, err
	}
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

	var it work.WorkItem
	var id int64
	var t work.Target
	err = tx.QueryRow(ctx, `
		UPDATE work_items SET state = 'active', attempts = attempts + 1, updated_at = now()
		WHERE id = (`+nextClaimableQuery+`)
		RETURNING id, provider, external_id, revision, team, origin, priority, title, description, url,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule, route_hint,
			COALESCE(source_work_item_id::text, ''), source_branch, source_pr, kind`,
		team).Scan(&id, &it.Provider, &it.ExternalID, &it.Revision, &it.Team, &it.Origin, &it.Priority, &it.Title, &it.Description, &it.URL,
		&it.ExternalScope, &t.Forge, &t.Owner, &t.Repo, &t.BaseBranch, &it.RouteRule, &it.RouteHint,
		&it.SourceWorkItemID, &it.SourceBranch, &it.SourcePR, &it.Kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoWork
	}
	if err != nil {
		return nil, err
	}
	if err := checkTeamSpendCap(ctx, tx, pendingRun{team: team, workItemID: id, spendCap: s.TeamSpendCap(team), now: s.spendNow()}, minViableAuthorization); err != nil {
		_ = tx.Rollback(ctx)
		return nil, s.refuseOverCap(ctx, "team:"+team, err)
	}
	it.ID = fmt.Sprint(id)
	it.State = work.StateActive
	if t.Resolved() {
		it.Target = &t
	}

	deadline := time.Now().Add(ttl)
	if _, err := tx.Exec(ctx,
		`INSERT INTO leases (work_item_id, team, run_token, expires_at) VALUES ($1, $2, $3, $4)`,
		id, team, token, deadline); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO agent_runs (work_item_id, team, run_token) VALUES ($1, $2, $3)`,
		id, team, token); err != nil {
		return nil, err
	}
	leaseDetail := map[string]any{"expires_at": deadline}
	if t.Resolved() {
		// Per-run target history without a schema change: the item may be
		// re-targeted later, but this row records where THIS run went.
		leaseDetail["target"] = t.Key()
	}
	if err := audit(ctx, tx, "team:"+team, "lease.acquired", &id, leaseDetail); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &Claimed{Item: it, RunToken: token, Deadline: deadline}, nil
}

// Renew extends the deadline held by a run token (backlog #13).
//
// Two deadlines move together. The Lease is the writer's exclusivity; the
// Run's own expires_at is its liveness (ADR-0010 — readers hold no Lease, so
// lease expiry could never detect a dead reader). A reader renews only its
// Run; a writer renews both, or ExpireRuns would reclaim its Run out from
// under a perfectly live Lease. Legacy runs (no expires_at) renew only the
// Lease, exactly as before.
func (s *Store) Renew(ctx context.Context, runToken string, ttl time.Duration) (time.Time, error) {
	deadline := time.Now().Add(ttl)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := refuseExpiredLease(ctx, tx, runToken); err != nil {
		return time.Time{}, err
	}

	// A client-carried Run whose runner session ploegd holds keeps the
	// longer deadline (ADR-0112): a client that still renews never shortens it.
	runRenewed := true
	err = tx.QueryRow(ctx,
		`UPDATE agent_runs SET expires_at = CASE WHEN carrier IN ('client', 'routine') THEN GREATEST(expires_at, $1) ELSE $1 END
		 WHERE run_token = $2 AND state = 'running' AND expires_at IS NOT NULL RETURNING expires_at`,
		deadline, runToken).Scan(&deadline)
	if errors.Is(err, pgx.ErrNoRows) {
		runRenewed, err = false, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	leaseTag, err := tx.Exec(ctx,
		`UPDATE leases SET expires_at = CASE WHEN EXISTS (SELECT 1 FROM agent_runs r WHERE r.run_token = $2 AND r.carrier IN ('client', 'routine'))
			THEN GREATEST(expires_at, $1) ELSE $1 END, renewed_at = now() WHERE run_token = $2`,
		deadline, runToken)
	if err != nil {
		return time.Time{}, err
	}
	if !runRenewed && leaseTag.RowsAffected() == 0 {
		return time.Time{}, ErrUnknownRun
	}
	return deadline, tx.Commit(ctx)
}

func refuseExpiredLease(ctx context.Context, q queryRower, runToken string) error {
	var expired bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM leases WHERE run_token = $1 AND expires_at <= now())
		    OR EXISTS (SELECT 1 FROM agent_runs WHERE run_token = $1 AND state = 'running' AND expires_at <= now())`,
		runToken).Scan(&expired); err != nil {
		return err
	}
	if expired {
		return ErrUnknownRun
	}
	return nil
}

// Checkpoint records durable progress for the item owned by the run token.
// It returns ErrCheckpointRefused for a checkpoint that names another branch
// than the Run's or a pull request outside the Work Item's repository.
func (s *Store) Checkpoint(ctx context.Context, runToken string, cp work.Checkpoint) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := refuseExpiredLease(ctx, tx, runToken); err != nil {
		return err
	}

	// Resolve via the Lease when one exists; a reader holds none (ADR-0010),
	// so fall back to its running Run — progress records must not be a
	// writer-only privilege.
	var id int64
	var team string
	err = tx.QueryRow(ctx,
		`SELECT work_item_id, team FROM leases WHERE run_token = $1`, runToken).Scan(&id, &team)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx,
			`SELECT work_item_id, team FROM agent_runs WHERE run_token = $1 AND state = 'running'`,
			runToken).Scan(&id, &team)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUnknownRun
		}
		return err
	}
	if binding, running, err := loadRunBinding(ctx, tx, runToken); err != nil {
		return err
	} else if running {
		if why := checkpointMismatch(cp, binding); why != "" {
			return fmt.Errorf("%w: %s", ErrCheckpointRefused, why)
		}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO checkpoints (work_item_id, phase, branch, pr_url, node_name, pod_uid) VALUES ($1, $2, $3, $4, $5, $6)`,
		id, cp.Phase, cp.Branch, cp.PRURL, cp.NodeName, cp.PodUID); err != nil {
		return err
	}
	detail := map[string]any{"phase": cp.Phase, "branch": cp.Branch, "pr_url": cp.PRURL, "node_name": cp.NodeName, "pod_uid": cp.PodUID}
	if cp.Commit != "" {
		detail["commit"] = cp.Commit
	}
	if len(cp.InstructionFiles) > 0 {
		detail["instruction_files"] = cp.InstructionFiles
	}
	if cp.Limits != nil {
		if err := recordRunLimits(ctx, tx, runToken, cp.Limits); err != nil {
			return err
		}
		detail["limits"] = cp.Limits
	}
	if cp.Equipment != nil {
		if err := recordRunEquipment(ctx, tx, runToken, *cp.Equipment); err != nil {
			return err
		}
	}
	if cp.PlannedPaths != nil {
		if _, err := recordPlannedPaths(ctx, tx, runToken, cp.PlannedPaths); err != nil {
			return err
		}
		detail["planned_paths"] = len(cp.PlannedPaths)
	}
	if cp.Phase == work.PhaseBriefed && cp.Board != nil {
		if err := recordBriefing(ctx, tx, runToken, cp.Board); err != nil {
			return err
		}
		detail["briefed_notes"] = len(cp.Board.Notes)
		detail["briefed_concepts"] = len(cp.Board.Concepts)
	}
	if err := audit(ctx, tx, "team:"+team, "checkpoint.written", &id, detail); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// OutcomeResult tells the caller what a report landed on, so the outcome
// handler knows whether a Shift may want evaluating.
type OutcomeResult struct {
	WorkItemID int64
	// ShiftID is nil for a legacy (shift-less) run.
	ShiftID *int64
	// ForgeTokenID is the per-run forge credential to revoke, if one was
	// minted: a writer's push credential (ADR-0013 tier 2) or a reader's
	// read credential (ADR-0192). Empty for deployments that mint none.
	ForgeTokenID string
	// Created lists the Work Items this report created, in proposal order.
	// Rejected proposals are absent here and recorded in the audit log.
	Created []CreatedWorkItem
}

// ReportOutcome ends the run: records the outcome and findings, releases the
// lease, and settles spend. A stuck outcome requires a reason (R4).
//
// Who moves the Work Item depends on who owns its lifecycle. A legacy run is
// the item's whole engagement, so its report transitions the item per
// StateForOutcome, exactly as always. A Shift run is one voice among several —
// three readers reporting must not flip the item's state three times — so the
// item moves only when the shift engine closes the Shift. A pull request whose
// checks did not pass on the pushed commit is not ready for review, so a legacy
// run with one parks at needs_human (ADR-0070).
func (s *Store) ReportOutcome(ctx context.Context, runToken string, rep harnessReport) (OutcomeResult, error) {
	if rep.Outcome == work.OutcomeStuck && rep.StuckReason == "" {
		return OutcomeResult{}, errors.New("stuck outcome requires a stuck_reason (R4)")
	}
	rep = rep.normalized()
	digest, err := rep.digest()
	if err != nil {
		return OutcomeResult{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OutcomeResult{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := refuseExpiredLease(ctx, tx, runToken); err != nil {
		return OutcomeResult{}, err
	}

	var admitted deliveryAdmission
	binding, running, err := loadRunBinding(ctx, tx, runToken)
	if err != nil {
		return OutcomeResult{}, err
	}
	if running {
		rep, admitted = admitDelivery(rep, binding)
	}
	next := work.StateForOutcome(rep.Outcome)
	if next == work.StateAwaitingReview && rep.Verification.HoldsBackReview() {
		next = work.StateNeedsHuman
	}
	if rep.FailureReason != nil && work.FailureReason(*rep.FailureReason).ParksForHuman() {
		next = work.StateNeedsHuman
	}
	doneWhen, err := marshalBlackboard(rep.DoneWhen)
	if err != nil {
		return OutcomeResult{}, err
	}
	var verification, delivery []byte
	if rep.Verification != nil {
		if verification, err = json.Marshal(rep.Verification); err != nil {
			return OutcomeResult{}, err
		}
	}
	if rep.Delivery != nil {
		if delivery, err = json.Marshal(rep.Delivery); err != nil {
			return OutcomeResult{}, err
		}
	}
	var deliverySource *string
	if admitted.source != "" {
		deliverySource = &admitted.source
	}

	// The advance-once compare-and-swap. This used to be the lease DELETE, but
	// readers hold no Lease (ADR-0010), so the lease can no longer be the thing
	// exactly one transaction wins. The Run's state transition can: only one
	// caller moves a row out of 'running', and a swept or replayed token finds
	// nothing to move.
	var id, runID int64
	var team string
	var shiftID *int64
	var shadow, writes bool
	var readerTokenID string
	if err := tx.QueryRow(ctx, `
		UPDATE agent_runs
		SET state = 'finished', finished_at = now(), outcome = $1, summary = $2,
		    stuck_reason = $3, links = $4, usage = $5, failure_reason = $6, findings = $7,
		    verdict = CASE WHEN writes THEN '' ELSE $8 END, outcome_digest = $10,
		    problem = CASE WHEN writes THEN $11 ELSE '' END, solution = CASE WHEN writes THEN $12 ELSE '' END,
		    verification = CASE WHEN writes THEN $13::jsonb ELSE NULL END,
		    evidence_version = $14, delivery = $15::jsonb, delivery_source = $16,
		    done_when = CASE WHEN writes THEN $17::jsonb ELSE NULL END
		WHERE run_token = $9 AND state = 'running'
		RETURNING id, work_item_id, team, shift_id, shadow, writes, forge_token_id`,
		string(rep.Outcome), rep.Summary, rep.StuckReason, rep.Links, rep.Usage,
		rep.FailureReason, rep.Findings, rep.Verdict, runToken, digest, rep.Problem, rep.Solution, verification,
		CurrentEvidenceVersion, delivery, deliverySource, doneWhen).Scan(&runID, &id, &team, &shiftID, &shadow, &writes, &readerTokenID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if err := tx.QueryRow(ctx, `SELECT work_item_id,shift_id FROM agent_runs
				WHERE run_token=$1 AND state='finished' AND outcome_digest=$2
				AND EXISTS (SELECT 1 FROM run_llm_accounts WHERE run_token=$1)`, runToken, digest).
				Scan(&id, &shiftID); err == nil {
				return OutcomeResult{WorkItemID: id, ShiftID: shiftID}, nil
			}
			return OutcomeResult{}, ErrUnknownRun
		}
		return OutcomeResult{}, err
	}
	// Writers hold a Lease; readers do not, so zero rows here is normal rather
	// than an error. Releasing it revokes the push credential minted with it
	// (ADR-0013).
	var forgeTokenID string
	if err := tx.QueryRow(ctx,
		`DELETE FROM leases WHERE run_token = $1 RETURNING forge_token_id`, runToken).
		Scan(&forgeTokenID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return OutcomeResult{}, err
	}
	if forgeTokenID == "" {
		forgeTokenID = readerTokenID
	}
	// Settlement (ADR-0012): record what was actually spent. The authorization
	// needs no explicit release — `reserved` is summed over running Runs, and
	// this one is no longer running.
	if shiftID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE shifts SET spent = spent + COALESCE(($2::jsonb->>'costUsd')::numeric, 0)
			WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM run_llm_accounts WHERE run_token = $3)`, *shiftID, rep.Usage, runToken); err != nil {
			return OutcomeResult{}, err
		}
	}
	if shiftID == nil {
		// A failed outcome re-queues until the retry threshold, then stale (R5).
		switch {
		case rep.Outcome == work.OutcomeFailed && rep.FailureReason != nil && work.FailureReason(*rep.FailureReason) == work.FailureLeaseLost:
			state, infraFailures, err := requeueAfterInfraFailure(ctx, tx, id)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return OutcomeResult{}, err
			}
			if state == string(work.StateStale) {
				if err := audit(ctx, tx, "team:"+team, "infra_cap", &id, map[string]any{"team": team, "infra_failures": infraFailures}); err != nil {
					return OutcomeResult{}, err
				}
			}
		case next == work.StateQueued:
			if _, err := tx.Exec(ctx, `
				UPDATE work_items
				SET state = CASE WHEN attempts >= $2 THEN 'stale' ELSE 'queued' END, updated_at = now()
				WHERE id = $1`, id, MaxAttempts); err != nil {
				return OutcomeResult{}, err
			}
		default:
			if _, err := tx.Exec(ctx,
				`UPDATE work_items SET state = $2, updated_at = now() WHERE id = $1`, id, string(next)); err != nil {
				return OutcomeResult{}, err
			}
		}
	}
	if writes && !shadow {
		if err := recordFit(ctx, tx, team, id, rep.Delivery); err != nil {
			return OutcomeResult{}, err
		}
	}
	outcomeDetail := map[string]any{"summary": rep.Summary, "stuck_reason": rep.StuckReason, "links": rep.Links}
	if admitted.source != "" {
		outcomeDetail["delivery_source"] = admitted.source
	}
	if rep.Delivery != nil {
		outcomeDetail["delivery"] = rep.Delivery
	}
	if admitted.changed != "" {
		outcomeDetail["delivery_changed_outcome"] = admitted.changed
	}
	blackboard, err := recordBlackboard(ctx, tx, runID, id, writes, shadow, rep)
	if err != nil {
		return OutcomeResult{}, err
	}
	if len(blackboard) > 0 {
		outcomeDetail["blackboard"] = blackboard
	}
	if shadow {
		outcomeDetail["shadow"] = true
		if len(rep.Created) > 0 || len(rep.notes) > 0 {
			outcomeDetail["shadow_dropped_created_work_items"] = len(rep.Created)
			outcomeDetail["shadow_dropped_notes"] = len(rep.notes)
		}
		rep.Created, rep.notes = nil, nil
	}
	if err := audit(ctx, tx, "team:"+team, "outcome."+string(rep.Outcome), &id, outcomeDetail); err != nil {
		return OutcomeResult{}, err
	}
	created, err := createWorkItems(ctx, tx, runID, id, team, rep)
	if err != nil {
		return OutcomeResult{}, err
	}
	if err := queueWorkItemNotes(ctx, tx, runID, rep.notes); err != nil {
		return OutcomeResult{}, err
	}
	return OutcomeResult{WorkItemID: id, ShiftID: shiftID, ForgeTokenID: forgeTokenID, Created: created}, tx.Commit(ctx)
}

// IsOutcomeReplay reports whether rep repeats the outcome that already
// finished the run, which ReportOutcome answers with the original success.
// The outcome handler asks before writing an inline checkpoint, because a
// finished run no longer accepts checkpoints.
func (s *Store) IsOutcomeReplay(ctx context.Context, runToken string, rep harnessReport) (bool, error) {
	digest, err := rep.normalized().digest()
	if err != nil {
		return false, err
	}
	var replay bool
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs
		WHERE run_token=$1 AND state='finished' AND outcome_digest=$2
		AND EXISTS (SELECT 1 FROM run_llm_accounts WHERE run_token=$1))`, runToken, digest).Scan(&replay)
	return replay, err
}

func (r harnessReport) normalized() harnessReport {
	if r.Links == nil {
		r.Links = []string{}
	}
	return r
}

func (r harnessReport) digest() (string, error) {
	encoded, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded)), nil
}

// harnessReport mirrors harness.OutcomeReport without importing the package
// (store stays ignorant of transport shapes). Usage is opaque JSON
// (harness.Usage), persisted as-is into agent_runs.usage. FailureReason is
// the ploeg-internal failure taxonomy (VIK-597) — never transmitted to a
// harness.
type harnessReport struct {
	Outcome       work.Outcome
	Summary       string
	StuckReason   string
	Links         []string
	Usage         json.RawMessage
	FailureReason *string                   // nil = unclassified; set for failed outcomes (infra_llm, lease_lost, etc.)
	Findings      string                    // a reading Run's blackboard contribution (ADR-0011); empty for most writers
	Verdict       string                    // a reading Run's approve/request_changes (ADR-0017); empty = no opinion
	Problem       string                    `json:",omitempty"` // a writing Run's account of its change (ADR-0042)
	Solution      string                    `json:",omitempty"`
	DoneWhen      []harness.DoneWhen        `json:",omitempty"` // its proof per thing the Work Item asked (ADR-0234)
	Created       []harness.CreatedWorkItem `json:",omitempty"`
	Verification  *harness.Verification     `json:",omitempty"` // the worker's own check run; stored for a writing Run only
	Delivery      *harness.Delivery         `json:",omitempty"` // the worker's forge observation (ADR-0059); bound to the Run before it is stored
	// FindingItems, FindingAnswers, Questions and QuestionAnswers are the
	// Run's blackboard entries (ADR-0121) before ploegd assigns their ids.
	FindingItems    []harness.ReviewFinding  `json:",omitempty"`
	FindingAnswers  []harness.FindingAnswer  `json:",omitempty"`
	Questions       []harness.Question       `json:",omitempty"`
	QuestionAnswers []harness.QuestionAnswer `json:",omitempty"`
	CommentAnswers  []harness.CommentAnswer  `json:",omitempty"` // a writing Run's answers to people's comments (ADR-0219)
	policyFor       func(team string) followup.Policy
	knownTeam       func(string) bool
	notes           []harness.Learning // kept learnings to write as Work Item Notes; outside the digest
}

// WithCreatedWork attaches the Work Items a Run proposes (ADR-0031).
// policyFor returns the source Team's limits; nil means followup.Default.
// knownTeam reports whether a requested Team exists.
func (r harnessReport) WithCreatedWork(items []harness.CreatedWorkItem, policyFor func(team string) followup.Policy, knownTeam func(string) bool) harnessReport {
	r.Created = items
	r.policyFor = policyFor
	r.knownTeam = knownTeam
	return r
}

// Report is the store-level outcome input. usage and failureReason may be nil.
func Report(outcome work.Outcome, summary, stuckReason string, links []string, usage json.RawMessage, failureReason *string) harnessReport {
	return harnessReport{Outcome: outcome, Summary: summary, StuckReason: stuckReason, Links: links, Usage: usage, FailureReason: failureReason}
}

// WithFindings attaches a reading Run's findings to the report.
func (r harnessReport) WithFindings(findings string) harnessReport {
	r.Findings = findings
	return r
}

// WithVerdict attaches a reading Run's verdict (ADR-0017).
func (r harnessReport) WithVerdict(verdict string) harnessReport {
	r.Verdict = verdict
	return r
}

// WithProblemAndSolution attaches a writing Run's account of its change
// (ADR-0042). ReportOutcome drops it from a reading Run.
func (r harnessReport) WithProblemAndSolution(problem, solution string) harnessReport {
	r.Problem, r.Solution = problem, solution
	return r
}

// WithDoneWhen attaches a writing Run's proof per thing the Work Item asked.
// ReportOutcome drops it from a reading Run.
func (r harnessReport) WithDoneWhen(rows []harness.DoneWhen) harnessReport {
	r.DoneWhen = rows
	return r
}

// WithVerification attaches the worker's structured verification of a
// writing Run. ReportOutcome drops it from a reading Run.
func (r harnessReport) WithVerification(v *harness.Verification) harnessReport {
	r.Verification = v
	return r
}

// WithDelivery attaches the worker's delivery record (ADR-0059).
// ReportOutcome checks it against the Run before it stores it.
func (r harnessReport) WithDelivery(d *harness.Delivery) harnessReport {
	r.Delivery = d
	return r
}

// AuditForgeEvent records a normalized forge event. The audit log is the
// whole of what this change does with one: the trail exists from the day the
// endpoint is wired, so when routing lands there is evidence of what has been
// arriving rather than a guess.
//
// The event BODY is deliberately not stored here. It is text written outside
// the factory (backlog #9), and an audit row is read by humans and by future
// prompts alike; the metadata is what routing will need. Since ADR-0045 that
// metadata includes who acted, the review verdict and the merge facts; a
// field the forge did not report is left out of the row.
func (s *Store) AuditForgeEvent(ctx context.Context, provider string, ev ForgeEventAudit) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	detail := map[string]any{"repo": ev.Repo, "pr": ev.PR, "branch": ev.Branch}
	for key, value := range map[string]string{
		"actor": ev.Actor, "review": ev.Review, "head_sha": ev.HeadSHA,
		"merge_commit_sha": ev.MergeCommitSHA, "merged_by": ev.MergedBy,
	} {
		if value != "" {
			detail[key] = value
		}
	}
	if ev.MergedAt != nil {
		detail["merged_at"] = ev.MergedAt.UTC().Format(time.RFC3339)
	}
	if err := audit(ctx, tx, "webhook:"+provider, "forge."+ev.Kind, nil, detail); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ForgeEventAudit is one normalized forge event as the audit log records it.
// Empty strings and a nil MergedAt are facts the forge did not report.
type ForgeEventAudit struct {
	Kind           string
	Repo           string
	Branch         string
	PR             int
	Actor          string
	Review         string
	HeadSHA        string
	MergeCommitSHA string
	MergedBy       string
	MergedAt       *time.Time
}

// WorkItem reads one item by id — what the shift engine needs to know where
// to publish: the Work Target names the repository, the provider names the
// tracker to write back to.
func (s *Store) WorkItem(ctx context.Context, id int64) (work.WorkItem, error) {
	var it work.WorkItem
	var t work.Target
	var choices storedChoices
	err := s.pool.QueryRow(ctx, `
		SELECT provider, external_id, revision, team, state, origin, priority, title, description, url,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule, route_hint,
			COALESCE(source_work_item_id::text, ''), source_branch, source_pr, kind, COALESCE(harness_requested, ''),
			COALESCE(version_of::text, ''), role_choices, role_instructions, `+ownWorkActive("work_items.id")+`, silent
		FROM work_items WHERE id = $1`, id).
		Scan(&it.Provider, &it.ExternalID, &it.Revision, &it.Team, &it.State, &it.Origin,
			&it.Priority, &it.Title, &it.Description, &it.URL,
			&it.ExternalScope, &t.Forge, &t.Owner, &t.Repo, &t.BaseBranch, &it.RouteRule, &it.RouteHint,
			&it.SourceWorkItemID, &it.SourceBranch, &it.SourcePR, &it.Kind, &it.Harness, &it.VersionOf, &choices.choices, &choices.instructions, &it.OwnWork, &it.Silent)
	if err != nil {
		return work.WorkItem{}, err
	}
	if it.RoleChoices, err = choices.decode(); err != nil {
		return work.WorkItem{}, err
	}
	it.ID = fmt.Sprint(id)
	if t.Resolved() {
		it.Target = &t
	}
	return it, nil
}

// SettleItem moves a Work Item to its post-Shift state, with the reason on
// the audit row. This is the shift engine's transition: for Shift runs
// ReportOutcome leaves the item alone, and the engine moves it exactly once —
// at close, at a terminal stuck, or when the pool runs dry (R4: the reason
// travels with it).
//
// A failed outcome still respects the retry threshold, so a Shift that ends
// in failure re-queues and stales exactly like a legacy run (R5).
//
// A withdrawn item is left withdrawn: the withdrawal closed its Shift, and a
// late evaluator must not settle it back into the queue.
//
// Returns the state actually written, which is not always the one asked for:
// queued coerces to stale at the attempt cap. The caller needs the difference
// — "failed, retrying" is not terminal and must not notify the tracker, while
// "failed, gave up" is and must. The audit row records the effective state for
// the same reason: it used to claim work_item.queued for a row that went stale.
func (s *Store) SettleItem(ctx context.Context, workItemID int64, next work.State, reason string) (work.State, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	settled, err := settleItemTx(ctx, tx, workItemID, next, reason)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return settled, nil
}

func settleItemTx(ctx context.Context, tx pgx.Tx, workItemID int64, next work.State, reason string) (work.State, error) {
	withdrawn, err := lockItemToSettle(ctx, tx, workItemID)
	if err != nil {
		return "", err
	}
	if withdrawn {
		return work.StateWithdrawn, nil
	}

	var written string
	if next == work.StateQueued {
		if err := tx.QueryRow(ctx, `
			UPDATE work_items
			SET state = CASE WHEN attempts >= $2 THEN 'stale' ELSE 'queued' END, updated_at = now()
			WHERE id = $1
			RETURNING state`, workItemID, MaxAttempts).Scan(&written); err != nil {
			return "", err
		}
	} else if err := tx.QueryRow(ctx,
		`UPDATE work_items SET state = $2, updated_at = now() WHERE id = $1 RETURNING state`,
		workItemID, string(next)).Scan(&written); err != nil {
		return "", err
	}
	if err := audit(ctx, tx, "ploegd:shift-engine", "work_item."+written, &workItemID,
		map[string]any{"reason": reason}); err != nil {
		return "", err
	}
	return work.State(written), nil
}

// settleItemAfterInfraFailureTx re-queues a Work Item whose Run failed without
// saying anything about the work: the attempt its claim charged is refunded,
// the failure counts against MaxInfraFailures and the item waits out a backoff
// before its next Shift (R5, ADR-0021).
func settleItemAfterInfraFailureTx(ctx context.Context, tx pgx.Tx, workItemID int64, reason string) (work.State, error) {
	withdrawn, err := lockItemToSettle(ctx, tx, workItemID)
	if err != nil {
		return "", err
	}
	if withdrawn {
		return work.StateWithdrawn, nil
	}
	written, infraFailures, err := requeueAfterInfraFailure(ctx, tx, workItemID)
	if errors.Is(err, pgx.ErrNoRows) {
		return settleItemTx(ctx, tx, workItemID, work.StateQueued, reason)
	}
	if err != nil {
		return "", err
	}
	if err := audit(ctx, tx, "ploegd:shift-engine", "work_item."+written, &workItemID,
		map[string]any{"reason": reason, "infra_failures": infraFailures}); err != nil {
		return "", err
	}
	return work.State(written), nil
}

func lockItemToSettle(ctx context.Context, tx pgx.Tx, workItemID int64) (withdrawn bool, err error) {
	var operatorOwned bool
	var current string
	if err := tx.QueryRow(ctx, `SELECT operator_owned, state FROM work_items WHERE id=$1 FOR UPDATE`, workItemID).Scan(&operatorOwned, &current); err != nil {
		return false, err
	}
	if operatorOwned {
		return false, ErrExecutionConflict
	}
	return work.State(current) == work.StateWithdrawn, nil
}

// ExpireLeases releases every overdue lease: the run is recorded as failed
// (reason lease_expired) and the item re-queues or goes stale per the retry
// threshold — the crash-safety mechanic (R2/R5). Returns expired lease info
// including run tokens so callers can perform post-expiry cleanup (e.g.
// LiteLLM key revoke).
//
// Shift leases (shift_id set) are deliberately excluded: a Shift writer's
// liveness is its Run's expires_at, reclaimed by ExpireRuns — which also
// drops the lease — and its Work Item belongs to the shift engine. Processing
// it here would bounce the item back to 'queued' mid-Shift and charge the
// infra-failure backoff for a lifecycle this sweep does not own.
func (s *Store) ExpireLeases(ctx context.Context) ([]ExpiredLease, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	rows, err := tx.Query(ctx,
		`DELETE FROM leases WHERE expires_at < now() AND shift_id IS NULL
		 RETURNING work_item_id, team, run_token`)
	if err != nil {
		return nil, err
	}
	var exp []ExpiredLease
	for rows.Next() {
		var e ExpiredLease
		if err := rows.Scan(&e.WorkItemID, &e.Team, &e.RunToken); err != nil {
			return nil, err
		}
		exp = append(exp, e)
	}
	if rows.Err() != nil {
		return nil, rows.Err()
	}

	for i := range exp {
		e := &exp[i]
		// state = 'finished' matters as much as finished_at: it closes the
		// advance-once CAS in ReportOutcome so a swept run cannot report, and
		// it releases the run's budget authorization, which is summed over
		// running rows only (ADR-0012).
		if _, err := tx.Exec(ctx, `
			UPDATE agent_runs SET state = 'finished', finished_at = now(), outcome = 'failed',
			    summary = 'lease expired', failure_reason = 'lease_lost'
			WHERE run_token = $1 AND finished_at IS NULL`, e.RunToken); err != nil {
			return nil, err
		}
		// Infra failure: lease expired without a reported outcome — refund the
		// attempt that Claim already charged and apply the infra-failure backoff.
		// Agent failures (reported outcomes) go through ReportOutcome instead.
		newState, infraFailures, err := requeueAfterInfraFailure(ctx, tx, e.WorkItemID)
		if err != nil {
			return nil, err
		}
		e.InfraFailures = infraFailures
		action := "lease.expired"
		if newState == "stale" {
			action = "infra_cap"
		}
		if err := audit(ctx, tx, "ploegd:sweeper", action, &e.WorkItemID,
			map[string]any{"team": e.Team, "infra_failures": e.InfraFailures}); err != nil {
			return nil, err
		}
	}
	return exp, tx.Commit(ctx)
}

func requeueAfterInfraFailure(ctx context.Context, q queryRower, workItemID int64) (state string, infraFailures int, err error) {
	err = q.QueryRow(ctx, `
		UPDATE work_items
		SET state = CASE WHEN infra_failures + 1 >= $2 THEN 'stale' ELSE 'queued' END,
		    attempts = GREATEST(attempts - 1, 0),
		    infra_failures = infra_failures + 1,
		    next_eligible_at = CASE
			WHEN infra_failures + 1 >= $2 THEN NULL
			ELSE now() + (CASE infra_failures
			    WHEN 0 THEN INTERVAL '1 minute'
			    WHEN 1 THEN INTERVAL '5 minutes'
			    WHEN 2 THEN INTERVAL '15 minutes'
			    ELSE INTERVAL '60 minutes'
			END)
		    END,
		    updated_at = now()
		WHERE id = $1 AND state = 'active'
		RETURNING state, infra_failures`,
		workItemID, MaxInfraFailures).Scan(&state, &infraFailures)
	return state, infraFailures, err
}

// QueueSnapshot lists a team's queue (and everything else non-done) for
// operator visibility — deliberately not a board.
func (s *Store) QueueSnapshot(ctx context.Context, team string) ([]work.WorkItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, provider, external_id, revision, team, state, origin, priority, title, description, url, created_at, updated_at,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule
		FROM work_items
		WHERE team = $1 AND state <> 'done'
		ORDER BY priority DESC, created_at`, team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []work.WorkItem
	for rows.Next() {
		var it work.WorkItem
		var id int64
		var t work.Target
		if err := rows.Scan(&id, &it.Provider, &it.ExternalID, &it.Revision, &it.Team, &it.State,
			&it.Origin, &it.Priority, &it.Title, &it.Description, &it.URL, &it.CreatedAt, &it.UpdatedAt,
			&it.ExternalScope, &t.Forge, &t.Owner, &t.Repo, &t.BaseBranch, &it.RouteRule); err != nil {
			return nil, err
		}
		it.ID = fmt.Sprint(id)
		if t.Resolved() {
			it.Target = &t
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func newToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
