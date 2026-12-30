package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/changeproof"
)

// ChangeProofState is how far Ploeg is with what shows a change (ADR-0217).
type ChangeProofState string

const (
	// ChangeProofDescribed means the pull request names its proof and the
	// repository has no CI job that shows it.
	ChangeProofDescribed ChangeProofState = "described"
	// ChangeProofMaking means the CI job runs, or waits for its turn.
	ChangeProofMaking ChangeProofState = "making"
	// ChangeProofMade means the CI job left something to look at.
	ChangeProofMade ChangeProofState = "made"
	// ChangeProofMissing means the CI job left nothing to look at; the reason
	// says why.
	ChangeProofMissing ChangeProofState = "missing"
)

// ChangeProof is what shows the change of one pull request head. Forge is the
// instance the pull request is on, as Ploeg's configuration names it.
type ChangeProof struct {
	ShiftID      int64
	WorkItemID   int64
	Forge        string
	Repo         string
	PullRequest  int
	HeadSHA      string
	State        ChangeProofState
	JobID        int64
	JobURL       string
	Reason       string
	Proof        changeproof.Proof
	WaitingSince time.Time
	SettledAt    *time.Time
	// Waited is how long ago WaitingSince was, by the database clock.
	Waited time.Duration
}

// Settled reports whether nothing more is made for this head.
func (p ChangeProof) Settled() bool { return p.State != ChangeProofMaking }

const (
	maxProofReason = 600
	proofColumns   = `shift_id, work_item_id, forge, repo, pull_request, head_sha, state, coalesce(job_id, 0), job_url, reason, proof,
		waiting_since, settled_at, extract(epoch FROM now() - waiting_since)::double precision`
)

func scanChangeProof(row pgx.Row) (ChangeProof, bool, error) {
	var (
		p      ChangeProof
		raw    []byte
		waited float64
	)
	err := row.Scan(&p.ShiftID, &p.WorkItemID, &p.Forge, &p.Repo, &p.PullRequest, &p.HeadSHA, &p.State, &p.JobID, &p.JobURL, &p.Reason, &raw,
		&p.WaitingSince, &p.SettledAt, &waited)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChangeProof{}, false, nil
	}
	if err != nil {
		return ChangeProof{}, false, err
	}
	if err := json.Unmarshal(raw, &p.Proof); err != nil {
		return ChangeProof{}, false, fmt.Errorf("decode change proof: %w", err)
	}
	p.Waited = time.Duration(waited * float64(time.Second))
	return p, true, nil
}

// ChangeProof returns the proof of headSHA in shiftID, and whether there is one.
func (s *Store) ChangeProof(ctx context.Context, shiftID int64, headSHA string) (ChangeProof, bool, error) {
	return scanChangeProof(s.pool.QueryRow(ctx, `SELECT `+proofColumns+` FROM change_proofs
		WHERE shift_id = $1 AND head_sha = left($2, 128)`, shiftID, headSHA))
}

// SaveChangeProof stores p for its Shift and head. The wait it began with stays,
// and a proof that is settled does not change any more.
func (s *Store) SaveChangeProof(ctx context.Context, p ChangeProof) error {
	raw, err := json.Marshal(p.Proof)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO change_proofs (shift_id, head_sha, work_item_id, forge, repo, pull_request, state, job_id, job_url, reason, proof, settled_at)
		VALUES ($1, left($2, 128), $3, $4, $5, $6, $7, nullif($8, 0), left($9, 2048), left($10, $11), $12, CASE WHEN $7 <> 'making' THEN now() END)
		ON CONFLICT (shift_id, head_sha) DO UPDATE SET state = EXCLUDED.state, job_id = EXCLUDED.job_id, job_url = EXCLUDED.job_url,
			reason = EXCLUDED.reason, proof = EXCLUDED.proof, settled_at = EXCLUDED.settled_at
		WHERE change_proofs.state = 'making'`,
		p.ShiftID, p.HeadSHA, p.WorkItemID, p.Forge, p.Repo, p.PullRequest, string(p.State), p.JobID, p.JobURL, p.Reason, maxProofReason, raw)
	return err
}

// WorkItemChangeProof returns the newest proof of headSHA for a Work Item one of
// teams may read, or ErrOperatorNotFound. Nil teams reads every Work Item.
func (s *Store) WorkItemChangeProof(ctx context.Context, workItemID int64, teams []string, headSHA string) (ChangeProof, error) {
	p, found, err := scanChangeProof(s.pool.QueryRow(ctx, `SELECT `+proofColumns+` FROM change_proofs
		WHERE work_item_id = $1 AND head_sha = $3
			AND EXISTS (SELECT 1 FROM work_items w WHERE w.id = $1 AND ($2::text[] IS NULL OR w.team = ANY($2)))
		ORDER BY waiting_since DESC LIMIT 1`, workItemID, teams, headSHA))
	if err == nil && !found {
		err = ErrOperatorNotFound
	}
	return p, err
}

const newestChangeProof = `SELECT ` + proofColumns + ` FROM change_proofs WHERE work_item_id = $1 ORDER BY waiting_since DESC LIMIT 1`

// FactsChangeProof is a ChangeProof as the operator API gives it. Film, Before,
// After and a criterion's Picture are names to ask the file for, not paths.
type FactsChangeProof struct {
	PullRequest int                  `json:"pullRequest"`
	Commit      string               `json:"commit"`
	State       ChangeProofState     `json:"state"`
	Reason      string               `json:"reason,omitempty"`
	JobURL      string               `json:"jobUrl,omitempty"`
	Since       time.Time            `json:"since"`
	SettledAt   *time.Time           `json:"settledAt"`
	Criteria    []FactsProvenOutcome `json:"criteria"`
	NotChanged  string               `json:"notChanged,omitempty"`
	MadeUp      string               `json:"madeUp,omitempty"`
	Note        string               `json:"note,omitempty"`
	Film        string               `json:"film,omitempty"`
	Before      string               `json:"before,omitempty"`
	After       string               `json:"after,omitempty"`
}

// FactsProvenOutcome is one acceptance criterion with its proof.
type FactsProvenOutcome struct {
	DoneWhen string                 `json:"doneWhen"`
	Proof    string                 `json:"proof,omitempty"`
	Where    string                 `json:"where,omitempty"`
	Result   changeproof.Result     `json:"result,omitempty"`
	Test     changeproof.TestResult `json:"test,omitempty"`
	Note     string                 `json:"note,omitempty"`
	Seconds  *float64               `json:"seconds,omitempty"`
	Picture  string                 `json:"picture,omitempty"`
}

func (p ChangeProof) facts() *FactsChangeProof {
	named := func(name string) string {
		if p.Proof.File(name) == "" {
			return ""
		}
		return name
	}
	f := FactsChangeProof{PullRequest: p.PullRequest, Commit: p.HeadSHA, State: p.State, Reason: p.Reason, JobURL: p.JobURL,
		Since: p.WaitingSince.UTC(), SettledAt: p.SettledAt, Criteria: []FactsProvenOutcome{}, NotChanged: p.Proof.NotChanged,
		MadeUp: p.Proof.MadeUp, Note: p.Proof.Note, Film: named(changeproof.FilmName), Before: named(changeproof.BeforeName),
		After: named(changeproof.AfterName)}
	for i, c := range p.Proof.Criteria {
		f.Criteria = append(f.Criteria, FactsProvenOutcome{DoneWhen: c.DoneWhen, Proof: c.Proof, Where: c.Where, Result: c.Result, Test: c.Test,
			Note: c.Note, Seconds: c.Seconds, Picture: named(changeproof.PictureName(i + 1))})
	}
	return &f
}
