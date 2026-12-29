package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// PullRequestFacts is what Ploeg learned about one pull request from a forge
// webhook or a forge read (ADR-0045). Empty strings and nil times are facts
// the forge did not report, and recording them never erases a known value.
type PullRequestFacts struct {
	// Forge is the forge dialect, as provider.ForgeProvider.Name returns it.
	Forge string
	// Repo is owner/name. A GitLab owner may itself contain slashes; the
	// last segment is the name.
	Repo   string
	Number int
	Branch string
	// WorkItemID names the Work Item when the caller knows it. Zero resolves
	// it from the newest Shift on Branch in Repo, and failing that from an
	// earlier record of the same pull request.
	WorkItemID int64
	// State is open, merged, closed or empty. A merged pull request stays
	// merged whatever is recorded after it.
	State          string
	HeadSHA        string
	MergeCommitSHA string
	MergedAt       *time.Time
	MergedBy       string
	ClosedAt       *time.Time
	// Additions, Deletions and ChangedFiles are the diff size (ADR-0046).
	// Nil keeps the stored figure; a known figure replaces it, since a push
	// changes the diff.
	Additions    *int
	Deletions    *int
	ChangedFiles *int
	// OpenedAt is the forge's creation time, Author the login that opened
	// the pull request and Draft whether it is a draft now (ADR-0058). Nil
	// and empty keep the stored value.
	OpenedAt *time.Time
	Author   string
	Draft    *bool
	// CI is the combined commit status read at CI.HeadSHA. Nil keeps the
	// stored one; a reading replaces it whole.
	CI *PullRequestCI
	// Review is set when the event was a submitted review.
	Review *PullRequestReview
}

// PullRequestCI is the combined commit status of a pull request's head when
// Ploeg read it. State is success, failure, pending or error.
type PullRequestCI struct {
	State      string
	Checks     []PullRequestCheck
	HeadSHA    string
	CapturedAt time.Time
}

// PullRequestCheck is one named check in a PullRequestCI.
type PullRequestCheck struct {
	Context string `json:"context"`
	State   string `json:"state"`
}

// PullRequestReview is one review a forge reported on a pull request. State
// is approved, changes_requested, commented or empty when the forge did not
// classify it.
type PullRequestReview struct {
	Reviewer string
	State    string
	HeadSHA  string
}

// RecordPullRequestFacts stores f against its Work Item. It reports false,
// and stores nothing, when the pull request belongs to no Ploeg Work Item.
func (s *Store) RecordPullRequestFacts(ctx context.Context, f PullRequestFacts) (bool, error) {
	owner, name, ok := splitRepo(f.Repo)
	if !ok || f.Number <= 0 || f.Forge == "" {
		return false, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	workItemID := f.WorkItemID
	var shiftID *int64
	switch {
	case workItemID != 0:
		err = tx.QueryRow(ctx, `SELECT id FROM shifts WHERE work_item_id = $1 ORDER BY id DESC LIMIT 1`, workItemID).Scan(&shiftID)
	case f.Branch != "":
		err = tx.QueryRow(ctx, `
			SELECT CASE WHEN i.source_run_id IS NULL THEN COALESCE(i.source_work_item_id, i.id) ELSE i.id END, sh.id
			FROM shifts sh JOIN work_items i ON i.id = sh.work_item_id
			WHERE sh.branch = $1 AND i.target_owner <> ''
			  AND i.target_owner || '/' || i.target_repo = $2
			ORDER BY sh.id DESC LIMIT 1`, f.Branch, f.Repo).Scan(&workItemID, &shiftID)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if workItemID == 0 {
		err := tx.QueryRow(ctx, `SELECT work_item_id FROM pull_requests
			WHERE forge = $1 AND repo_owner = $2 AND repo_name = $3 AND number = $4`,
			f.Forge, owner, name, f.Number).Scan(&workItemID)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}

	ci, err := ciColumns(f.CI)
	if err != nil {
		return false, err
	}
	var id int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO pull_requests (forge, repo_owner, repo_name, number, work_item_id, shift_id, branch,
			state, head_sha, merge_commit_sha, merged_at, merged_by, closed_at,
			additions, deletions, changed_files, ci_state, ci_checks, ci_head_sha, ci_captured_at, opened_at, author, draft)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF(left($7, 1024), ''), NULLIF($8, ''), NULLIF(left($9, 128), ''),
			NULLIF(left($10, 128), ''), $11, NULLIF(left($12, 256), ''), $13,
			$14, $15, $16, $17, $18, NULLIF(left($19, 128), ''), $20, $21, NULLIF(left($22, 256), ''), $23)
		ON CONFLICT (forge, repo_owner, repo_name, number) DO UPDATE SET
			opened_at = COALESCE(EXCLUDED.opened_at, pull_requests.opened_at),
			author = COALESCE(EXCLUDED.author, pull_requests.author),
			draft = COALESCE(EXCLUDED.draft, pull_requests.draft),
			additions = COALESCE(EXCLUDED.additions, pull_requests.additions),
			deletions = COALESCE(EXCLUDED.deletions, pull_requests.deletions),
			changed_files = COALESCE(EXCLUDED.changed_files, pull_requests.changed_files),
			ci_state = CASE WHEN EXCLUDED.ci_state IS NULL THEN pull_requests.ci_state ELSE EXCLUDED.ci_state END,
			ci_checks = CASE WHEN EXCLUDED.ci_state IS NULL THEN pull_requests.ci_checks ELSE EXCLUDED.ci_checks END,
			ci_head_sha = CASE WHEN EXCLUDED.ci_state IS NULL THEN pull_requests.ci_head_sha ELSE EXCLUDED.ci_head_sha END,
			ci_captured_at = CASE WHEN EXCLUDED.ci_state IS NULL THEN pull_requests.ci_captured_at ELSE EXCLUDED.ci_captured_at END,
			shift_id = COALESCE(EXCLUDED.shift_id, pull_requests.shift_id),
			branch = COALESCE(EXCLUDED.branch, pull_requests.branch),
			state = CASE WHEN pull_requests.state = 'merged' THEN 'merged'
				ELSE COALESCE(EXCLUDED.state, pull_requests.state) END,
			head_sha = COALESCE(EXCLUDED.head_sha, pull_requests.head_sha),
			merge_commit_sha = COALESCE(EXCLUDED.merge_commit_sha, pull_requests.merge_commit_sha),
			merged_at = COALESCE(pull_requests.merged_at, EXCLUDED.merged_at),
			merged_by = COALESCE(pull_requests.merged_by, EXCLUDED.merged_by),
			closed_at = COALESCE(EXCLUDED.closed_at, pull_requests.closed_at),
			updated_at = now()
		RETURNING id`,
		f.Forge, owner, name, f.Number, workItemID, shiftID, f.Branch,
		knownValue(f.State, "open", "merged", "closed"), f.HeadSHA, f.MergeCommitSHA,
		f.MergedAt, f.MergedBy, f.ClosedAt,
		nonNegative(f.Additions), nonNegative(f.Deletions), nonNegative(f.ChangedFiles),
		ci.state, ci.checks, ci.headSHA, ci.capturedAt, f.OpenedAt, f.Author, f.Draft).Scan(&id); err != nil {
		return false, err
	}
	if f.Review != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO pull_request_reviews (pull_request_id, reviewer, state, head_sha)
			VALUES ($1, left($2, 256), NULLIF($3, ''), NULLIF(left($4, 128), ''))`,
			id, f.Review.Reviewer, knownValue(f.Review.State, "approved", "changes_requested", "commented"),
			f.Review.HeadSHA); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

// LastChangesRequested is when Ploeg last recorded that reviewer asked for
// changes on a pull request, the zero time when it never did. It reports
// false for a pull request no Work Item owns.
func (s *Store) LastChangesRequested(ctx context.Context, forge, repo string, number int, reviewer string) (time.Time, bool, error) {
	owner, name, ok := splitRepo(repo)
	if !ok {
		return time.Time{}, false, nil
	}
	var last *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT (SELECT max(v.received_at) FROM pull_request_reviews v
			WHERE v.pull_request_id = p.id AND v.reviewer = left($5, 256) AND v.state = 'changes_requested')
		FROM pull_requests p
		WHERE p.forge = $1 AND p.repo_owner = $2 AND p.repo_name = $3 AND p.number = $4`,
		forge, owner, name, number, reviewer).Scan(&last)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, false, nil
	case err != nil:
		return time.Time{}, false, err
	case last == nil:
		return time.Time{}, true, nil
	}
	return *last, true, nil
}

// PullRequestAuthor is the login that opened a pull request a Work Item owns,
// empty when no Work Item does or the forge did not say.
func (s *Store) PullRequestAuthor(ctx context.Context, forge, repo string, number int) (string, error) {
	owner, name, ok := splitRepo(repo)
	if !ok {
		return "", nil
	}
	var author string
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(author, '') FROM pull_requests
		WHERE forge = $1 AND repo_owner = $2 AND repo_name = $3 AND number = $4`, forge, owner, name, number).Scan(&author)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return author, err
}

// PullRequestsSettled reports whether a Work Item has pull requests and the
// forge reported every one of them merged or closed, so none is left to
// review.
func (s *Store) PullRequestsSettled(ctx context.Context, workItemID int64) (bool, error) {
	var settled bool
	err := s.pool.QueryRow(ctx, `SELECT count(*) > 0 AND count(*) = count(*) FILTER (WHERE state IN ('merged', 'closed'))
		FROM pull_requests WHERE work_item_id = $1`, workItemID).Scan(&settled)
	return settled, err
}

// SettledPullRequest is a pull request of a Work Item that was merged, or
// closed without merging.
type SettledPullRequest struct {
	Number int
	Merged bool
	At     time.Time
	// Elsewhere is the pull request's owner/name when the Work Item was sent
	// to another repository since, and empty when it is the same one.
	Elsewhere string
	// RevertedBy is the merged pull request that took this one out of the
	// base branch again before the Shift opened, or zero.
	RevertedBy int
}

// SettledBeforeShift returns the pull requests of a Shift's Work Item that
// were merged or closed before the Shift opened, oldest first: the work a
// person took or turned down before they handed the Work Item over again.
func (s *Store) SettledBeforeShift(ctx context.Context, shiftID int64) ([]SettledPullRequest, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT number, merged, at, elsewhere, reverted_by FROM (
			SELECT p.id, p.number,
				COALESCE((SELECT max(rv.number) FROM pull_request_reverts rv
					WHERE rv.pull_request_id = p.id AND COALESCE(rv.merged_at, rv.detected_at) <= sh.opened_at), 0) AS reverted_by, p.state = 'merged' AS merged,
				CASE WHEN w.target_repo = '' OR lower(p.repo_owner || '/' || p.repo_name) = lower(w.target_owner || '/' || w.target_repo)
					THEN '' ELSE p.repo_owner || '/' || p.repo_name END AS elsewhere,
				CASE p.state WHEN 'merged' THEN p.merged_at WHEN 'closed' THEN p.closed_at END AS at, sh.opened_at
			FROM pull_requests p JOIN shifts sh ON sh.work_item_id = p.work_item_id
			JOIN work_items w ON w.id = p.work_item_id
			WHERE sh.id = $1) settled
		WHERE at <= opened_at
		ORDER BY at, id`, shiftID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SettledPullRequest, error) {
		var p SettledPullRequest
		err := row.Scan(&p.Number, &p.Merged, &p.At, &p.Elsewhere, &p.RevertedBy)
		return p, err
	})
}

type ciRow struct {
	state      *string
	checks     []byte
	headSHA    string
	capturedAt *time.Time
}

const maxStoredChecks = 100

func ciColumns(ci *PullRequestCI) (ciRow, error) {
	if ci == nil {
		return ciRow{}, nil
	}
	state := knownValue(ci.State, "success", "failure", "pending", "error")
	if state == "" {
		return ciRow{}, nil
	}
	checks := make([]PullRequestCheck, 0, len(ci.Checks))
	for _, c := range ci.Checks {
		if len(checks) == maxStoredChecks {
			break
		}
		cs := knownValue(c.State, "success", "failure", "pending", "error")
		if cs == "" {
			continue
		}
		checks = append(checks, PullRequestCheck{Context: truncate(c.Context, 256), State: cs})
	}
	raw, err := json.Marshal(checks)
	if err != nil {
		return ciRow{}, err
	}
	at := ci.CapturedAt
	if at.IsZero() {
		at = time.Now()
	}
	at = at.UTC()
	return ciRow{state: &state, checks: raw, headSHA: ci.HeadSHA, capturedAt: &at}, nil
}

func nonNegative(n *int) *int {
	if n == nil || *n < 0 {
		return nil
	}
	return n
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func splitRepo(repo string) (owner, name string, ok bool) {
	i := strings.LastIndexByte(repo, '/')
	if i <= 0 || i == len(repo)-1 {
		return "", "", false
	}
	return repo[:i], repo[i+1:], true
}

func knownValue(v string, allowed ...string) string {
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	return ""
}
