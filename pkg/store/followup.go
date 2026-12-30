package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// BranchOwner is the Work Item that owns a Ploeg pull request branch.
type BranchOwner struct {
	WorkItemID int64
	Team       string
	State      work.State
	// Origin is the owning Work Item's origin. A branch owned through
	// OriginPullRequest belongs to someone else's pull request, which Ploeg
	// reads and never writes to (ADR-0109).
	Origin work.Origin
	// OwnWork is set while a person does the Work Item themselves, so the
	// branch is theirs and no agent changes it (ADR-0225).
	OwnWork bool
	// Provider is the tracker that holds the Work Item, or one of the
	// providers work.HeldByNoTracker names.
	Provider string
}

// FindBranchOwner resolves a pull request branch in a repository ("owner/name")
// to the Work Item whose Shift created it. A branch worked by a Follow-Up
// resolves to the Work Item that Follow-Up repairs. The second result is false
// when no Shift of a Work Item targeting that repository used the branch.
func (s *Store) FindBranchOwner(ctx context.Context, repo, branch string) (BranchOwner, bool, error) {
	if repo == "" || branch == "" {
		return BranchOwner{}, false, nil
	}
	var o BranchOwner
	var state string
	err := s.pool.QueryRow(ctx, `
		SELECT w.id, w.team, w.state, w.origin, w.provider, `+ownWorkWhere+` FROM work_items w
		WHERE w.id = (
			SELECT CASE WHEN i.source_run_id IS NULL THEN COALESCE(i.source_work_item_id, i.id) ELSE i.id END
			FROM shifts sh JOIN work_items i ON i.id = sh.work_item_id
			WHERE sh.branch = $1 AND i.target_owner <> ''
			  AND i.target_owner || '/' || i.target_repo = $2
			ORDER BY sh.id DESC
			LIMIT 1)`, branch, repo).Scan(&o.WorkItemID, &o.Team, &state, &o.Origin, &o.Provider, &o.OwnWork)
	if errors.Is(err, pgx.ErrNoRows) {
		return BranchOwner{}, false, nil
	}
	if err != nil {
		return BranchOwner{}, false, err
	}
	o.State = work.State(state)
	return o, true, nil
}

// FollowUpResult says what a request for a repair Follow-Up did.
type FollowUpResult string

const (
	// FollowUpCreated means a queued repair Follow-Up now exists.
	FollowUpCreated FollowUpResult = "created"
	// FollowUpDuplicate means an open repair Follow-Up for the same pull
	// request already exists.
	FollowUpDuplicate FollowUpResult = "duplicate"
	// FollowUpCapped means the pull request has had its maximum number of
	// repair Follow-Ups.
	FollowUpCapped FollowUpResult = "capped"
	// FollowUpSourceBusy means the source Work Item is queued or has a live
	// Shift, which is already working the branch.
	FollowUpSourceBusy FollowUpResult = "source_busy"
	// FollowUpSourceNotInReview means the source Work Item is not awaiting
	// review: it was merged, withdrawn or handed to a person.
	FollowUpSourceNotInReview FollowUpResult = "source_not_in_review"
	// FollowUpHeadNotOurs means the check failed on a commit no Run
	// delivered: a person pushed it, and it is theirs to finish.
	FollowUpHeadNotOurs FollowUpResult = "head_not_delivered_by_a_run"
)

// RepairKind says what a repair Follow-Up repairs.
type RepairKind string

const (
	// RepairFailedCheck repairs a check that failed on the pull request.
	RepairFailedCheck RepairKind = ""
	// RepairConflict rebases a pull request that conflicts with its base
	// branch (ADR-0146).
	RepairConflict RepairKind = "conflict"
)

// RepairRequest asks for a repair Follow-Up after a failed check, or a rebase
// Follow-Up after a confirmed conflict.
type RepairRequest struct {
	SourceWorkItemID int64
	Provider         string
	Repo             string
	Branch           string
	PR               int
	// HeadSHA is the commit the check failed on, empty when the forge did
	// not say.
	HeadSHA string
	// Rebased is set when a person put a commit a Run delivered on a newer
	// base and HeadSHA is the result: the change on it is still the Run's.
	Rebased bool
	Detail  string
	Cap     int
	Kind    RepairKind
	// Base is the branch the pull request conflicts with; read for
	// RepairConflict only.
	Base string
}

// PushedByAPerson reports whether head is on a branch Runs delivered to, and
// is none of the commits they delivered. An unknown head, or a branch whose
// Runs recorded no commit, is not called a person's.
func (s *Store) PushedByAPerson(ctx context.Context, repo, branch, head string) (bool, error) {
	return pushedByAPerson(ctx, s.pool, repo, branch, head)
}

// DeliveredHeads returns the commits Runs delivered on a branch, without the
// ones someone else pushed during a Run.
func (s *Store) DeliveredHeads(ctx context.Context, repo, branch string) ([]string, error) {
	delivered, _, err := deliveredHeads(ctx, s.pool, repo, branch)
	return delivered, err
}

// deliveredHeads returns the commits Runs delivered on a branch, and whether
// a Run recorded any commit on it, its own or not.
func deliveredHeads(ctx context.Context, q querier, repo, branch string) (delivered []string, recorded bool, err error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT lower(r.delivery->>'head') AS head, r.delivery->>'headByOther' IS NOT DISTINCT FROM 'true' AS by_other
		FROM agent_runs r JOIN shifts sh ON sh.id = r.shift_id JOIN work_items i ON i.id = r.work_item_id
		WHERE sh.branch = $1 AND i.target_owner || '/' || i.target_repo = $2
		  AND r.writes AND r.outcome IN ('pr_opened', 'pr_updated') AND COALESCE(r.delivery->>'head', '') <> ''`,
		branch, repo)
	if err != nil {
		return nil, false, err
	}
	var head string
	var byOther bool
	_, err = pgx.ForEachRow(rows, []any{&head, &byOther}, func() error {
		recorded = true
		if !byOther {
			delivered = append(delivered, head)
		}
		return nil
	})
	return delivered, recorded, err
}

func pushedByAPerson(ctx context.Context, q querier, repo, branch, head string) (bool, error) {
	if head == "" || branch == "" {
		return false, nil
	}
	delivered, recorded, err := deliveredHeads(ctx, q, repo, branch)
	return recorded && !slices.Contains(delivered, strings.ToLower(head)), err
}

// CreateRepairFollowUp creates a queued Follow-Up Work Item that repairs the
// source Work Item's pull request branch, routed to the source's Team and
// carrying its Work Target, Harness and model. Only a source awaiting review is repaired, and a
// failed check only on a commit a Run delivered or a person's rebase of one. At most
// one repair Follow-Up per pull request is
// open at a time, and at most req.Cap are ever created for it. The returned
// item is set only when the result is FollowUpCreated.
func (s *Store) CreateRepairFollowUp(ctx context.Context, req RepairRequest) (int64, work.WorkItem, FollowUpResult, error) {
	if req.Cap <= 0 {
		req.Cap = work.DefaultMaxRepairs
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, work.WorkItem{}, "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var src work.WorkItem
	var t work.Target
	var operatorOwned bool
	var model string
	var choices storedChoices
	if err := tx.QueryRow(ctx, `
		SELECT provider, external_id, team, state, priority, title, description, url,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule, route_hint, operator_owned,
			COALESCE(harness_requested, ''), COALESCE(model_requested, ''), role_choices, role_instructions
		FROM work_items WHERE id = $1 FOR UPDATE`, req.SourceWorkItemID).
		Scan(&src.Provider, &src.ExternalID, &src.Team, &src.State, &src.Priority, &src.Title, &src.Description, &src.URL,
			&src.ExternalScope, &t.Forge, &t.Owner, &t.Repo, &t.BaseBranch, &src.RouteRule, &src.RouteHint, &operatorOwned, &src.Harness, &model, &choices.choices, &choices.instructions); err != nil {
		return 0, work.WorkItem{}, "", err
	}
	src.ID = fmt.Sprint(req.SourceWorkItemID)

	var liveShift, open bool
	var forPR, forSource int
	if err := tx.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM shifts WHERE work_item_id = $1 AND closed_at IS NULL),
			EXISTS (SELECT 1 FROM work_items WHERE source_work_item_id = $1 AND source_branch = $2
				AND state IN ('ingested', 'queued', 'active')),
			(SELECT count(*) FROM work_items WHERE source_work_item_id = $1 AND source_branch = $2),
			(SELECT count(*) FROM work_items WHERE source_work_item_id = $1 AND source_run_id IS NULL)`,
		req.SourceWorkItemID, req.Branch).Scan(&liveShift, &open, &forPR, &forSource); err != nil {
		return 0, work.WorkItem{}, "", err
	}

	var result FollowUpResult
	switch {
	case operatorOwned || liveShift || src.State == work.StateQueued || src.State == work.StateActive || src.State == work.StateIngested:
		result = FollowUpSourceBusy
	case src.State != work.StateAwaitingReview:
		result = FollowUpSourceNotInReview
	case open:
		result = FollowUpDuplicate
	case forPR >= req.Cap:
		result = FollowUpCapped
	}
	if result == "" && req.Kind == RepairFailedCheck && !req.Rebased {
		byPerson, err := pushedByAPerson(ctx, tx, req.Repo, req.Branch, req.HeadSHA)
		if err != nil {
			return 0, work.WorkItem{}, "", err
		}
		if byPerson {
			result = FollowUpHeadNotOurs
		}
	}
	if result != "" {
		if err := audit(ctx, tx, "webhook:"+req.Provider, "follow_up.skipped", &req.SourceWorkItemID, map[string]any{
			"reason": string(result), "repo": req.Repo, "branch": req.Branch, "pr": req.PR,
			"repairs": forPR, "cap": req.Cap,
		}); err != nil {
			return 0, work.WorkItem{}, "", err
		}
		return 0, work.WorkItem{}, result, tx.Commit(ctx)
	}

	title, description := work.RepairBrief(src, req.Branch, req.PR, req.Detail)
	if req.Kind == RepairConflict {
		title, description = work.RebaseBrief(src, req.Branch, req.PR, req.Base)
	}
	item := work.WorkItem{
		Provider:         work.FollowUpProvider,
		ExternalID:       fmt.Sprintf("%d-repair-%d", req.SourceWorkItemID, forSource+1),
		Team:             src.Team,
		State:            work.StateQueued,
		Origin:           work.OriginFollowUp,
		Priority:         src.Priority,
		Title:            title,
		Description:      description,
		URL:              src.URL,
		ExternalScope:    src.ExternalScope,
		RouteRule:        src.RouteRule,
		RouteHint:        src.RouteHint,
		SourceWorkItemID: src.ID,
		SourceBranch:     req.Branch,
		SourcePR:         req.PR,
	}
	if t.Resolved() {
		item.Target = &t
	}
	var id int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO work_items (provider, external_id, team, state, origin, priority, title, description, url,
			external_scope, target_forge, target_owner, target_repo, target_base_branch, route_rule, route_hint,
			source_work_item_id, source_branch, source_pr, harness_requested, model_requested, role_choices, role_instructions)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
		RETURNING id`,
		item.Provider, item.ExternalID, item.Team, string(item.State), string(item.Origin), item.Priority,
		item.Title, item.Description, item.URL, item.ExternalScope, t.Forge, t.Owner, t.Repo, t.BaseBranch,
		item.RouteRule, item.RouteHint, req.SourceWorkItemID, req.Branch, req.PR, nullable(src.Harness), nullable(model), choices.choices, choices.instructions).Scan(&id); err != nil {
		return 0, work.WorkItem{}, "", err
	}
	item.ID = fmt.Sprint(id)
	if err := audit(ctx, tx, "webhook:"+req.Provider, "follow_up.created", &id, map[string]any{
		"source_work_item": req.SourceWorkItemID, "repo": req.Repo, "branch": req.Branch, "pr": req.PR,
		"team": item.Team, "repair": forPR + 1, "cap": req.Cap, "kind": repairKindName(req.Kind),
	}); err != nil {
		return 0, work.WorkItem{}, "", err
	}
	return id, item, FollowUpCreated, tx.Commit(ctx)
}

// ReviewAction says what recording a request for changes did to its Work Item.
type ReviewAction string

const (
	// ReviewLiveShift means the Work Item has a live Shift; its next writing
	// Round receives the review.
	ReviewLiveShift ReviewAction = "live_shift"
	// ReviewRequeued means the Work Item was awaiting review and is queued
	// again for a new Shift that receives the review.
	ReviewRequeued ReviewAction = "requeued"
	// ReviewRecorded means the review is stored and waits for the next Shift
	// on the Work Item, which nothing starts automatically.
	ReviewRecorded ReviewAction = "recorded"
	// ReviewCapped means the Work Item was awaiting review but requests for
	// changes have queued it MaxReworks times already. The review is stored
	// for the next Shift a person starts, and nothing is queued.
	ReviewCapped ReviewAction = "capped"
	// ReviewDuplicate means the forge delivered a review that is already
	// stored for this Work Item, so nothing changed.
	ReviewDuplicate ReviewAction = "duplicate"
	// ReviewJoined means an agent that was already due, or that started with
	// the same words in its briefing, has the request. Nothing else starts.
	ReviewJoined ReviewAction = "joined"
	// ReviewRepeated means the request starts nobody, as the one the same
	// person made less than sameReviewWithin before it, and says nothing new.
	ReviewRepeated ReviewAction = "repeated"
	// ReviewAsksNothing means a review without a verdict says nothing an agent
	// did not already get, so it is no request for changes.
	ReviewAsksNothing ReviewAction = "asks_nothing"
)

// ReworkRefusal says why a request for changes did not send work back.
type ReworkRefusal string

const (
	// ReworkReviewerNotAllowed means the reviewer is neither listed in
	// reworkReviewers nor reported by the forge with write access.
	ReworkReviewerNotAllowed ReworkRefusal = "reviewer_not_allowed"
	// ReworkPermissionUnknown means the reviewer is not listed and the forge
	// could not say whether they have write access.
	ReworkPermissionUnknown ReworkRefusal = "permission_unknown"
)

// RefusedRework is a request for changes refused before it reached the
// Work Item.
type RefusedRework struct {
	WorkItemID int64
	Provider   string
	Repo       string
	PR         int
	Reviewer   string
	Reason     ReworkRefusal
}

// AuditReworkRefused is the audit action of a refused request for changes.
const AuditReworkRefused = "review.rework_refused"

// RecordReworkRefused audits a request for changes that was refused. The
// review itself is not stored, so its body never reaches a Run.
func (s *Store) RecordReworkRefused(ctx context.Context, r RefusedRework) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := audit(ctx, tx, "webhook:"+r.Provider, AuditReworkRefused, &r.WorkItemID, map[string]any{
		"repo": r.Repo, "pr": r.PR, "reviewer": r.Reviewer, "reason": string(r.Reason),
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ChangesRequested is a person's request for changes on a Ploeg pull request.
type ChangesRequested struct {
	WorkItemID int64
	Provider   string
	Repo       string
	PR         int
	Reviewer   string
	Body       string
	// HeadSHA is the pull request head the review was given on, empty when
	// the forge did not say (ADR-0045).
	HeadSHA string
	// ReviewID is the forge's own id for the review, empty when the forge
	// sends none. A review is stored once per Work Item and pull request
	// under this id, or under a digest of reviewer, head and body without it.
	ReviewID string
	// CommentID is the forge's own id for the comment the request was made
	// in, whose text is stored as a ReviewComment. Empty for a review.
	CommentID string
	// WithoutVerdict is set for a review its author submitted with comments
	// only. It asks for changes when no agent got one of its comments yet.
	WithoutVerdict bool
	// AsksIn are the forge's ids of the comments that can make a review
	// without a verdict a request. Nil means any comment of the reviewer.
	AsksIn []string
	// MaxReworks caps how many times requests for changes queue the Work
	// Item again. Zero means work.DefaultMaxReworks.
	MaxReworks int
}

// CommentRequestPrefix starts the ReviewID of a request for changes made in a
// comment, so it is not taken for the comment itself.
const CommentRequestPrefix = "comment-"

// SubmittedReviewPrefix starts the ReviewID of a review without a verdict, so
// it is not taken for the comment that holds its summary.
const SubmittedReviewPrefix = "review-"

// sameReviewWithin is how long after a person's request for changes another one
// without words of its own still belongs to it. A forge delivers the comments
// and the verdict of one review apart from each other.
const sameReviewWithin = time.Minute

// RecordChangesRequested stores a request for changes against its Work Item
// and queues the Work Item again when it is awaiting review and has been
// queued by requests for changes fewer than cr.MaxReworks times. The review
// stays pending until a writing Round of a Shift on that Work Item opens, or
// joins the writing Run that has it anyway.
func (s *Store) RecordChangesRequested(ctx context.Context, cr ChangesRequested) (ReviewAction, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var state string
	var operatorOwned, liveShift bool
	if err := tx.QueryRow(ctx, `
		SELECT state, operator_owned,
			EXISTS (SELECT 1 FROM shifts WHERE work_item_id = $1 AND closed_at IS NULL)
		FROM work_items WHERE id = $1 FOR UPDATE`, cr.WorkItemID).Scan(&state, &operatorOwned, &liveShift); err != nil {
		return "", err
	}
	asks := !cr.WithoutVerdict
	if !asks {
		if asks, err = saysSomethingNew(ctx, tx, cr); err != nil {
			return "", err
		}
	}
	storedAs := "changes_requested"
	if !asks {
		storedAs = "commented"
	}
	var reviewID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO work_item_reviews (work_item_id, provider, repo, pr, reviewer, body, state, head_sha, review_key)
		VALUES ($1, $2, $3, $4, $5, $6, $9, NULLIF(left($7, 128), ''), $8)
		ON CONFLICT (work_item_id, provider, repo, pr, review_key) WHERE review_key IS NOT NULL DO NOTHING
		RETURNING id`,
		cr.WorkItemID, cr.Provider, cr.Repo, cr.PR, cr.Reviewer, cr.Body, cr.HeadSHA, cr.reviewKey(), storedAs).Scan(&reviewID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReviewDuplicate, nil
	}
	if err != nil {
		return "", err
	}
	if !asks {
		return ReviewAsksNothing, tx.Commit(ctx)
	}
	joined := false
	if !operatorOwned {
		if joined, err = joinWritingRun(ctx, tx, cr, reviewID); err != nil {
			return "", err
		}
	}
	action := ReviewRecorded
	switch {
	case operatorOwned:
	case joined:
		action = ReviewJoined
	case liveShift:
		action = ReviewLiveShift
	case state == string(work.StateQueued):
		action = ReviewJoined
	case state == string(work.StateAwaitingReview):
		result, err := requeueAwaitingReview(ctx, tx, cr.WorkItemID, reworkCap(cr.MaxReworks))
		if err != nil {
			return "", err
		}
		switch result {
		case requeueDone:
			action = ReviewRequeued
		case requeueCapped:
			action = ReviewCapped
		}
	}
	if action == ReviewRecorded || action == ReviewCapped {
		repeated, err := repeatsLastRequest(ctx, tx, cr, reviewID)
		if err != nil {
			return "", err
		}
		if repeated {
			action = ReviewRepeated
		}
	}
	if err := audit(ctx, tx, "webhook:"+cr.Provider, "review.changes_requested", &cr.WorkItemID, map[string]any{
		"repo": cr.Repo, "pr": cr.PR, "reviewer": cr.Reviewer, "action": string(action),
		"max_reworks": reworkCap(cr.MaxReworks),
	}); err != nil {
		return "", err
	}
	return action, tx.Commit(ctx)
}

// saysSomethingNew reports whether a review without a verdict holds a comment
// that no writing Round has received yet, each as its author last edited it.
func saysSomethingNew(ctx context.Context, tx pgx.Tx, cr ChangesRequested) (bool, error) {
	var asksIn []string
	if cr.AsksIn != nil {
		asksIn = make([]string, len(cr.AsksIn))
		for i, id := range cr.AsksIn {
			asksIn[i] = forgeReviewKey + id
		}
	}
	var says bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM work_item_reviews c
			WHERE c.work_item_id = $1 AND c.provider = $2 AND c.repo = $3 AND c.pr = $4 AND c.reviewer = $5
			  AND c.state = 'commented' AND c.shift_id IS NULL AND btrim(c.body) <> ''
			  AND ($6::text[] IS NULL OR split_part(c.review_key, '`+commentEdit+`', 1) = ANY ($6))
			  AND NOT EXISTS (SELECT 1 FROM agent_runs r
			      WHERE r.work_item_id = c.work_item_id AND r.writes AND r.shift_id IS NOT NULL AND r.started_at >= c.received_at))`,
		cr.WorkItemID, cr.Provider, cr.Repo, cr.PR, cr.Reviewer, asksIn).Scan(&says)
	return says, err
}

// ReviewStored reports whether the review the forge numbers reviewID is stored
// for a Work Item, as a request for changes or as one that asks nothing.
func (s *Store) ReviewStored(ctx context.Context, workItemID int64, provider, repo string, pr int, reviewID string) (bool, error) {
	var stored bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM work_item_reviews
			WHERE work_item_id = $1 AND provider = $2 AND repo = $3 AND pr = $4 AND review_key = $5)`,
		workItemID, provider, repo, pr, ChangesRequested{ReviewID: reviewID}.reviewKey()).Scan(&stored)
	return stored, err
}

// joinWritingRun gives the stored request reviewID to a writing Run that is
// briefed with it without a Round of its own, and reports whether there is one:
// a Run nobody claimed yet, the one that started with the comment the request
// was made in, or the one that works on what the same person asked in a comment
// of the same review.
func joinWritingRun(ctx context.Context, tx pgx.Tx, cr ChangesRequested, reviewID int64) (bool, error) {
	join := func(run string, args ...any) (bool, error) {
		tag, err := tx.Exec(ctx, `
			UPDATE work_item_reviews rv SET shift_id = has.shift_id, round = has.round
			FROM (`+run+`) has WHERE rv.id = $1`, append([]any{reviewID, cr.WorkItemID}, args...)...)
		return err == nil && tag.RowsAffected() > 0, err
	}
	joined, err := join(`
		SELECT r.shift_id, r.round FROM agent_runs r JOIN shifts sh ON sh.id = r.shift_id
		WHERE sh.work_item_id = $2 AND sh.closed_at IS NULL AND r.writes AND r.state = 'pending'
		ORDER BY r.id LIMIT 1 FOR UPDATE OF r SKIP LOCKED`)
	if err != nil || joined {
		return joined, err
	}
	if id := strings.TrimSpace(cr.CommentID); id != "" {
		return join(`
			SELECT r.shift_id, r.round FROM agent_runs r
			WHERE r.work_item_id = $2 AND r.writes AND r.shift_id IS NOT NULL AND r.started_at >= (
				SELECT max(c.received_at) FROM work_item_reviews c
				WHERE c.work_item_id = $2 AND c.provider = $3 AND c.repo = $4 AND c.pr = $5 AND c.state = 'commented'
				  AND (c.review_key = $6 OR starts_with(c.review_key, $6 || '`+commentEdit+`')))
			ORDER BY r.id LIMIT 1`, cr.Provider, cr.Repo, cr.PR, forgeReviewKey+id)
	}
	if strings.TrimSpace(cr.Body) != "" {
		return false, nil
	}
	return join(`
		SELECT asked.shift_id, asked.round FROM work_item_reviews asked
		JOIN agent_runs r ON r.shift_id = asked.shift_id AND r.round = asked.round AND r.writes
		WHERE asked.work_item_id = $2 AND asked.provider = $3 AND asked.repo = $4 AND asked.pr = $5 AND asked.reviewer = $6
		  AND asked.state = 'changes_requested' AND starts_with(asked.review_key, '`+forgeReviewKey+CommentRequestPrefix+`')
		  AND asked.received_at > now() - make_interval(secs => $7)
		  AND NOT EXISTS (
		      SELECT 1 FROM work_item_reviews c
		      WHERE c.work_item_id = $2 AND c.provider = $3 AND c.repo = $4 AND c.pr = $5 AND c.reviewer = $6
		        AND c.state = 'commented' AND c.received_at > r.started_at)
		ORDER BY r.id DESC LIMIT 1`, cr.Provider, cr.Repo, cr.PR, cr.Reviewer, sameReviewWithin.Seconds())
}

// repeatsLastRequest reports whether the stored request reviewID has no words
// of its own and follows another one of the same person that nobody works on,
// so its answer was already given.
func repeatsLastRequest(ctx context.Context, tx pgx.Tx, cr ChangesRequested, reviewID int64) (bool, error) {
	if strings.TrimSpace(cr.Body) != "" {
		return false, nil
	}
	var repeats bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM work_item_reviews
			WHERE work_item_id = $1 AND provider = $2 AND repo = $3 AND pr = $4 AND reviewer = $5 AND id <> $6
			  AND state = 'changes_requested' AND shift_id IS NULL AND received_at > now() - make_interval(secs => $7))`,
		cr.WorkItemID, cr.Provider, cr.Repo, cr.PR, cr.Reviewer, reviewID, sameReviewWithin.Seconds()).Scan(&repeats)
	return repeats, err
}

const maxForgeReviewIDLength = 128

// forgeReviewKey starts the key of a review the forge gave an id.
const forgeReviewKey = "forge:"

func (cr ChangesRequested) reviewKey() string {
	if id := strings.TrimSpace(cr.ReviewID); id != "" && len(id) <= maxForgeReviewIDLength {
		return forgeReviewKey + id
	}
	sum := sha256.Sum256([]byte(cr.Reviewer + "\x00" + cr.HeadSHA + "\x00" + cr.Body))
	return "digest:" + hex.EncodeToString(sum[:])
}

// ReviewComment is what a person who may send work back wrote on a Ploeg
// pull request without requesting changes.
type ReviewComment struct {
	WorkItemID int64
	Provider   string
	Repo       string
	PR         int
	Author     string
	Body       string
	// HeadSHA is the pull request head the comment was written on, empty when
	// the forge did not say.
	HeadSHA string
	// CommentID is the forge's own id for the comment, empty when the forge
	// sends none. It keeps a comment from being stored twice.
	CommentID string
	// Edited is set when Body may replace what the person wrote earlier under
	// the same CommentID. Without it a CommentID that is stored stays as it is.
	Edited bool
}

// AuditReviewCommented is the audit action of a stored comment.
const AuditReviewCommented = "review.commented"

// RecordReviewComment stores a person's comment for the next writing
// Round of its Work Item. It queues nothing: a comment alone starts no Run.
// An edited comment is stored next to its earlier text, so what a Run was
// briefed with stays known, and Runs from then on get the newest text only.
func (s *Store) RecordReviewComment(ctx context.Context, c ReviewComment) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	key := ChangesRequested{Reviewer: c.Author, Body: c.Body, HeadSHA: c.HeadSHA, ReviewID: c.CommentID}.reviewKey()
	if c.Edited {
		if key, err = editedCommentKey(ctx, tx, c, key); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO work_item_reviews (work_item_id, provider, repo, pr, reviewer, body, state, head_sha, review_key)
		VALUES ($1, $2, $3, $4, $5, $6, 'commented', NULLIF(left($7, 128), ''), $8)
		ON CONFLICT (work_item_id, provider, repo, pr, review_key) WHERE review_key IS NOT NULL DO NOTHING`,
		c.WorkItemID, c.Provider, c.Repo, c.PR, c.Author, c.Body, c.HeadSHA, key)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if err := audit(ctx, tx, "webhook:"+c.Provider, AuditReviewCommented, &c.WorkItemID, map[string]any{
		"repo": c.Repo, "pr": c.PR, "author": c.Author,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AuditCommentTakenBack is the audit action of a comment that people resolved
// or deleted before an agent read it.
const AuditCommentTakenBack = "review.comment_taken_back"

// TakeBackComment keeps the stored comment id out of the briefing of every Run
// that is claimed from now on. What an earlier Run was briefed with stays known.
func (s *Store) TakeBackComment(ctx context.Context, id int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var workItemID int64
	var c ReviewComment
	err = tx.QueryRow(ctx, `
		INSERT INTO work_item_reviews (work_item_id, provider, repo, pr, reviewer, body, state, head_sha, review_key)
		SELECT work_item_id, provider, repo, pr, reviewer, '', state, head_sha,
		       split_part(review_key, '`+commentEdit+`', 1) || '`+commentEdit+`' || id
		FROM work_item_reviews WHERE id = $1 AND state = 'commented' AND review_key IS NOT NULL
		ON CONFLICT (work_item_id, provider, repo, pr, review_key) WHERE review_key IS NOT NULL DO NOTHING
		RETURNING work_item_id, provider, repo, pr, reviewer`, id).Scan(&workItemID, &c.Provider, &c.Repo, &c.PR, &c.Author)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := audit(ctx, tx, "ploegd", AuditCommentTakenBack, &workItemID, map[string]any{
		"repo": c.Repo, "pr": c.PR, "author": c.Author,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// commentEdit separates the key of a comment from the digest of an edit of it.
const commentEdit = "@"

// editedCommentKey is the key the text of c is stored under: a key that is
// taken when the newest stored text of the comment says the same.
func editedCommentKey(ctx context.Context, tx pgx.Tx, c ReviewComment, key string) (string, error) {
	var newest, body string
	var id int64
	err := tx.QueryRow(ctx, `
		SELECT id, review_key, body FROM work_item_reviews
		WHERE work_item_id = $1 AND provider = $2 AND repo = $3 AND pr = $4
		  AND (review_key = $5 OR starts_with(review_key, $5 || $6))
		ORDER BY id DESC LIMIT 1`, c.WorkItemID, c.Provider, c.Repo, c.PR, key, commentEdit).Scan(&id, &newest, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return key, nil
	}
	if err != nil {
		return "", err
	}
	if body == c.Body {
		return newest, nil
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s", id, c.Body)))
	return key + commentEdit + hex.EncodeToString(sum[:8]), nil
}

// ReworkCaps returns a Team's cap on re-queues by requests for changes per
// Work Item. A result of zero or less means work.DefaultMaxReworks.
type ReworkCaps func(team string) int

// RequeueForPendingReview queues a Work Item that is awaiting review again
// when a request for changes is still pending on it, unless requests for
// changes have already queued it as often as its Team's cap allows. It
// reports whether the Work Item was queued. A nil caps applies
// work.DefaultMaxReworks to every Team.
func (s *Store) RequeueForPendingReview(ctx context.Context, workItemID int64, caps ReworkCaps) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var pending bool
	var team string
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (`+standingRequestsOn("$1")+`), team
		FROM work_items WHERE id = $1 FOR UPDATE`, workItemID).Scan(&pending, &team); err != nil {
		return false, err
	}
	if !pending {
		return false, nil
	}
	limit := 0
	if caps != nil {
		limit = caps(team)
	}
	result, err := requeueAwaitingReview(ctx, tx, workItemID, reworkCap(limit))
	if err != nil {
		return false, err
	}
	if result == requeueCapped {
		if err := audit(ctx, tx, "ploegd:shift-engine", "review.rework_capped", &workItemID,
			map[string]any{"max_reworks": reworkCap(limit)}); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	}
	if result != requeueDone {
		return false, nil
	}
	if err := audit(ctx, tx, "ploegd:shift-engine", "work_item.queued", &workItemID,
		map[string]any{"reason": requestedDuringShift}); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

type requeueResult int

const (
	requeueSkipped requeueResult = iota
	requeueDone
	requeueCapped
)

func reworkCap(limit int) int {
	if limit <= 0 {
		return work.DefaultMaxReworks
	}
	return limit
}

func requeueAwaitingReview(ctx context.Context, tx pgx.Tx, workItemID int64, limit int) (requeueResult, error) {
	var requeues int
	err := tx.QueryRow(ctx, `
		UPDATE work_items
		SET state = 'queued', attempts = 0, infra_failures = 0, next_eligible_at = NULL,
			review_requeues = review_requeues + 1, updated_at = now()
		WHERE id = $1 AND state = 'awaiting_review' AND NOT operator_owned AND review_requeues < $2
		RETURNING review_requeues`, workItemID, limit).Scan(&requeues)
	if err == nil {
		return requeueDone, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return requeueSkipped, err
	}
	var capped bool
	if err := tx.QueryRow(ctx, `
		SELECT state = 'awaiting_review' AND NOT operator_owned AND review_requeues >= $2
		FROM work_items WHERE id = $1`, workItemID, limit).Scan(&capped); err != nil {
		return requeueSkipped, err
	}
	if capped {
		return requeueCapped, nil
	}
	return requeueSkipped, nil
}

// requestedDuringShift is why a Work Item is queued again for a request for
// changes that arrived too late for the Shift that was running.
const requestedDuringShift = "a request for changes arrived while the previous Shift ran"

// withdrawnBy selects the approval that took the request for changes rv back:
// the same person approved the same pull request after it, by the time at.
func withdrawnBy(at string) string {
	return `
	SELECT 1 FROM pull_request_reviews approval
	JOIN pull_requests p ON p.id = approval.pull_request_id
	WHERE rv.state = 'changes_requested' AND approval.state = 'approved'
	  AND approval.reviewer = left(rv.reviewer, 256)
	  AND approval.received_at > rv.received_at AND approval.received_at <= ` + at + `
	  AND p.work_item_id = rv.work_item_id AND p.number = rv.pr AND p.repo_owner || '/' || p.repo_name = rv.repo`
}

// standingRequestsOn selects the requests for changes on a Work Item that no
// writing Round has received yet and that their reviewer did not take back.
func standingRequestsOn(workItemID string) string {
	return `
	SELECT rv.id FROM work_item_reviews rv
	WHERE rv.work_item_id = ` + workItemID + ` AND rv.shift_id IS NULL AND rv.state = 'changes_requested'
	  AND NOT EXISTS (` + withdrawnBy("now()") + `)`
}

// PendingReviews counts the requests for changes on a Work Item that no
// writing Round has received yet, without those their reviewer took back by
// approving the pull request.
func (s *Store) PendingReviews(ctx context.Context, workItemID int64) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM (`+standingRequestsOn("$1")+`) standing`, workItemID).Scan(&n)
	return n, err
}

// ReworkWithdrawnBy names the person whose approval took back the request for
// changes a Shift was opened for, and is empty when the Shift still has a
// reason to run: another request stands, a writing Run already started on it,
// or the Work Item was queued by anything else than a request for changes.
func (s *Store) ReworkWithdrawnBy(ctx context.Context, shiftID int64) (string, error) {
	var reviewer string
	err := s.pool.QueryRow(ctx, `
		SELECT taken.reviewer FROM shifts sh
		JOIN work_item_reviews taken ON taken.work_item_id = sh.work_item_id AND taken.shift_id IS NULL AND taken.state = 'changes_requested'
		WHERE sh.id = $1
		  AND NOT EXISTS (SELECT 1 FROM agent_runs r WHERE r.shift_id = sh.id AND r.writes)
		  AND NOT EXISTS (`+standingRequestsOn("sh.work_item_id")+`)
		  AND (SELECT a.action = 'review.changes_requested' OR a.detail->>'reason' = $2
		       FROM audit_log a
		       WHERE a.work_item_id = sh.work_item_id AND a.at <= sh.opened_at
		         AND (a.action IN ('work_item.queued', 'work_item.approved', '`+AuditWorkItemRequeued+`')
		              OR a.action = 'review.changes_requested' AND a.detail->>'action' = '`+string(ReviewRequeued)+`')
		       ORDER BY a.id DESC LIMIT 1)
		ORDER BY taken.id DESC LIMIT 1`, shiftID, requestedDuringShift).Scan(&reviewer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return reviewer, err
}

// ReviewNote is one person's request for changes, or their comment, as a Run
// receives it.
type ReviewNote struct {
	ID       int64
	Provider string
	Repo     string
	// CommentID is the forge's own id for a comment, empty when it sent none.
	CommentID string
	Reviewer  string
	PR        int
	Round     int
	Body      string
	// Comment is set when the person did not request changes.
	Comment bool
	// InComment is set on a request for changes a person made in a comment,
	// which is a ReviewNote of its own.
	InComment bool
	// WithoutVerdict is set on a request for changes a person made with a
	// review that has comments only, each a ReviewNote of its own.
	WithoutVerdict bool
	ReceivedAt     time.Time
}

// reviewsBriefedToRun selects what people wrote that a Run of Shift $1 at
// round $2 is briefed with, oldest first: those received by $3, or by now
// without it, each comment as its author last edited it by then. What an
// earlier Shift received stays open until a writing Run finished on it: one
// that ended stuck, failed or yielded left it for the next Shift. A Run that
// started after a comment arrived was briefed with it, also when the comment
// came too late to be bound to the Round. A request its reviewer took back by
// approving is left out, and so is a comment whose newest text is empty, which
// a person took back. The round it reports does not depend on a request being
// bound after the claim, so the claim and its replay read the same.
var reviewsBriefedToRun = `
	SELECT rv.id, rv.provider, rv.repo,
	       CASE WHEN rv.state = 'commented' AND starts_with(rv.review_key, '` + forgeReviewKey + `')
	            THEN substr(split_part(rv.review_key, '` + commentEdit + `', 1), length('` + forgeReviewKey + `') + 1) ELSE '' END,
	       rv.reviewer, rv.pr,
	       CASE WHEN rv.shift_id < sh.id THEN 1
	            WHEN rv.shift_id = sh.id THEN LEAST(rv.round, $2::int)
	            ELSE $2::int END,
	       rv.body, rv.state = 'commented',
	       rv.state = 'changes_requested' AND COALESCE(starts_with(rv.review_key, '` + forgeReviewKey + CommentRequestPrefix + `'), false),
	       rv.state = 'changes_requested' AND COALESCE(starts_with(rv.review_key, '` + forgeReviewKey + SubmittedReviewPrefix + `'), false), rv.received_at
	FROM shifts sh
	JOIN work_item_reviews rv ON rv.work_item_id = sh.work_item_id
	WHERE sh.id = $1 AND rv.received_at <= COALESCE($3, now())
	  AND NOT (rv.state = 'commented' AND rv.body = '')
	  AND NOT EXISTS (` + withdrawnBy("COALESCE($3, now())") + `)
	  AND NOT EXISTS (
	      SELECT 1 FROM work_item_reviews edit
	      WHERE edit.work_item_id = rv.work_item_id AND edit.provider = rv.provider AND edit.repo = rv.repo AND edit.pr = rv.pr
	        AND edit.id > rv.id AND edit.received_at <= COALESCE($3, now())
	        AND starts_with(edit.review_key, split_part(rv.review_key, '` + commentEdit + `', 1) || '` + commentEdit + `'))
	  AND NOT EXISTS (
	      SELECT 1 FROM agent_runs r
	      WHERE r.work_item_id = sh.work_item_id AND r.writes AND r.state = 'finished'
	        AND r.outcome NOT IN ('stuck', 'failed', 'yielded')
	        AND r.shift_id < sh.id
	        AND (r.shift_id > rv.shift_id OR (r.shift_id = rv.shift_id AND r.round >= rv.round) OR r.started_at >= rv.received_at))
	ORDER BY rv.id`

// ShiftReviews returns the requests for changes and the comments people made
// on the pull request that a Run of the Shift at round is briefed with now,
// oldest first.
func (s *Store) ShiftReviews(ctx context.Context, shiftID int64, round int) ([]ReviewNote, error) {
	return s.reviewsBriefedToRun(ctx, shiftID, round, nil)
}

func (s *Store) reviewsBriefedToRun(ctx context.Context, shiftID int64, round int, receivedBy *time.Time) ([]ReviewNote, error) {
	rows, err := s.pool.Query(ctx, reviewsBriefedToRun, shiftID, round, receivedBy)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReviewNote, error) {
		var n ReviewNote
		err := row.Scan(&n.ID, &n.Provider, &n.Repo, &n.CommentID, &n.Reviewer, &n.PR, &n.Round, &n.Body, &n.Comment, &n.InComment, &n.WithoutVerdict, &n.ReceivedAt)
		return n, err
	})
}

func bindPendingReviews(ctx context.Context, tx pgx.Tx, workItemID, shiftID int64, round int) error {
	_, err := tx.Exec(ctx, `
		UPDATE work_item_reviews SET shift_id = $2, round = $3
		WHERE work_item_id = $1 AND shift_id IS NULL`, workItemID, shiftID, round)
	return err
}

func repairKindName(k RepairKind) string {
	if k == RepairConflict {
		return string(RepairConflict)
	}
	return "failed_check"
}
