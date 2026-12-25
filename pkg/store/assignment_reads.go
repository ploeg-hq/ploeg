package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// AssignmentRead is the last list of a Scope's assigned open items ploegd
// read from its tracker, by external id.
type AssignmentRead struct {
	Assigned []string
	At       time.Time
}

// LastAssignmentRead returns the last recorded read of a Scope, and false
// when the Scope was never read.
func (s *Store) LastAssignmentRead(ctx context.Context, provider, scope string) (AssignmentRead, bool, error) {
	var read AssignmentRead
	err := s.pool.QueryRow(ctx, `SELECT assigned, read_at FROM tracker_assignment_reads WHERE provider = $1 AND scope_id = $2`,
		provider, scope).Scan(&read.Assigned, &read.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return AssignmentRead{}, false, nil
	}
	return read, err == nil, err
}

// RecordAssignmentRead replaces a Scope's recorded list. The time at is when
// the tracker was read: acting on a long list takes minutes, and what a person
// changes in them is newer than the list.
func (s *Store) RecordAssignmentRead(ctx context.Context, provider, scope string, assigned []string, at time.Time) error {
	if assigned == nil {
		assigned = []string{}
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO tracker_assignment_reads (provider, scope_id, assigned, read_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (provider, scope_id) DO UPDATE SET assigned = EXCLUDED.assigned, read_at = EXCLUDED.read_at`,
		provider, scope, assigned, at)
	return err
}

// UnreceivedItems returns which of externalIDs Ploeg holds no Work Item for
// and has not refused by routing since.
func (s *Store) UnreceivedItems(ctx context.Context, provider string, externalIDs []string, since time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT item FROM unnest($2::text[]) AS item
		WHERE NOT EXISTS (SELECT 1 FROM work_items w WHERE w.provider = $1 AND w.external_id = item)
		  AND NOT EXISTS (SELECT 1 FROM audit_log a
			WHERE a.action = 'work_item.route_refused' AND a.actor = 'webhook:' || $1
			  AND a.at >= $3 AND a.detail->>'external_id' = item)`,
		provider, externalIDs, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// WithdrawnItem is a tracker item whose Work Item was withdrawn, and when.
type WithdrawnItem struct {
	ExternalID string
	At         time.Time
}

// WithdrawnByUnassignment returns which of externalIDs have a Work Item that
// was withdrawn because its assignment ended, and that routing has not refused
// since. A tracker that lists such an item as assigned says it was handed over
// again. An item an operator cancelled is not among them: its assignment never
// ended.
func (s *Store) WithdrawnByUnassignment(ctx context.Context, provider string, externalIDs []string) ([]WithdrawnItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.external_id, w.updated_at FROM work_items w
		WHERE w.provider = $1 AND w.external_id = ANY($2) AND w.state = 'withdrawn'
		  AND $3 = (SELECT a.detail->>'reason' FROM audit_log a
			WHERE a.work_item_id = w.id AND a.action = 'work_item.withdrawn' ORDER BY a.id DESC LIMIT 1)
		  AND NOT EXISTS (SELECT 1 FROM audit_log a
			WHERE a.action = 'work_item.route_refused' AND a.actor = 'webhook:' || $1
			  AND a.at >= w.updated_at AND a.detail->>'external_id' = w.external_id)
		ORDER BY w.id`,
		provider, externalIDs, CloseReasonWithdrawnUnassigned)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[WithdrawnItem])
}

// LiveItem is a Work Item that agents work on or will.
type LiveItem struct {
	ID         int64
	ExternalID string
}

// LiveByAssignment returns which of externalIDs have a Work Item that waits or
// runs on the word of its assignment alone: not those an operator started
// again since, nor those a reviewer sent back.
func (s *Store) LiveByAssignment(ctx context.Context, provider string, externalIDs []string, since time.Time) ([]LiveItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, w.external_id FROM work_items w
		WHERE w.provider = $1 AND w.external_id = ANY($2) AND w.state IN ('ingested', 'queued', 'active')
		  AND NOT w.operator_owned AND w.review_requeues = 0
		  AND NOT EXISTS (SELECT 1 FROM audit_log a
			WHERE a.work_item_id = w.id AND a.action = 'work_item.requeued' AND a.at >= $3)
		ORDER BY w.id`,
		provider, externalIDs, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[LiveItem])
}
