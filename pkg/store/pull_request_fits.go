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
func recordFit(ctx context.Context, tx pgx.Tx, workItemID int64, d *harness.Delivery) error {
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
	_, err = tx.Exec(ctx, `INSERT INTO pull_request_fits (work_item_id, number, head_sha, beside, untried)
		SELECT `+repairedItemSQL("w")+`, $2, $3, $4::jsonb, $5 FROM work_items w WHERE w.id = $1
		ON CONFLICT (work_item_id) DO UPDATE SET number = EXCLUDED.number, head_sha = EXCLUDED.head_sha,
			beside = EXCLUDED.beside, untried = EXCLUDED.untried, checked_at = now()`,
		workItemID, d.Number, d.Head, beside, d.Fit.Untried)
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
const operatorFitJSON = `(SELECT jsonb_build_object('headSha', f.head_sha, 'checkedAt', f.checked_at, 'beside', f.beside, 'untried', f.untried)
	FROM pull_request_fits f WHERE f.work_item_id = i.id AND NOT EXISTS (
		SELECT 1 FROM pull_requests p WHERE p.work_item_id = i.id AND p.updated_at > f.checked_at
			AND (p.number > f.number OR p.number = f.number AND (p.head_sha <> f.head_sha OR p.state IN ('merged', 'closed')))))`
