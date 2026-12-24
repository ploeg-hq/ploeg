package store

import (
	"context"
	"strings"
	"time"
)

// LatestForgeEvents returns when Ploeg last recorded a forge webhook event
// for each repository since the given time, keyed by ForgeEventKey. A
// repository whose forge sent nothing in that window is absent.
func (s *Store) LatestForgeEvents(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT substr(actor, length('webhook:') + 1), lower(detail->>'repo'), max(at)
		FROM audit_log
		WHERE action LIKE 'forge.%' AND actor LIKE 'webhook:%' AND at >= $1
			AND COALESCE(detail->>'repo', '') <> ''
		GROUP BY 1, 2`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var forge, repo string
		var at time.Time
		if err := rows.Scan(&forge, &repo, &at); err != nil {
			return nil, err
		}
		out[ForgeEventKey(forge, repo)] = at.UTC()
	}
	return out, rows.Err()
}

// ForgeEventKey names one repository on one forge in LatestForgeEvents.
func ForgeEventKey(forge, repo string) string {
	return forge + "\x00" + strings.ToLower(repo)
}

// PullRequestSettledDuringShift is the number of the pull request from the
// Shift's branch that a forge webhook last reported merged or closed since the
// Shift opened, and zero when none did.
func (s *Store) PullRequestSettledDuringShift(ctx context.Context, shiftID int64) (int, error) {
	var number int
	err := s.pool.QueryRow(ctx, `SELECT COALESCE((
		SELECT (a.detail->>'pr')::int FROM shifts sh
		JOIN work_items w ON w.id = sh.work_item_id
		JOIN audit_log a ON a.action LIKE 'forge.%' AND a.at >= sh.opened_at
		WHERE sh.id = $1 AND a.action IN ('forge.pr_merged', 'forge.pr_closed')
		  AND a.detail->>'branch' = sh.branch
		  AND lower(a.detail->>'repo') = lower(w.target_owner || '/' || w.target_repo)
		ORDER BY a.id DESC LIMIT 1), 0)`, shiftID).Scan(&number)
	return number, err
}
