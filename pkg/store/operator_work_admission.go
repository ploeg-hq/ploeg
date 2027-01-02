package store

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// ErrRequestConflict reports that a consumer reused a request identity with
// another payload or actor, or one that already names an Operator Execution.
var ErrRequestConflict = errors.New("admission request conflicts with an earlier request")

// ErrComparisonRefused reports that an Admission named a Work Item it cannot
// be another version of: none with that id, or one of another Team,
// repository, base branch or kind.
var ErrComparisonRefused = errors.New("admission names no Work Item it can be compared with")

// OperatorWorkAdmissionRouteRule is the route rule pinned on a Work Item an
// Operator Consumer admitted.
const OperatorWorkAdmissionRouteRule = "operator-admission"

// AdmitOperatorWorkItem is the request through which an Operator Consumer
// admits a manual-origin Work Item that ploeg-worker executes (ADR-0102).
type AdmitOperatorWorkItem struct {
	RequestID   string   `json:"requestId"`
	Team        string   `json:"team"`
	Target      string   `json:"target"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	BudgetUSD   *float64 `json:"budgetUsd,omitempty"`
	// Harness is the requested Harness key and Model the requested model
	// alias (ADR-0098, ADR-0103); empty requests each Role's default.
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
	// Kind is what the Work Item may deliver (ADR-0194); empty is
	// work.KindChange. A prepare_repository Admission carries no title or
	// description: Ploeg sets both.
	Kind work.Kind `json:"kind,omitempty"`
	// ComparedWith is the id of the Work Item this one is another version of
	// (ADR-0215); empty for work that is compared with nothing.
	ComparedWith string `json:"comparedWith,omitempty"`
}

// OperatorWorkAdmission is an admitted Work Item as its consumer reads it.
// ShiftID and PoolUSD describe the Work Item's most recent Shift and are nil
// before one opens.
type OperatorWorkAdmission struct {
	WorkItemID int64
	Team       string
	State      work.State
	BudgetUSD  float64
	ShiftID    *int64
	PoolUSD    *float64
	Created    bool
	Kind       work.Kind
}

func (in AdmitOperatorWorkItem) fingerprint() string {
	in.RequestID = ""
	switch in.Kind {
	case work.KindChange:
		in.Kind = ""
	case work.KindPrepareRepository:
		in.Title, in.Description = "", ""
	}
	return executionFingerprint(in)
}

// AdmitOperatorWorkItem records an Admission and its queued, not
// operator-owned Work Item in one transaction. A replay with the same actor
// and payload returns the admitted Work Item without changing it; any other
// reuse of the request identity is ErrRequestConflict.
func (s *Store) AdmitOperatorWorkItem(ctx context.Context, consumer, actor string, input AdmitOperatorWorkItem, target work.Target, budgetUSD float64) (OperatorWorkAdmission, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OperatorWorkAdmission{}, err
	}
	defer tx.Rollback(ctx)
	key := consumer + ":" + input.RequestID
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, key); err != nil {
		return OperatorWorkAdmission{}, err
	}
	fingerprint := input.fingerprint()
	var priorActor, priorFingerprint string
	var itemID int64
	err = tx.QueryRow(ctx, `SELECT actor,fingerprint,work_item_id FROM operator_work_admissions WHERE consumer=$1 AND request_id=$2`, consumer, input.RequestID).Scan(&priorActor, &priorFingerprint, &itemID)
	if err == nil {
		if priorActor != actor || priorFingerprint != fingerprint {
			return OperatorWorkAdmission{}, ErrRequestConflict
		}
		if err = tx.Commit(ctx); err != nil {
			return OperatorWorkAdmission{}, err
		}
		return s.AdmittedWorkItem(ctx, itemID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return OperatorWorkAdmission{}, err
	}
	kind := input.Kind
	if kind == "" {
		kind = work.KindChange
	}
	if kind == work.KindPrepareRepository {
		if err = lockOpenPrepare(ctx, tx, target); err != nil {
			return OperatorWorkAdmission{}, err
		}
	}
	comparison, err := comparisonOf(ctx, tx, input, target)
	if err != nil {
		return OperatorWorkAdmission{}, err
	}
	person, proof, act := ActingPersonProof(ctx, actor)
	err = tx.QueryRow(ctx, `INSERT INTO work_items(provider,external_id,revision,team,state,origin,title,description,
		target_forge,target_owner,target_repo,target_base_branch,route_rule,budget_usd,harness_requested,model_requested,acts_for,acts_for_proof,acts_for_act,kind,compared_with)
	VALUES('manual',$1,$2,$3,'queued','operator',$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,''),NULLIF($13,''),$14,$15,$16,$17,$18)
	ON CONFLICT (provider,external_id) DO NOTHING RETURNING id`,
		key, fingerprint, input.Team, input.Title, input.Description,
		target.Forge, target.Owner, target.Repo, target.BaseBranch, OperatorWorkAdmissionRouteRule, budgetUSD, input.Harness, input.Model,
		person, proof, act, string(kind), comparison).Scan(&itemID)
	if errors.Is(err, pgx.ErrNoRows) {
		return OperatorWorkAdmission{}, ErrRequestConflict
	}
	if isUniqueViolation(err, openPrepareIndex) {
		return OperatorWorkAdmission{}, &PrepareInProgressError{}
	}
	if err != nil {
		return OperatorWorkAdmission{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO operator_work_admissions(consumer,request_id,actor,fingerprint,work_item_id) VALUES($1,$2,$3,$4,$5)`,
		consumer, input.RequestID, actor, fingerprint, itemID); err != nil {
		return OperatorWorkAdmission{}, err
	}
	details := map[string]any{"request_id": input.RequestID, "team": input.Team}
	if input.Harness != "" {
		details["harness"] = input.Harness
	}
	if input.Model != "" {
		details["model"] = input.Model
	}
	if kind != work.KindChange {
		details["kind"] = string(kind)
	}
	if comparison != nil {
		details["compared_with"] = *comparison
	}
	if err = audit(ctx, tx, "operator:"+consumer+":"+actor, "operator.work_item.admitted", &itemID, details); err != nil {
		return OperatorWorkAdmission{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return OperatorWorkAdmission{}, err
	}
	admitted, err := s.AdmittedWorkItem(ctx, itemID)
	admitted.Created = true
	return admitted, err
}

// comparisonOf is the first Work Item of the comparison an Admission joins,
// or nil when it joins none. Every version is recorded against that first
// one, whichever version the Admission named.
func comparisonOf(ctx context.Context, tx pgx.Tx, in AdmitOperatorWorkItem, target work.Target) (*int64, error) {
	if in.ComparedWith == "" {
		return nil, nil
	}
	named, err := strconv.ParseInt(in.ComparedWith, 10, 64)
	if err != nil {
		return nil, ErrComparisonRefused
	}
	var first int64
	err = tx.QueryRow(ctx, `SELECT COALESCE(compared_with, id) FROM work_items
		WHERE id = $1 AND team = $2 AND kind = $3 AND target_forge = $4
		  AND lower(target_owner) = lower($5) AND lower(target_repo) = lower($6) AND target_base_branch = $7`,
		named, in.Team, string(work.KindChange), target.Forge, target.Owner, target.Repo, target.BaseBranch).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrComparisonRefused
	}
	return &first, err
}

// AdmittedWorkItem reads an admitted Work Item's state, allotment and most
// recent Shift.
func (s *Store) AdmittedWorkItem(ctx context.Context, workItemID int64) (OperatorWorkAdmission, error) {
	a := OperatorWorkAdmission{WorkItemID: workItemID}
	err := s.pool.QueryRow(ctx, `SELECT w.team,w.state,w.budget_usd::float8,sh.id,sh.budget::float8,w.kind
		FROM work_items w LEFT JOIN LATERAL (SELECT id,budget FROM shifts WHERE work_item_id=w.id ORDER BY id DESC LIMIT 1) sh ON true
		WHERE w.id=$1`, workItemID).Scan(&a.Team, &a.State, &a.BudgetUSD, &a.ShiftID, &a.PoolUSD, &a.Kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrWorkItemNotFound
	}
	return a, err
}

// OperatorWorkAdmitted reports whether the consumer already used requestID for
// an Admission, so a replay is answered without checking the request again.
func (s *Store) OperatorWorkAdmitted(ctx context.Context, consumer, requestID string) (bool, error) {
	var admitted bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM operator_work_admissions WHERE consumer=$1 AND request_id=$2)`, consumer, requestID).Scan(&admitted)
	return admitted, err
}

// ActingPerson is the person an operator request acts for (ADR-0108,
// ADR-0112): X-Ploeg-Acting-User when the consumer acts on a person's
// behalf, else the actor.
func ActingPerson(ctx context.Context, actor string) string {
	if a, ok := AttributionFrom(ctx); ok && a.ActingUser != "" {
		return a.ActingUser
	}
	return actor
}

// ActingPersonProof is ActingPerson with how Ploeg knows them (ADR-0156):
// "proven" when a verified person token named them, else "asserted", and the
// person token's act.sub. A person named by X-Ploeg-Acting-User is asserted.
func ActingPersonProof(ctx context.Context, actor string) (person, proof, act string) {
	person = ActingPerson(ctx, actor)
	if person == "" {
		return "", "", ""
	}
	if a, ok := AttributionFrom(ctx); ok && a.ActingUser == "" && a.Proof == "proven" {
		return person, "proven", a.Act
	}
	return person, "asserted", ""
}
