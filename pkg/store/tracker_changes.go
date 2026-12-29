package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// TrackedWorkItem returns the Work Item mirrored from a tracker item, or
// ErrWorkItemNotFound.
func (s *Store) TrackedWorkItem(ctx context.Context, provider, externalID string) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT id FROM work_items WHERE provider = $1 AND external_id = $2`, provider, externalID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrWorkItemNotFound
	}
	return id, err
}

// FollowsTracker reports whether an edit of a tracker item still reaches
// its Work Item: one exists, the tracker owns it, and it is neither done nor
// withdrawn.
func (s *Store) FollowsTracker(ctx context.Context, provider, externalID string) (bool, error) {
	var follows bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM work_items
		WHERE provider = $1 AND external_id = $2 AND NOT operator_owned AND state NOT IN ('done', 'withdrawn'))`,
		provider, externalID).Scan(&follows)
	return follows, err
}

// RefreshFromTracker stores the title and description a person gave a
// tracker item after Ploeg took it in, and reports whether either changed. The
// revision moves only with them, so a status, priority or assignee change
// never tells a running agent that its task changed. A changed priority is
// stored too and decides which pending Run is claimed next. State, Team and
// Work Target stay as they are.
func (s *Store) RefreshFromTracker(ctx context.Context, item work.WorkItem) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var id int64
	var state string
	if _, err := tx.Exec(ctx, `UPDATE work_items SET priority = $3, updated_at = now()
		WHERE provider = $1 AND external_id = $2 AND NOT operator_owned AND state NOT IN ('done', 'withdrawn')
		  AND priority <> $3`, item.Provider, item.ExternalID, item.Priority); err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, `UPDATE work_items SET title = $3, description = $4, revision = $5, updated_at = now()
		WHERE provider = $1 AND external_id = $2 AND NOT operator_owned AND state NOT IN ('done', 'withdrawn')
		  AND (title, description) IS DISTINCT FROM ($3, $4)
		RETURNING id, state`,
		item.Provider, item.ExternalID, item.Title, item.Description, item.Revision).Scan(&id, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, tx.Commit(ctx)
	}
	if err != nil {
		return false, err
	}
	if err := refreshVersions(ctx, tx, id, item); err != nil {
		return false, err
	}
	if err := audit(ctx, tx, "webhook:"+item.Provider, "work_item.refreshed", &id, map[string]any{
		"external_id": item.ExternalID, "title": item.Title, "state": state}); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
