package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// CloseReasonAnotherVersionChosen is recorded when Ploeg withdraws a version
// because a person chose another version of the same task to go on with
// (ADR-0233).
const CloseReasonAnotherVersionChosen = "another_version_chosen"

// ActionVersionChosen is the audit action of a version a person chose.
const ActionVersionChosen = "work_item.version_chosen"

var (
	// ErrNothingToChoose reports a choice in a task that has one version.
	ErrNothingToChoose = errors.New("the task has one version, so there is nothing to choose")
	// ErrVersionWithoutPullRequest reports a choice of a version that has no
	// pull request to go on with.
	ErrVersionWithoutPullRequest = errors.New("the version has no pull request to go on with")
	// ErrVersionMerged reports a choice in a task that a merge decided.
	ErrVersionMerged = errors.New("a version of the task is merged already")
	// ErrVersionTakenBack reports a choice of a version that stopped because
	// a person took the whole task back from Ploeg.
	ErrVersionTakenBack = errors.New("the task was taken back from Ploeg")
	// ErrChoiceConflict reports a command id used for the choice of another
	// version.
	ErrChoiceConflict = errors.New("command id was used for the choice of another version")
	// ErrChoiceReplaced reports a repeated choice after a person chose another
	// version, or the task started anew.
	ErrChoiceReplaced = errors.New("the choice was replaced by a later one")
)

// ChooseVersion is a person's choice of the version of a task to go on with.
type ChooseVersion struct {
	WorkItemID int64
	Teams      []string
	CommandID  string
	// By is the person who chose, and AuditActor how the audit names them.
	By, AuditActor string
}

// VersionChoice is what choosing a version does, or did.
type VersionChoice struct {
	WorkItemID int64
	State      work.State
	// InsteadOf is the version people went on with before: the one chosen
	// earlier, or the first version. Zero when that is this one.
	InsteadOf int64
	// Stopped is set when Ploeg had stopped this version, so that its pull
	// request may be closed.
	Stopped bool
	// Already is set when this version was the chosen one before.
	Already  bool
	Replayed bool
}

// ChosenPullRequest is the pull request people go on with after a choice.
// Ready is false, and Error says why, while it may still be a draft.
type ChosenPullRequest struct {
	Repository, URL string
	Number          int
	Ready           bool
	Error           string
}

type choosable struct {
	first, withdrawnID            int64
	state                         work.State
	operatorOwned, chosen         bool
	several, delivered, decided   bool
	withdrawnReason, stateToGoOn  string
	firstProvider, firstReference string
}

// VersionToChoose reports what choosing a version would do, and refuses what
// ChooseVersion refuses.
func (s *Store) VersionToChoose(ctx context.Context, c ChooseVersion) (VersionChoice, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return VersionChoice{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	choice, _, err := versionToChoose(ctx, tx, c)
	return choice, err
}

func versionToChoose(ctx context.Context, tx pgx.Tx, c ChooseVersion) (VersionChoice, choosable, error) {
	out := VersionChoice{WorkItemID: c.WorkItemID}
	var v choosable
	err := tx.QueryRow(ctx, `SELECT other.state, other.operator_owned, first.id, first.provider, first.external_id,
			first.id = other.id AND first.chosen_at IS NOT NULL,
			other.kind = '`+string(work.KindChange)+`' AND (other.version_of IS NOT NULL OR EXISTS (SELECT 1 FROM work_items v WHERE v.version_of = other.id)),
			EXISTS (SELECT 1 FROM agent_runs r WHERE r.work_item_id = other.id AND r.writes AND r.state = 'finished' AND r.outcome IN ('pr_opened', 'pr_updated'))
				OR EXISTS (SELECT 1 FROM pull_requests p WHERE p.work_item_id = other.id),
			other.state = 'done' OR EXISTS (SELECT 1 FROM work_items m
				JOIN LATERAL (SELECT max(a.at) AS at FROM audit_log a WHERE a.work_item_id = m.id AND a.action = 'work_item.done') decided ON true
				WHERE (m.id = first.id OR m.version_of = first.id) AND m.id <> other.id AND m.state = 'done'
				  AND EXISTS (SELECT 1 FROM pull_requests p WHERE p.work_item_id = m.id AND p.state = 'merged') AND NOT `+newMandateSince+`),
			COALESCE(stopped.reason, ''), COALESCE(stopped.previous_state, '')
		FROM work_items other JOIN work_items first ON first.id = COALESCE(other.version_of, other.id)
		LEFT JOIN LATERAL (SELECT a.detail->>'reason' AS reason, a.detail->>'previous_state' AS previous_state FROM audit_log a
			WHERE a.work_item_id = other.id AND a.action = 'work_item.withdrawn' AND other.state = 'withdrawn' ORDER BY a.id DESC LIMIT 1) stopped ON true
		WHERE other.id = $1 AND ($2::text[] IS NULL OR other.team = ANY($2))`, c.WorkItemID, c.Teams).
		Scan(&out.State, &v.operatorOwned, &v.first, &v.firstProvider, &v.firstReference, &v.chosen, &v.several, &v.delivered, &v.decided,
			&v.withdrawnReason, &v.stateToGoOn)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, v, ErrWorkItemNotFound
	}
	if err != nil {
		return out, v, err
	}
	if v.first != c.WorkItemID {
		out.InsteadOf = v.first
	}
	switch {
	case v.operatorOwned:
		return out, v, ErrOperatorOwned
	case !v.several:
		return out, v, ErrNothingToChoose
	}
	if c.CommandID != "" {
		var earlier int64
		err := tx.QueryRow(ctx, `SELECT a.work_item_id, COALESCE((a.detail->>'instead_of')::bigint, 0) FROM audit_log a
			WHERE a.action = $1 AND a.detail->>'command_id' = $2 AND a.work_item_id IN (SELECT id FROM work_items WHERE id = $3 OR version_of = $3)
			ORDER BY a.id LIMIT 1`, ActionVersionChosen, c.CommandID, v.first).Scan(&earlier, &out.InsteadOf)
		switch {
		case err == nil && earlier != c.WorkItemID:
			return out, v, ErrChoiceConflict
		case err == nil && !v.chosen:
			return out, v, ErrChoiceReplaced
		case err == nil:
			out.Replayed = true
			return out, v, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return out, v, err
		}
	}
	switch {
	case v.decided:
		return out, v, ErrVersionMerged
	case !v.delivered:
		return out, v, ErrVersionWithoutPullRequest
	case out.State != work.StateWithdrawn:
		out.Already = v.chosen
		return out, v, nil
	case v.withdrawnReason != CloseReasonAnotherVersionChosen && v.withdrawnReason != CloseReasonWithdrawnByOperator:
		return out, v, ErrVersionTakenBack
	}
	out.Stopped, out.State = true, work.StateNeedsHuman
	if v.stateToGoOn == string(work.StateAwaitingReview) {
		out.State = work.StateAwaitingReview
	}
	return out, v, nil
}

// ChooseVersion makes one version the one a task goes on with. It becomes the
// first version, and takes the tracker task over from the version that had
// it, so an assignment, an edit, a status and a comment reach it from then on.
// A version Ploeg stopped waits for a person or a review again, as it did
// before. The others are superseded: SupersededVersions lists them.
func (s *Store) ChooseVersion(ctx context.Context, c ChooseVersion) (VersionChoice, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return VersionChoice{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := lockVersions(ctx, tx, c.WorkItemID); err != nil {
		return VersionChoice{}, err
	}
	choice, v, err := versionToChoose(ctx, tx, c)
	if err != nil || choice.Already || choice.Replayed {
		return choice, err
	}
	if v.first != c.WorkItemID {
		if err := takeTaskOver(ctx, tx, v, c.WorkItemID); err != nil {
			return choice, fmt.Errorf("take the task over from version %d: %w", v.first, err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE work_items SET chosen_at = NULL, chosen_by = NULL WHERE version_of = $1 AND chosen_at IS NOT NULL`, c.WorkItemID); err != nil {
		return choice, err
	}
	if _, err := tx.Exec(ctx, `UPDATE work_items SET chosen_at = now(), chosen_by = $2, state = $3, updated_at = now() WHERE id = $1`,
		c.WorkItemID, c.By, choice.State); err != nil {
		return choice, err
	}
	detail := map[string]any{"by": c.By, "command_id": c.CommandID, "state": string(choice.State), "started_again": choice.Stopped}
	if choice.InsteadOf != 0 {
		detail["instead_of"] = choice.InsteadOf
	}
	if err := audit(ctx, tx, c.AuditActor, ActionVersionChosen, &c.WorkItemID, detail); err != nil {
		return choice, err
	}
	return choice, tx.Commit(ctx)
}

// lockVersions serialises what changes which version of a task comes first.
// The oldest version names the lock, because it stays the oldest.
func lockVersions(ctx context.Context, tx pgx.Tx, workItemID int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('ploeg.versions:' || `+oldestVersionSQL("w")+`, 0))
		FROM work_items w WHERE w.id = $1`, workItemID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT f.id FROM work_items w JOIN work_items f ON f.id = COALESCE(w.version_of, w.id) OR f.version_of = COALESCE(w.version_of, w.id)
		WHERE w.id = $1 ORDER BY f.id FOR UPDATE OF f`, workItemID)
	return err
}

// oldestVersionSQL is the version of the task alias works on that existed
// before the others: the one the task came in as, whichever a person chose.
func oldestVersionSQL(alias string) string {
	first := `COALESCE(` + alias + `.version_of, ` + alias + `.id)`
	return `LEAST(` + first + `, (SELECT min(f.id) FROM work_items f WHERE f.version_of = ` + first + `))`
}

// recordedForTheTask are the tables that keep something about the task and
// not about one version of it. Only the first version of a task has rows there.
var recordedForTheTask = []string{"work_item_epics", "gate_transitions", "work_item_dependencies", "work_item_premise_checks"}

// takeTaskOver makes chosen the first version. The tracker task, when there is
// one, goes from the version that had it to chosen, with what Ploeg recorded
// about that task. The version that had it gets a name of its own.
func takeTaskOver(ctx context.Context, tx pgx.Tx, had choosable, chosen int64) error {
	if _, err := tx.Exec(ctx, `UPDATE work_items SET version_of = CASE WHEN id = $2 THEN NULL ELSE $2::bigint END WHERE id = $1 OR version_of = $1`,
		had.first, chosen); err != nil {
		return err
	}
	if work.HeldByNoTracker(had.firstProvider) {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE work_items SET provider = $2, external_id = $3 WHERE id = $1`,
		had.first, work.ProviderPloeg, fmt.Sprintf("version-%d-was-%d", chosen, had.first)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE work_items c SET provider = $3, external_id = $4, revision = f.revision, title = f.title, description = f.description,
			url = f.url, priority = f.priority, external_scope = f.external_scope, route_rule = f.route_rule, route_hint = f.route_hint,
			tracker_created_at = f.tracker_created_at, estimate_seconds = f.estimate_seconds, dependencies_checked_at = f.dependencies_checked_at,
			handed_by = CASE WHEN c.handed_by = '' THEN f.handed_by ELSE c.handed_by END, tracker_checked_at = NULL
		FROM work_items f WHERE c.id = $1 AND f.id = $2`, chosen, had.first, had.firstProvider, had.firstReference); err != nil {
		return err
	}
	for _, table := range recordedForTheTask {
		if _, err := tx.Exec(ctx, `UPDATE `+table+` SET work_item_id = $1 WHERE work_item_id = $2`, chosen, had.first); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
	}
	return nil
}

// AwaitsChoice reports whether a person has yet to say if this version of a
// task is the one to go on with, so that its pull request is no more than an
// offer. It is false for work without versions, for the chosen version, and
// for the agent a Team uses while another one is only tried beside it.
func (s *Store) AwaitsChoice(ctx context.Context, workItemID int64) (bool, error) {
	var awaits bool
	err := s.pool.QueryRow(ctx, `SELECT `+awaitsChoiceSQL("w")+` FROM work_items w WHERE w.id = $1`, workItemID).Scan(&awaits)
	return awaits, err
}

func awaitsChoiceSQL(alias string) string {
	return strings.ReplaceAll(`(w.chosen_at IS NULL AND w.source_work_item_id IS NULL AND w.state NOT IN ('done', 'withdrawn')
		AND EXISTS (SELECT 1 FROM work_items o
			WHERE (o.id = w.version_of OR o.version_of = COALESCE(w.version_of, w.id)) AND o.id <> w.id
			  AND o.state NOT IN ('done', 'withdrawn') AND (o.trial IS NULL OR w.trial IS NOT NULL)))`, "w.", alias+".")
}

// WorkBranch is the branch the next Shift on a Work Item works on: the one
// its item names, or for a version the one of its last Shift, because a
// version that takes a tracker task over goes on where it was.
func (s *Store) WorkBranch(ctx context.Context, workItemID int64, item work.WorkItem) (string, error) {
	var before string
	err := s.pool.QueryRow(ctx, `SELECT sh.branch FROM shifts sh JOIN work_items w ON w.id = sh.work_item_id
		WHERE w.id = $1 AND sh.branch <> '' AND NOT sh.reads_own_work AND NOT `+ownWorkActive("w.id")+`
		  AND (w.version_of IS NOT NULL OR EXISTS (SELECT 1 FROM work_items v WHERE v.version_of = w.id))
		ORDER BY sh.id DESC LIMIT 1`, workItemID).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return work.Branch(item), nil
	}
	return before, err
}

// LastPullRequest is the number of the pull request Ploeg last recorded for a
// Work Item, zero when it recorded none.
func (s *Store) LastPullRequest(ctx context.Context, workItemID int64) (int, error) {
	var number int
	err := s.pool.QueryRow(ctx, `SELECT number FROM pull_requests WHERE work_item_id = $1 ORDER BY id DESC LIMIT 1`, workItemID).Scan(&number)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return number, err
}
