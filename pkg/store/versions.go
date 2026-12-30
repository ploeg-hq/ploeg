package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// MaxVersions is how many versions a task has at most, the first included
// (ADR-0215).
const MaxVersions = 6

// CloseReasonAnotherVersionMerged is recorded when Ploeg withdraws a version
// because a person merged another version of the same task (ADR-0215).
const CloseReasonAnotherVersionMerged = "another_version_merged"

var (
	// ErrVersionSourceNotFound reports an admission that names no Work Item
	// it can be a version of.
	ErrVersionSourceNotFound = errors.New("there is no such work item to make a version of")
	// ErrVersionMismatch reports an admission for another Team or Work
	// Target than the Work Item it names.
	ErrVersionMismatch = errors.New("a version has the team and the target of the work item it is a version of")
	// ErrVersionLimit reports a task that already has MaxVersions versions.
	ErrVersionLimit = errors.New("the task has its maximum number of versions")
)

// familySQL is the first version of the task alias works on: itself, the Work
// Item it is a version of, or that of the work a Follow-Up repairs.
func familySQL(alias string) string {
	return `COALESCE(` + alias + `.version_of, (SELECT COALESCE(source.version_of, source.id) FROM work_items source WHERE source.id = ` +
		alias + `.source_work_item_id), ` + alias + `.id)`
}

func versionExternalID(first int64, harness string) string {
	return fmt.Sprintf("version-%d-%s", first, strings.ReplaceAll(harness, "/", "-"))
}

// ingestVersions keeps a version of a queued tracker item for every Harness
// its board names beside the first. requeued says that this assignment gave
// the item a fresh mandate, which its versions then get too. A version of a
// Harness the board no longer names stays as it is.
func ingestVersions(ctx context.Context, tx pgx.Tx, first int64, item work.WorkItem, requeued bool) error {
	var t work.Target
	if item.Target != nil {
		t = *item.Target
	}
	choices, err := encodeRoleChoices(item.RoleChoices)
	if err != nil {
		return err
	}
	for _, harness := range item.Versions {
		externalID := versionExternalID(first, harness)
		var id int64
		var state string
		var created bool
		if err := tx.QueryRow(ctx, `
			INSERT INTO work_items (provider, external_id, revision, team, state, origin, priority, title, description, url,
				external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule, route_hint,
				estimate_seconds, harness_requested, version_of, role_choices, role_instructions)
			VALUES ($1, $2, $3, $4, 'queued', $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
			ON CONFLICT (provider, external_id) DO UPDATE SET
				revision = EXCLUDED.revision, team = EXCLUDED.team, priority = EXCLUDED.priority,
				title = EXCLUDED.title, description = EXCLUDED.description, url = EXCLUDED.url,
				external_scope = EXCLUDED.external_scope,
				target_forge       = CASE WHEN work_items.state = 'active' THEN work_items.target_forge       ELSE EXCLUDED.target_forge       END,
				target_owner       = CASE WHEN work_items.state = 'active' THEN work_items.target_owner       ELSE EXCLUDED.target_owner       END,
				target_repo        = CASE WHEN work_items.state = 'active' THEN work_items.target_repo        ELSE EXCLUDED.target_repo        END,
				target_base_branch = CASE WHEN work_items.state = 'active' THEN work_items.target_base_branch ELSE EXCLUDED.target_base_branch END,
				role_choices       = CASE WHEN work_items.state = 'active' THEN work_items.role_choices       ELSE EXCLUDED.role_choices       END,
				role_instructions  = CASE WHEN work_items.state = 'active' THEN work_items.role_instructions  ELSE EXCLUDED.role_instructions  END,
				updated_at = now()
			RETURNING id, state, xmax = 0`,
			work.ProviderPloeg, externalID, item.Revision, item.Team, string(work.OriginAssignment), item.Priority,
			item.Title, item.Description, item.URL, item.ExternalScope, t.Forge, t.Owner, t.Repo, t.BaseBranch,
			item.RouteRule, item.RouteHint, trackerEstimate(item), harness, first, choices.choices, choices.instructions).Scan(&id, &state, &created); err != nil {
			return err
		}
		queued := created
		if !created && requeued {
			moved, err := requeueTx(ctx, tx, id, assignmentRestartStates)
			if err != nil {
				return err
			}
			queued = moved
		}
		if !queued {
			continue
		}
		if err := audit(ctx, tx, "webhook:"+item.Provider, "work_item.queued", &id, map[string]any{
			"external_id": externalID, "team": item.Team, "title": item.Title, "state": string(work.StateQueued),
			"harness": harness, "version_of": first}); err != nil {
			return err
		}
	}
	return nil
}

// refreshVersions gives the versions of an edited tracker item its new words.
func refreshVersions(ctx context.Context, tx pgx.Tx, first int64, item work.WorkItem) error {
	_, err := tx.Exec(ctx, `UPDATE work_items SET title = $2, description = $3, revision = $4, updated_at = now()
		WHERE version_of = $1 AND provider = $5 AND state NOT IN ('done', 'withdrawn')`,
		first, item.Title, item.Description, item.Revision, work.ProviderPloeg)
	return err
}

// firstVersionFor resolves the Work Item an admission names to the first
// version of its task, and refuses one the admission cannot be a version of.
// It locks that Work Item, so two admissions cannot pass the limit together.
func firstVersionFor(ctx context.Context, tx pgx.Tx, named, team string, target work.Target) (int64, error) {
	id, err := strconv.ParseInt(named, 10, 64)
	if err != nil {
		return 0, ErrVersionSourceNotFound
	}
	var first int64
	err = tx.QueryRow(ctx, `SELECT COALESCE(version_of, id) FROM work_items
		WHERE id = $1 AND NOT operator_owned AND kind = $2 AND source_work_item_id IS NULL`, id, string(work.KindChange)).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrVersionSourceNotFound
	}
	if err != nil {
		return 0, err
	}
	var firstTeam string
	var t work.Target
	if err := tx.QueryRow(ctx, `SELECT team, target_forge, target_owner, target_repo, target_base_branch FROM work_items WHERE id = $1 FOR UPDATE`,
		first).Scan(&firstTeam, &t.Forge, &t.Owner, &t.Repo, &t.BaseBranch); err != nil {
		return 0, err
	}
	if firstTeam != team || !sameDestination(t, target) {
		return 0, ErrVersionMismatch
	}
	var versions int
	if err := tx.QueryRow(ctx, `SELECT 1 + count(*) FROM work_items WHERE version_of = $1`, first).Scan(&versions); err != nil {
		return 0, err
	}
	if versions >= MaxVersions {
		return 0, ErrVersionLimit
	}
	return first, nil
}

// sameDestination reports whether two Work Targets name one repository and
// base branch. An empty forge or base branch is the default, which a tracker
// route may leave out where a registered target names it.
func sameDestination(a, b work.Target) bool {
	sameOrDefault := func(x, y string) bool { return x == y || x == "" || y == "" }
	return strings.EqualFold(a.Owner+"/"+a.Repo, b.Owner+"/"+b.Repo) && sameOrDefault(a.Forge, b.Forge) && sameOrDefault(a.BaseBranch, b.BaseBranch)
}

// FirstVersionWaits reports whether the first version of a version's task has
// yet to pass the checks before a first Shift. Its versions wait for the same
// tracker dependencies and the same answer, which Ploeg asks for once.
func (s *Store) FirstVersionWaits(ctx context.Context, versionID int64) (bool, error) {
	var waits bool
	err := s.pool.QueryRow(ctx, `SELECT first.state IN ('ingested', 'queued', 'needs_human')
			AND NOT first.operator_owned AND NOT EXISTS (SELECT 1 FROM shifts WHERE work_item_id = first.id)
		FROM work_items version JOIN work_items first ON first.id = version.version_of WHERE version.id = $1`, versionID).Scan(&waits)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return waits, err
}

// UnfinishedVersions lists the versions of a Work Item that agents still work
// on or that wait for one, oldest first. It leaves out the first version.
func (s *Store) UnfinishedVersions(ctx context.Context, first int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM work_items
		WHERE version_of = $1 AND state IN ('ingested', 'queued', 'active') ORDER BY id`, first)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// OtherVersionStates lists the states of the other versions of a Work Item's
// task, the first one included. It is empty for a task with one version.
func (s *Store) OtherVersionStates(ctx context.Context, workItemID int64) ([]work.State, error) {
	rows, err := s.pool.Query(ctx, `SELECT other.state FROM work_items w
		JOIN work_items other ON (other.id = w.version_of OR other.version_of = COALESCE(w.version_of, w.id)) AND other.id <> w.id
		WHERE w.id = $1 ORDER BY other.id`, workItemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[work.State])
}

// SupersededVersion is a version nobody needs any more. ByID is the version
// that was merged or chosen instead, zero when the tracker task was closed or
// taken back.
type SupersededVersion struct {
	WorkItemID int64
	ByID       int64
	Reason     string
}

// newMandateSince is true when a person gave the Work Item to agents again
// after the moment that would make it superfluous.
const newMandateSince = `EXISTS (SELECT 1 FROM audit_log given WHERE given.work_item_id = other.id
	AND given.action IN ('work_item.queued', '` + AuditWorkItemRequeued + `', 'operator.work_item.admitted')
	AND given.actor NOT LIKE 'ploegd:%' AND given.at > decided.at)`

// SupersededVersions lists the open versions of every task that is decided:
// a person merged or chose another version, or closed or took back the tracker
// task the first version came from. A version a person started again
// afterwards is not listed (ADR-0215, ADR-0233).
func (s *Store) SupersededVersions(ctx context.Context) ([]SupersededVersion, error) {
	rows, err := s.pool.Query(ctx, `WITH other AS MATERIALIZED (
			SELECT w.id, w.version_of, COALESCE(w.version_of, w.id) AS family FROM work_items w
			WHERE w.state NOT IN ('done', 'withdrawn') AND NOT w.operator_owned
			  AND (w.version_of IS NOT NULL OR EXISTS (SELECT 1 FROM work_items v WHERE v.version_of = w.id)))
		SELECT DISTINCT ON (id) id, instead, reason FROM (
			SELECT other.id, decided.id AS instead, 1 AS rank, $1::text AS reason FROM other
			JOIN LATERAL (SELECT m.id, (SELECT max(a.at) FROM audit_log a WHERE a.work_item_id = m.id AND a.action = 'work_item.done') AS at
				FROM work_items m WHERE (m.id = other.family OR m.version_of = other.family) AND m.id <> other.id AND m.state = 'done'
				  AND EXISTS (SELECT 1 FROM pull_requests p WHERE p.work_item_id = m.id AND p.state = 'merged')) decided ON true
			WHERE NOT `+newMandateSince+`
			UNION ALL
			SELECT other.id, decided.id, 2, $4 FROM other
			JOIN LATERAL (SELECT c.id, c.chosen_at AS at FROM work_items c WHERE c.id = other.version_of AND c.chosen_at IS NOT NULL) decided ON true
			WHERE NOT `+newMandateSince+`
			UNION ALL
			SELECT other.id, 0, 3, decided.reason FROM other
			JOIN LATERAL (SELECT a.at, a.detail->>'reason' AS reason FROM work_items f JOIN audit_log a ON a.work_item_id = f.id AND a.action = 'work_item.withdrawn'
				WHERE f.id = other.version_of AND f.state = 'withdrawn' ORDER BY a.id DESC LIMIT 1) decided ON true
			WHERE decided.reason IN ($2, $3) AND NOT `+newMandateSince+`) superseded
		ORDER BY id, rank, instead DESC`, CloseReasonAnotherVersionMerged, CloseReasonWithdrawnClosed, CloseReasonWithdrawnUnassigned, CloseReasonAnotherVersionChosen)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[SupersededVersion])
}

// VersionSuperseded is what happened to the pull request of a version Ploeg
// withdrew because another one was merged, or Chosen. PullRequest is zero when
// it never opened one.
type VersionSuperseded struct {
	WorkItemID, ByID           int64
	Chosen                     bool
	Repository, PullRequestURL string
	PullRequest                int
	Closed                     bool
	Error                      string
}

// ActionVersionSuperseded is the audit action of a version whose pull request
// Ploeg closed, or tried to, because another version was merged or chosen.
const ActionVersionSuperseded = "work_item.version_superseded"

// RecordVersionSuperseded audits work_item.version_superseded.
func (s *Store) RecordVersionSuperseded(ctx context.Context, v VersionSuperseded) error {
	instead := "merged_work_item"
	if v.Chosen {
		instead = "chosen_work_item"
	}
	detail := map[string]any{instead: v.ByID, "repository": v.Repository, "closed": v.Closed}
	if v.PullRequest > 0 {
		detail["pull_request"] = v.PullRequest
		detail["pull_request_url"] = v.PullRequestURL
	}
	if v.Error != "" {
		detail["error"] = v.Error
	}
	return s.recordAudit(ctx, "ploegd:versions", ActionVersionSuperseded, v.WorkItemID, detail)
}

// HasVersions reports whether a Work Item is one of several versions people
// still compare. It is false for the version a person chose.
func (s *Store) HasVersions(ctx context.Context, workItemID int64) (bool, error) {
	var several bool
	err := s.pool.QueryRow(ctx, `SELECT version_of IS NOT NULL OR chosen_at IS NULL AND EXISTS (SELECT 1 FROM work_items v WHERE v.version_of = w.id)
		FROM work_items w WHERE w.id = $1`, workItemID).Scan(&several)
	return several, err
}

// OperatorVersion is one version of a task as the operator reads show it:
// the Harness it asks for, null for each Role's default, and its state.
type OperatorVersion struct {
	WorkItemID string  `json:"workItemId"`
	Harness    *string `json:"harness"`
	State      string  `json:"state"`
	// Roles are the choices that go before Harness for one Role each
	// (ADR-0216).
	Roles []OperatorRoleChoice `json:"roles"`
	// Trial is the consumer's id of the trial this version shows an agent
	// for (ADR-0224); null for a version a person asked for.
	Trial *string `json:"trial"`
	// ChosenAt and ChosenBy are when a person chose this version to go on
	// with, and who (ADR-0233); null for every other version.
	ChosenAt *time.Time `json:"chosenAt"`
	ChosenBy *string    `json:"chosenBy"`
}

func operatorVersions(ctx context.Context, tx pgx.Tx, id int64, teams []string) ([]OperatorVersion, error) {
	rows, err := tx.Query(ctx, `SELECT w.id::text, w.harness_requested, w.state, `+roleChoicesSQL("w.role_instructions", "w.role_choices")+`, w.trial, w.chosen_at, left(w.chosen_by, 256) FROM work_items me
		JOIN work_items w ON w.id = COALESCE(me.version_of, me.id) OR w.version_of = COALESCE(me.version_of, me.id)
		WHERE me.id = $1 AND ($2::text[] IS NULL OR w.team = ANY($2)) ORDER BY w.id`, id, teams)
	if err != nil {
		return nil, err
	}
	versions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[OperatorVersion])
	if err != nil || len(versions) < 2 {
		return []OperatorVersion{}, err
	}
	return versions, nil
}
