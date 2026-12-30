package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// repairedItemSQL is the Work Item whose pull request alias works on: the
// source of a Follow-Up that repairs one, and alias itself otherwise. A Work
// Item a Run created has a source too, but a pull request of its own.
func repairedItemSQL(alias string) string {
	return `CASE WHEN ` + alias + `.source_run_id IS NULL THEN COALESCE(` + alias + `.source_work_item_id, ` + alias + `.id) ELSE ` + alias + `.id END`
}

// OpenBranchOwner is the Work Item whose Shift works on a branch. SameTask says
// that it is the asking Work Item itself, a repair of it, or another version of
// its task (ADR-0215).
type OpenBranchOwner struct {
	Provider   string
	ExternalID string
	SameTask   bool
}

// OwnersOfBranches looks up which of branches belong to a Work Item in the
// repository of workItemID, by the branch its Shifts recorded. A branch no
// Shift worked on is absent.
func (s *Store) OwnersOfBranches(ctx context.Context, workItemID int64, branches []string) (map[string]OpenBranchOwner, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (sh.branch) sh.branch, owner.provider, owner.external_id,
			COALESCE(owner.version_of, owner.id) = COALESCE(mine.version_of, mine.id)
		FROM work_items me JOIN work_items mine ON mine.id = `+repairedItemSQL("me")+`
		JOIN work_items w ON w.target_forge = me.target_forge AND lower(w.target_owner) = lower(me.target_owner) AND lower(w.target_repo) = lower(me.target_repo)
		JOIN work_items owner ON owner.id = `+repairedItemSQL("w")+`
		JOIN shifts sh ON sh.work_item_id = w.id
		WHERE me.id = $1 AND me.target_repo <> '' AND sh.branch = ANY($2)
		ORDER BY sh.branch, sh.id DESC`, workItemID, branches)
	if err != nil {
		return nil, err
	}
	owners := map[string]OpenBranchOwner{}
	var branch string
	var o OpenBranchOwner
	_, err = pgx.ForEachRow(rows, []any{&branch, &o.Provider, &o.ExternalID, &o.SameTask}, func() error {
		owners[branch] = o
		return nil
	})
	return owners, err
}

// recordFit keeps what a writing Run's delivery was tried with. A delivery that
// was not tried drops what an earlier head was tried with.
func recordFit(ctx context.Context, tx pgx.Tx, team string, workItemID int64, d *harness.Delivery) error {
	if d == nil || d.Number <= 0 || d.Head == "" {
		return nil
	}
	if d.Fit == nil {
		_, err := tx.Exec(ctx, `DELETE FROM pull_request_fits WHERE head_sha <> $2
			AND work_item_id = (SELECT `+repairedItemSQL("w")+` FROM work_items w WHERE w.id = $1)`, workItemID, d.Head)
		return err
	}
	beside, err := json.Marshal(append([]work.PullRequestBeside{}, d.Fit.Beside...))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pull_request_fits (work_item_id, number, head_sha, beside, untried, asked)
		SELECT `+repairedItemSQL("w")+`, $2, $3, $4::jsonb, $5, $6 FROM work_items w WHERE w.id = $1
		ON CONFLICT (work_item_id) DO UPDATE SET number = EXCLUDED.number, head_sha = EXCLUDED.head_sha,
			beside = EXCLUDED.beside, untried = EXCLUDED.untried, asked = EXCLUDED.asked, checked_at = now()`,
		workItemID, d.Number, d.Head, beside, d.Fit.Untried, append([]int{}, d.Fit.Asked...)); err != nil {
		return err
	}
	result := d.Fit.Result()
	if !result.MetOpenWork() {
		return nil
	}
	return audit(ctx, tx, "team:"+team, FitTriedAction, &workItemID, map[string]any{
		"number": d.Number, "head_sha": d.Head, "reason": result, "untried": d.Fit.Untried, "asked": d.Fit.Asked,
		"conflicting": conflictingNumbers(*d.Fit)})
}

// FitTriedAction is the audit action of a delivery that shared a file with
// another open pull request, or did until its agent changed its own work. Its
// reason is the work.FitResult.
const FitTriedAction = "pull_request.fit_tried"

func conflictingNumbers(fit work.Fit) []int {
	numbers := []int{}
	for _, b := range fit.Conflicting() {
		numbers = append(numbers, b.Number)
	}
	return numbers
}

// fitResultSQL is work.Fit.Result over the delivery a Run r reported.
const fitResultSQL = `CASE
	WHEN jsonb_path_exists(r.delivery, '$.fit.beside[*].conflicts[*] ? (@ != null)') THEN
		CASE WHEN jsonb_path_exists(r.delivery, '$.fit.asked[*] ? (@ > 0)') THEN 'conflicts_after_turn' ELSE 'conflicts' END
	WHEN jsonb_path_exists(r.delivery, '$.fit.asked[*] ? (@ > 0)') THEN 'fits_after_turn'
	WHEN jsonb_path_exists(r.delivery, '$.fit.beside[*].number') THEN 'fits'
	WHEN jsonb_path_exists(r.delivery, '$.fit.untried ? (@ > 0)') THEN 'unknown'
	ELSE 'alone' END`

// triedRunSQL selects the finished Runs r whose delivery was merged on trial.
const triedRunSQL = `r.state = 'finished' AND jsonb_typeof(r.delivery->'fit') = 'object'`

// conflictedSQL selects the audit rows a of a pull request that its forge
// began to report as in conflict with the base branch.
const conflictedSQL = `a.action = 'pull_request.conflicted'`

// OperatorFitCounts counts what came of merging pull requests on trial with
// the others open (ADR-0226), for the deliveries inside the summary window.
// Tried is all of them, those that shared no file included.
// ConflictedInReview counts how often a pull request came to conflict with its
// base branch after its delivery, for every Team.
type OperatorFitCounts struct {
	Tried              int64 `json:"tried"`
	Fits               int64 `json:"fits"`
	FitsAfterTurn      int64 `json:"fitsAfterTurn"`
	Conflicts          int64 `json:"conflicts"`
	ConflictsAfterTurn int64 `json:"conflictsAfterTurn"`
	ConflictedInReview int64 `json:"conflictedInReview"`
}

func (c *OperatorFitCounts) add(other OperatorFitCounts) {
	c.Tried += other.Tried
	c.Fits += other.Fits
	c.FitsAfterTurn += other.FitsAfterTurn
	c.Conflicts += other.Conflicts
	c.ConflictsAfterTurn += other.ConflictsAfterTurn
	c.ConflictedInReview += other.ConflictedInReview
}

func (c *OperatorFitCounts) count(result work.FitResult, n int64) {
	c.Tried += n
	switch result {
	case work.FitFits:
		c.Fits += n
	case work.FitFitsAfterTurn:
		c.FitsAfterTurn += n
	case work.FitConflicts:
		c.Conflicts += n
	case work.FitConflictsAfterTurn:
		c.ConflictsAfterTurn += n
	}
}

// PullRequestFitKey labels one ploeg_pull_request_fits_total series.
type PullRequestFitKey struct {
	Team, Role string
	Result     work.FitResult
}

func pullRequestFits(ctx context.Context, tx pgx.Tx, into map[PullRequestFitKey]int) error {
	rows, err := tx.Query(ctx, `SELECT r.team, COALESCE(r.role, ''), `+fitResultSQL+`, count(*)
		FROM agent_runs r WHERE `+triedRunSQL+` GROUP BY 1, 2, 3`)
	if err != nil {
		return err
	}
	var k PullRequestFitKey
	var n int
	_, err = pgx.ForEachRow(rows, []any{&k.Team, &k.Role, &k.Result, &n}, func() error {
		for _, result := range work.FitResults() {
			into[PullRequestFitKey{k.Team, k.Role, result}] += 0
		}
		into[k] += n
		return nil
	})
	return err
}

func pullRequestConflicts(ctx context.Context, tx pgx.Tx, into map[string]int) error {
	rows, err := tx.Query(ctx, `SELECT i.team, count(*) FROM audit_log a JOIN work_items i ON i.id = a.work_item_id
		WHERE `+conflictedSQL+` GROUP BY 1`)
	if err != nil {
		return err
	}
	var team string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&team, &n}, func() error {
		into[team] = n
		return nil
	})
	return err
}

// fitSettles is how long a fit stands before a pull request beside it can be
// found moved: a forge may list an older head for a moment after a push.
const fitSettles = 2 * time.Minute

// KeepFits re-reads the stored fits of workItemIDs against the pull requests
// that are open now: open maps a number to its head commit. A pull request that
// is no longer open is left out of the fit; one that moved since is counted as
// untried, because nothing is known of its new head.
func (s *Store) KeepFits(ctx context.Context, workItemIDs []int64, open map[int]string) error {
	return s.changeFits(ctx, workItemIDs, fitSettles, func(fit *work.Fit) bool {
		var kept []work.PullRequestBeside
		for _, b := range fit.Beside {
			head, isOpen := open[b.Number]
			switch {
			case !isOpen:
			case head != b.Head:
				fit.Untried++
			default:
				kept = append(kept, b)
			}
		}
		changed := len(kept) != len(fit.Beside)
		fit.Beside = kept
		return changed
	})
}

// LeaveOutOfFits takes a pull request that was merged or closed out of the
// stored fits of workItemIDs.
func (s *Store) LeaveOutOfFits(ctx context.Context, workItemIDs []int64, number int) error {
	return s.changeFits(ctx, workItemIDs, 0, func(fit *work.Fit) bool {
		for i, b := range fit.Beside {
			if b.Number == number {
				fit.Beside = append(fit.Beside[:i:i], fit.Beside[i+1:]...)
				return true
			}
		}
		return false
	})
}

func (s *Store) changeFits(ctx context.Context, workItemIDs []int64, atLeast time.Duration, change func(*work.Fit) bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	rows, err := tx.Query(ctx, `SELECT work_item_id, beside, untried FROM pull_request_fits
		WHERE work_item_id = ANY($1) AND beside <> '[]' AND checked_at <= now() - make_interval(secs => $2)
		ORDER BY work_item_id FOR UPDATE`, workItemIDs, atLeast.Seconds())
	if err != nil {
		return err
	}
	changed := map[int64]work.Fit{}
	var id int64
	var beside []byte
	var untried int
	if _, err := pgx.ForEachRow(rows, []any{&id, &beside, &untried}, func() error {
		fit := work.Fit{Untried: untried}
		if err := json.Unmarshal(beside, &fit.Beside); err != nil {
			return err
		}
		if change(&fit) {
			changed[id] = fit
		}
		return nil
	}); err != nil {
		return err
	}
	for id, fit := range changed {
		beside, err := json.Marshal(append([]work.PullRequestBeside{}, fit.Beside...))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE pull_request_fits SET beside = $2::jsonb, untried = $3 WHERE work_item_id = $1`, id, beside, fit.Untried); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// FittedBeside lists which of workItemIDs have a stored fit that names another
// pull request.
func (s *Store) FittedBeside(ctx context.Context, workItemIDs []int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT work_item_id FROM pull_request_fits WHERE work_item_id = ANY($1) AND beside <> '[]'`, workItemIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// operatorFitJSON is the fit of a Work Item's pull request, and null when it
// was never tried or the pull request moved since. A newer row of
// pull_requests decides whether it moved; an older one may not have heard of
// the delivery yet.
const operatorFitJSON = `(SELECT jsonb_build_object('headSha', f.head_sha, 'checkedAt', f.checked_at, 'beside', f.beside, 'untried', f.untried, 'asked', f.asked)
	FROM pull_request_fits f WHERE f.work_item_id = i.id AND NOT EXISTS (
		SELECT 1 FROM pull_requests p WHERE p.work_item_id = i.id AND p.updated_at > f.checked_at
			AND (p.number > f.number OR p.number = f.number AND (p.head_sha <> f.head_sha OR p.state IN ('merged', 'closed')))))`
