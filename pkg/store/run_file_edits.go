package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// RecordFileEdits keeps how a running writing Run changed files that another
// Run changes too (ADR-0220), without credentials Ploeg recognizes. An empty
// patch forgets the file. A Run keeps at most work.MaxFileEdits.
func (s *Store) RecordFileEdits(ctx context.Context, runToken string, edits []work.FileEdit) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var runID int64
	err = tx.QueryRow(ctx, `SELECT id FROM agent_runs WHERE run_token = $1 AND state = 'running' AND writes FOR UPDATE`, runToken).Scan(&runID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnknownRun
	}
	if err != nil {
		return err
	}
	for _, e := range edits {
		if _, err := tx.Exec(ctx, `DELETE FROM run_file_edits WHERE run_id = $1 AND path = $2`, runID, e.Path); err != nil {
			return err
		}
		patch := clipRunes(readable(e.Patch), work.MaxPatchRunes)
		if patch == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO run_file_edits (run_id, path, patch)
			SELECT $1, $2, $3 WHERE (SELECT count(*) FROM run_file_edits WHERE run_id = $1) < $4`,
			runID, e.Path, patch, work.MaxFileEdits); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SweepFileEdits forgets the edits of Shifts that are closed, because Ploeg
// keeps no contents of a repository longer than another Run may need them.
func (s *Store) SweepFileEdits(ctx context.Context) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM run_file_edits e USING agent_runs r JOIN shifts sh ON sh.id = r.shift_id
		WHERE r.id = e.run_id AND sh.closed_at IS NOT NULL`)
	return int(tag.RowsAffected()), err
}

// FileEditsOfShift are the edits the newest writing Run of a Shift showed, by
// path.
func (s *Store) FileEditsOfShift(ctx context.Context, shiftID string) ([]work.FileEdit, error) {
	rows, err := s.pool.Query(ctx, `SELECT path, patch FROM run_file_edits
		WHERE run_id = (SELECT max(id) FROM agent_runs WHERE shift_id::text = $1 AND writes) ORDER BY path`, shiftID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (work.FileEdit, error) {
		var e work.FileEdit
		err := row.Scan(&e.Path, &e.Patch)
		return e, err
	})
}
