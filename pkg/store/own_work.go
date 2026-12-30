package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// OwnWorkRouteRule is the route rule pinned on a Work Item that exists because
// a person does it themselves.
const OwnWorkRouteRule = "own-work"

// The audit actions of work a person does themselves (ADR-0227).
const (
	AuditOwnWorkStarted     = "work_item.own_work_started"
	AuditOwnPullRequest     = "work_item.own_pull_request_bound"
	AuditOwnReviewRequested = "work_item.own_review_requested"
	AuditOwnWorkHandedOver  = "work_item.own_work_handed_over"
)

// OwnWorkActor is the audit actor of what Ploeg does by itself on work a
// person does.
const OwnWorkActor = "ploegd:own-work"

var (
	// ErrNotOwnWork reports a Work Item nobody does themselves.
	ErrNotOwnWork = errors.New("no person does this work item themselves")
	// ErrOwnWork refuses an operator requeue of a Work Item a person does
	// themselves: they hand it over instead.
	ErrOwnWork = errors.New("a person does this work item themselves")
	// ErrPloegWorksOnIt refuses to start own work on a Work Item agents work
	// on or will.
	ErrPloegWorksOnIt = errors.New("agents work on the work item")
	// ErrAwaitsReview refuses to start own work on a Work Item whose pull
	// request by an agent waits for a person.
	ErrAwaitsReview = errors.New("an agent's pull request waits for review")
	// ErrAnotherPersonsWork reports own work of somebody else.
	ErrAnotherPersonsWork = errors.New("another person does this work item themselves")
	// ErrNoOwnPullRequest refuses a review while no pull request is known.
	ErrNoOwnPullRequest = errors.New("no pull request of the person is known")
	// ErrOwnReviewRunning refuses a change while Ploeg reads the pull request.
	ErrOwnReviewRunning = errors.New("a review of the person's pull request is running")
	// ErrPullRequestTaken refuses a pull request another Work Item delivered.
	ErrPullRequestTaken = errors.New("the pull request belongs to another work item")
)

// OwnWork is what Ploeg knows about a Work Item a person does themselves
// (ADR-0227). PullRequest is zero until Ploeg found their pull request.
type OwnWork struct {
	WorkItemID        int64
	Person            string
	Branch            string
	ReviewWhenOpened  bool
	StartedAt         time.Time
	PullRequest       int
	PullRequestURL    string
	ReviewRequestedAt *time.Time
	HandedOverAt      *time.Time
	State             work.State
	Created           bool
	Replayed          bool
}

// Active reports whether the person still does the work: they did not hand it
// over to Ploeg.
func (o OwnWork) Active() bool { return o.HandedOverAt == nil }

const ownWorkColumns = `o.work_item_id, o.person, o.branch, o.review_when_opened, o.started_at, o.pull_request,
	o.pull_request_url, o.review_requested_at, o.handed_over_at, w.state`

func scanOwnWork(row pgx.Row, extra ...any) (OwnWork, error) {
	var o OwnWork
	err := row.Scan(append([]any{&o.WorkItemID, &o.Person, &o.Branch, &o.ReviewWhenOpened, &o.StartedAt, &o.PullRequest,
		&o.PullRequestURL, &o.ReviewRequestedAt, &o.HandedOverAt, &o.State}, extra...)...)
	return o, err
}

// ownWorkActive is the condition that a person does the Work Item named by id
// themselves.
func ownWorkActive(id string) string {
	return `EXISTS (SELECT 1 FROM own_work ow WHERE ow.work_item_id = ` + id + ` AND ow.handed_over_at IS NULL)`
}

// ownWorkWhere matches a row w of work_items a person does themselves.
const ownWorkWhere = `EXISTS (SELECT 1 FROM own_work ow WHERE ow.work_item_id = w.id AND ow.handed_over_at IS NULL)`

// StartOwnWork is a person's word that they do work themselves. WorkItemID
// names a Work Item Ploeg already has; with zero, Item is the work: a tracker
// task, or work no tracker holds, whose Provider and ExternalID stay empty.
// An empty Branch leaves the name to Ploeg.
type StartOwnWork struct {
	Consumer         string
	RequestID        string
	Person           string
	AuditActor       string
	Teams            []string
	WorkItemID       int64
	Item             work.WorkItem
	Branch           string
	ReviewWhenOpened bool
	BudgetUSD        float64
}

func (in StartOwnWork) fingerprint() string {
	target := ""
	if in.Item.Target != nil {
		target = in.Item.Target.Key()
	}
	task := []string{in.Item.Provider, in.Item.ExternalID}
	text := []string{in.Item.Title, in.Item.Description}
	if in.Item.Provider != "" {
		text = nil
	}
	return executionFingerprint([]any{in.WorkItemID, task, text, in.Item.Team, target, in.Branch, in.ReviewWhenOpened})
}

// StartOwnWork records that a person does work themselves (ADR-0227). It
// makes the Work Item when Ploeg has none, starts no Run and spends nothing.
// A Work Item that stopped becomes the person's; one agents work on is
// ErrPloegWorksOnIt, one whose pull request by an agent waits for review
// ErrAwaitsReview, and one somebody else does ErrAnotherPersonsWork. A
// repeated request returns the first result with Replayed set.
func (s *Store) StartOwnWork(ctx context.Context, in StartOwnWork) (OwnWork, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OwnWork{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "own-work:"+in.Consumer+":"+in.RequestID); err != nil {
		return OwnWork{}, err
	}
	fingerprint := in.fingerprint()
	var prior string
	first, err := scanOwnWork(tx.QueryRow(ctx, `SELECT `+ownWorkColumns+`, o.fingerprint
		FROM own_work o JOIN work_items w ON w.id = o.work_item_id
		WHERE o.consumer = $1 AND o.request_id = $2`, in.Consumer, in.RequestID), &prior)
	switch {
	case err == nil && (prior != fingerprint || first.Person != in.Person):
		return OwnWork{}, ErrRequestConflict
	case err == nil:
		first.Replayed = true
		return first, tx.Commit(ctx)
	case !errors.Is(err, pgx.ErrNoRows):
		return OwnWork{}, err
	}

	id, created, err := ownWorkItem(ctx, tx, in)
	if err != nil {
		return OwnWork{}, err
	}
	if !created {
		if standing, stands, err := personsWork(ctx, tx, id, in.Person); err != nil || stands {
			standing.Replayed = stands
			return standing, errors.Join(err, tx.Commit(ctx))
		}
	}
	branch := in.Branch
	if branch == "" {
		if branch, err = branchToGoOnWith(ctx, tx, id); err != nil {
			return OwnWork{}, err
		}
	}
	person, proof, act := ActingPersonProof(ctx, in.Person)
	if _, err := tx.Exec(ctx, `UPDATE work_items SET state = 'needs_human', source_branch = $2, source_pr = 0,
			attempts = 0, infra_failures = 0, next_eligible_at = NULL, budget_usd = $3,
			acts_for = NULLIF($4, ''), acts_for_proof = NULLIF($5, ''), acts_for_act = $6, updated_at = now()
		WHERE id = $1`, id, branch, in.BudgetUSD, person, proof, act); err != nil {
		return OwnWork{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO own_work (work_item_id, person, consumer, request_id, fingerprint, branch, review_when_opened)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (work_item_id) DO UPDATE SET person = EXCLUDED.person, consumer = EXCLUDED.consumer,
			request_id = EXCLUDED.request_id, fingerprint = EXCLUDED.fingerprint, branch = EXCLUDED.branch,
			review_when_opened = EXCLUDED.review_when_opened, started_at = now(), pull_request = 0, pull_request_url = '',
			pull_request_at = NULL, review_requested_at = NULL, handed_over_at = NULL`,
		id, in.Person, in.Consumer, in.RequestID, fingerprint, branch, in.ReviewWhenOpened); err != nil {
		return OwnWork{}, err
	}
	if err := audit(ctx, tx, in.AuditActor, AuditOwnWorkStarted, &id, map[string]any{
		"person": in.Person, "branch": branch, "request_id": in.RequestID, "review_when_opened": in.ReviewWhenOpened, "new": created,
	}); err != nil {
		return OwnWork{}, err
	}
	out, err := ownWorkOf(ctx, tx, id)
	if err != nil {
		return OwnWork{}, err
	}
	out.Created = created
	return out, tx.Commit(ctx)
}

// ownWorkItem finds the Work Item own work is about, locked, or makes it.
func ownWorkItem(ctx context.Context, tx pgx.Tx, in StartOwnWork) (id int64, created bool, err error) {
	if in.WorkItemID != 0 {
		err := tx.QueryRow(ctx, `SELECT id FROM work_items WHERE id = $1 AND ($2::text[] IS NULL OR team = ANY($2)) FOR UPDATE`,
			in.WorkItemID, in.Teams).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, ErrWorkItemNotFound
		}
		return id, false, err
	}
	item := in.Item
	if item.Provider == "" {
		item.Provider, item.ExternalID = work.ProviderManual, in.Consumer+":"+in.RequestID
	}
	if item.Target == nil {
		return 0, false, errors.New("own work needs a target")
	}
	err = tx.QueryRow(ctx, `INSERT INTO work_items (provider, external_id, revision, team, state, origin, priority, title, description, url,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule,
			tracker_created_at, estimate_seconds)
		VALUES ($1, $2, $3, $4, 'needs_human', 'operator', $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		ON CONFLICT (provider, external_id) DO NOTHING RETURNING id`,
		item.Provider, item.ExternalID, item.Revision, item.Team, item.Priority, item.Title, item.Description, item.URL,
		item.ExternalScope, item.Target.Forge, item.Target.Owner, item.Target.Repo, item.Target.BaseBranch, OwnWorkRouteRule,
		trackerCreated(item), trackerEstimate(item)).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	err = tx.QueryRow(ctx, `SELECT id FROM work_items WHERE provider = $1 AND external_id = $2 AND ($3::text[] IS NULL OR team = ANY($3)) FOR UPDATE`,
		item.Provider, item.ExternalID, in.Teams).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, ErrWorkItemNotFound
	}
	return id, false, err
}

// personsWork returns the own work that already stands on a Work Item for
// person, or why they cannot start it. It reports false when they can.
func personsWork(ctx context.Context, tx pgx.Tx, id int64, person string) (OwnWork, bool, error) {
	var state work.State
	var operatorOwned, live bool
	var kind work.Kind
	if err := tx.QueryRow(ctx, `SELECT state, operator_owned, kind,
			EXISTS (SELECT 1 FROM shifts WHERE work_item_id = work_items.id AND closed_at IS NULL)
		FROM work_items WHERE id = $1`, id).Scan(&state, &operatorOwned, &kind, &live); err != nil {
		return OwnWork{}, false, err
	}
	if operatorOwned {
		return OwnWork{}, false, ErrOperatorOwned
	}
	standing, err := ownWorkOf(ctx, tx, id)
	if err != nil && !errors.Is(err, ErrNotOwnWork) {
		return OwnWork{}, false, err
	}
	settled := state == work.StateDone || state == work.StateWithdrawn
	if err == nil && standing.Active() && !settled {
		if standing.Person != person {
			return OwnWork{}, false, ErrAnotherPersonsWork
		}
		return standing, true, nil
	}
	switch {
	case live || kind == work.KindPrepareRepository:
		return OwnWork{}, false, ErrPloegWorksOnIt
	case state == work.StateAwaitingReview:
		return OwnWork{}, false, ErrAwaitsReview
	case state == work.StateNeedsHuman || state == work.StateStale || settled:
	default:
		return OwnWork{}, false, ErrPloegWorksOnIt
	}
	if taken, ok, err := latestTakeOver(ctx, tx, id); err != nil {
		return OwnWork{}, false, err
	} else if ok && taken.Active() && taken.Actor != person {
		return OwnWork{}, false, ErrAnotherPersonsWork
	}
	return OwnWork{}, false, nil
}

// branchToGoOnWith is the branch a person goes on with: the one an agent
// delivered on, the one somebody did this work on before agents got it, or a
// new one named after the work.
func branchToGoOnWith(ctx context.Context, tx pgx.Tx, id int64) (string, error) {
	var item work.WorkItem
	var begun string
	if err := tx.QueryRow(ctx, `SELECT id::text, provider, external_id, title, state, COALESCE((
			SELECT sh.branch FROM agent_runs r JOIN shifts sh ON sh.id = r.shift_id
			WHERE r.work_item_id = work_items.id AND r.writes AND r.state = 'finished' AND r.outcome IN ('pr_opened', 'pr_updated')
			ORDER BY r.id DESC LIMIT 1), (SELECT o.branch FROM own_work o WHERE o.work_item_id = work_items.id), '')
		FROM work_items WHERE id = $1`, id).Scan(&item.ID, &item.Provider, &item.ExternalID, &item.Title, &item.State, &begun); err != nil {
		return "", err
	}
	if begun != "" && item.State != work.StateDone {
		return begun, nil
	}
	return work.OwnBranch(item), nil
}

func ownWorkOf(ctx context.Context, q queryRower, workItemID int64) (OwnWork, error) {
	o, err := scanOwnWork(q.QueryRow(ctx, `SELECT `+ownWorkColumns+` FROM own_work o JOIN work_items w ON w.id = o.work_item_id
		WHERE o.work_item_id = $1`, workItemID))
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnWork{}, ErrNotOwnWork
	}
	return o, err
}

// OwnWork returns the work a person did or does on the Work Item themselves,
// or ErrNotOwnWork.
func (s *Store) OwnWork(ctx context.Context, workItemID int64) (OwnWork, error) {
	return ownWorkOf(ctx, s.pool, workItemID)
}

// lockOwnWork locks the Work Item and returns the work person does on it.
// An empty person is Ploeg itself.
func lockOwnWork(ctx context.Context, tx pgx.Tx, workItemID int64, teams []string, person string) (OwnWork, error) {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM work_items WHERE id = $1 AND ($2::text[] IS NULL OR team = ANY($2)) FOR UPDATE`, workItemID, teams).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnWork{}, ErrWorkItemNotFound
	}
	if err != nil {
		return OwnWork{}, err
	}
	o, err := ownWorkOf(ctx, tx, id)
	switch {
	case err != nil:
		return OwnWork{}, err
	case !o.Active():
		return OwnWork{}, ErrNotOwnWork
	case person != "" && o.Person != person:
		return OwnWork{}, ErrAnotherPersonsWork
	}
	return o, nil
}

// OwnWorkToWatch is own work whose pull request Ploeg looks for, or whose
// pull request waits to be ready for the review its person asked for in
// advance.
type OwnWorkToWatch struct {
	OwnWork
	Target work.Target
}

// OwnWorkToWatch lists the own work the watch of pull requests looks at.
func (s *Store) OwnWorkToWatch(ctx context.Context) ([]OwnWorkToWatch, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+ownWorkColumns+`, w.target_forge, w.target_owner, w.target_repo, w.target_base_branch
		FROM own_work o JOIN work_items w ON w.id = o.work_item_id
		WHERE o.handed_over_at IS NULL AND w.target_owner <> '' AND w.state IN ('needs_human', 'awaiting_review', 'stale')
		  AND (o.pull_request = 0 OR (o.review_when_opened AND o.review_requested_at IS NULL))
		ORDER BY o.work_item_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OwnWorkToWatch, error) {
		var out OwnWorkToWatch
		var err error
		out.OwnWork, err = scanOwnWork(row, &out.Target.Forge, &out.Target.Owner, &out.Target.Repo, &out.Target.BaseBranch)
		return out, err
	})
}

// OwnPullRequest is the pull request a person opened for their own work, as
// the forge described it.
type OwnPullRequest struct {
	// Forge is the forge dialect, as provider.ForgeProvider.Name returns it.
	Forge      string
	Number     int
	URL        string
	Title      string
	Author     string
	HeadBranch string
	HeadSHA    string
}

// BindOwnPullRequest records the pull request of work a person does
// themselves and lets the Work Item wait for its review and merge. person and
// teams are empty when Ploeg found the pull request itself. It reports
// whether anything changed.
func (s *Store) BindOwnPullRequest(ctx context.Context, workItemID int64, teams []string, person, actor string, pr OwnPullRequest) (OwnWork, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OwnWork{}, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	o, err := lockOwnWork(ctx, tx, workItemID, teams, person)
	if err != nil {
		return OwnWork{}, false, err
	}
	switch {
	case o.PullRequest == pr.Number:
		return o, false, tx.Commit(ctx)
	case o.State == work.StateQueued || o.State == work.StateActive:
		return OwnWork{}, false, ErrOwnReviewRunning
	case o.State == work.StateDone || o.State == work.StateWithdrawn:
		return OwnWork{}, false, ErrNotOwnWork
	}
	var owner, repo string
	if err := tx.QueryRow(ctx, `SELECT target_owner, target_repo FROM work_items WHERE id = $1`, workItemID).Scan(&owner, &repo); err != nil {
		return OwnWork{}, false, err
	}
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pull_requests p JOIN work_items other ON other.id = p.work_item_id
		WHERE p.forge = $1 AND p.repo_owner = $2 AND p.repo_name = $3 AND p.number = $4 AND other.id <> $5
		  AND other.origin <> 'pull_request')`, pr.Forge, owner, repo, pr.Number, workItemID).Scan(&taken); err != nil {
		return OwnWork{}, false, err
	}
	if taken {
		return OwnWork{}, false, ErrPullRequestTaken
	}
	if _, err := tx.Exec(ctx, `UPDATE work_items SET state = 'awaiting_review', source_branch = $2, source_pr = $3, updated_at = now()
		WHERE id = $1`, workItemID, pr.HeadBranch, pr.Number); err != nil {
		return OwnWork{}, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE own_work SET branch = $2, pull_request = $3, pull_request_url = $4, pull_request_at = now()
		WHERE work_item_id = $1`, workItemID, pr.HeadBranch, pr.Number, pr.URL); err != nil {
		return OwnWork{}, false, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO pull_requests (forge, repo_owner, repo_name, number, work_item_id, branch, state, head_sha, author, title)
		VALUES ($1, $2, $3, $4, $5, $6, 'open', NULLIF($7, ''), NULLIF($8, ''), $9)
		ON CONFLICT (forge, repo_owner, repo_name, number) DO UPDATE SET
			work_item_id = EXCLUDED.work_item_id, branch = EXCLUDED.branch,
			head_sha = COALESCE(EXCLUDED.head_sha, pull_requests.head_sha),
			author = COALESCE(EXCLUDED.author, pull_requests.author), title = EXCLUDED.title, updated_at = now()`,
		pr.Forge, owner, repo, pr.Number, workItemID, pr.HeadBranch, pr.HeadSHA, pr.Author, pr.Title); err != nil {
		return OwnWork{}, false, err
	}
	if err := audit(ctx, tx, actor, AuditOwnPullRequest, &workItemID, map[string]any{
		"repo": owner + "/" + repo, "pr": pr.Number, "branch": pr.HeadBranch, "previous_state": string(o.State),
	}); err != nil {
		return OwnWork{}, false, err
	}
	o, err = ownWorkOf(ctx, tx, workItemID)
	if err != nil {
		return OwnWork{}, false, err
	}
	return o, true, tx.Commit(ctx)
}

// OwnWorkCommand is what the person who does a Work Item themselves asks of
// Ploeg. BudgetUSD is the most the Shift it opens may spend.
type OwnWorkCommand struct {
	WorkItemID int64
	Teams      []string
	Person     string
	AuditActor string
	BudgetUSD  float64
}

// RequestOwnReview queues a Shift in which the Team's reading Roles read the
// person's pull request and nothing writes to it (ADR-0227).
func (s *Store) RequestOwnReview(ctx context.Context, cmd OwnWorkCommand) (OwnWork, error) {
	return s.queueOwnWork(ctx, cmd, func(o OwnWork) error {
		if o.PullRequest == 0 {
			return ErrNoOwnPullRequest
		}
		return nil
	}, `UPDATE own_work SET review_requested_at = now() WHERE work_item_id = $1`, AuditOwnReviewRequested)
}

// HandOverOwnWork ends the person's own work and queues the Work Item for its
// Team's whole plan (ADR-0227). The agents go on with the person's branch when
// it has a pull request, and start a branch of their own otherwise.
func (s *Store) HandOverOwnWork(ctx context.Context, cmd OwnWorkCommand) (OwnWork, error) {
	return s.queueOwnWork(ctx, cmd, func(OwnWork) error { return nil }, endOwnWorkSQL, AuditOwnWorkHandedOver)
}

func (s *Store) queueOwnWork(ctx context.Context, cmd OwnWorkCommand, allowed func(OwnWork) error, record, action string) (OwnWork, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OwnWork{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	o, err := lockOwnWork(ctx, tx, cmd.WorkItemID, cmd.Teams, cmd.Person)
	if err != nil {
		return OwnWork{}, err
	}
	if err := allowed(o); err != nil {
		return OwnWork{}, err
	}
	if o.State == work.StateQueued || o.State == work.StateActive {
		return OwnWork{}, ErrOwnReviewRunning
	}
	moved, err := requeueTx(ctx, tx, cmd.WorkItemID, operatorRestartStates)
	if err != nil {
		return OwnWork{}, err
	}
	if !moved {
		return OwnWork{}, ErrNotRequeueable
	}
	if cmd.BudgetUSD > 0 {
		if _, err := tx.Exec(ctx, `UPDATE work_items SET budget_usd = $2 WHERE id = $1`, cmd.WorkItemID, cmd.BudgetUSD); err != nil {
			return OwnWork{}, err
		}
	}
	if _, err := tx.Exec(ctx, record, cmd.WorkItemID); err != nil {
		return OwnWork{}, err
	}
	if err := audit(ctx, tx, cmd.AuditActor, action, &cmd.WorkItemID, map[string]any{
		"person": o.Person, "branch": o.Branch, "pr": o.PullRequest, "previous_state": string(o.State),
	}); err != nil {
		return OwnWork{}, err
	}
	o, err = ownWorkOf(ctx, tx, cmd.WorkItemID)
	if err != nil {
		return OwnWork{}, err
	}
	return o, tx.Commit(ctx)
}

// FinishOwnWork settles a Work Item its person says is done, with or without
// a pull request. One that is done already returns with Replayed set.
func (s *Store) FinishOwnWork(ctx context.Context, cmd OwnWorkCommand) (OwnWork, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OwnWork{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	o, err := lockOwnWork(ctx, tx, cmd.WorkItemID, cmd.Teams, cmd.Person)
	switch {
	case err != nil:
		return OwnWork{}, err
	case o.State == work.StateDone:
		o.Replayed = true
		return o, nil
	case o.State == work.StateQueued || o.State == work.StateActive:
		return OwnWork{}, ErrOwnReviewRunning
	case o.State == work.StateWithdrawn:
		return OwnWork{}, ErrNotOwnWork
	}
	if _, err := tx.Exec(ctx, `UPDATE work_items SET state = 'done', next_eligible_at = NULL, updated_at = now() WHERE id = $1`, cmd.WorkItemID); err != nil {
		return OwnWork{}, err
	}
	if err := audit(ctx, tx, cmd.AuditActor, "work_item.done", &cmd.WorkItemID, map[string]any{
		"reason": "own work finished", "person": o.Person, "previous_state": string(o.State),
	}); err != nil {
		return OwnWork{}, err
	}
	o.State = work.StateDone
	return o, tx.Commit(ctx)
}

const endOwnWorkSQL = `WITH ended AS (
		UPDATE own_work SET handed_over_at = now() WHERE work_item_id = $1 AND handed_over_at IS NULL RETURNING work_item_id, pull_request)
	UPDATE work_items w SET source_branch = CASE WHEN ended.pull_request = 0 THEN '' ELSE w.source_branch END
	FROM ended WHERE w.id = ended.work_item_id`

// endOwnWorkByAssignment hands own work over because somebody gave its tracker
// task to Ploeg: the Team's own plan and budget then apply.
func endOwnWorkByAssignment(ctx context.Context, tx pgx.Tx, workItemID int64, actor string) error {
	tag, err := tx.Exec(ctx, endOwnWorkSQL, workItemID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE work_items SET budget_usd = 0 WHERE id = $1`, workItemID); err != nil {
		return err
	}
	return audit(ctx, tx, actor, AuditOwnWorkHandedOver, &workItemID, map[string]any{"reason": "assigned"})
}

// QueueHandedOver queues a Work Item whose person's work was handed over while
// shiftID still read their pull request, so the Team's plan starts now. It
// reports whether it did.
func (s *Store) QueueHandedOver(ctx context.Context, workItemID, shiftID int64) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var handedOver bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM own_work o JOIN shifts sh ON sh.work_item_id = o.work_item_id
		WHERE sh.id = $2 AND o.work_item_id = $1 AND o.handed_over_at >= sh.opened_at)`, workItemID, shiftID).Scan(&handedOver); err != nil || !handedOver {
		return false, err
	}
	moved, err := requeueTx(ctx, tx, workItemID, operatorRestartStates)
	if err != nil || !moved {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// ownDelivery is the person's pull request as the delivery a Shift that reads
// own work starts from, at Round 0 so no per-Round rule counts it as the
// Shift's own.
func (s *Store) ownDelivery(ctx context.Context, shiftID int64) ([]RunReport, error) {
	var number int
	var url, branch string
	err := s.pool.QueryRow(ctx, `SELECT w.source_pr, COALESCE(o.pull_request_url, ''), sh.branch
		FROM shifts sh JOIN work_items w ON w.id = sh.work_item_id LEFT JOIN own_work o ON o.work_item_id = w.id
		WHERE sh.id = $1 AND sh.reads_own_work AND w.source_pr <> 0`, shiftID).Scan(&number, &url, &branch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []RunReport{{Writes: true, Outcome: string(work.OutcomePRUpdated), Links: []string{url},
		Delivery: &harness.Delivery{Observed: harness.DeliveryUpdated, Number: number, URL: url, Branch: branch}}}, nil
}

func unbindOwnPullRequest(ctx context.Context, tx pgx.Tx, workItemID int64) error {
	_, err := tx.Exec(ctx, `WITH closed AS (
			UPDATE own_work SET pull_request = 0, pull_request_url = '', pull_request_at = NULL, review_requested_at = NULL
			WHERE work_item_id = $1 AND handed_over_at IS NULL RETURNING work_item_id)
		UPDATE work_items SET source_pr = 0 FROM closed WHERE id = closed.work_item_id`, workItemID)
	if err != nil {
		return fmt.Errorf("own pull request not released: %w", err)
	}
	return nil
}
