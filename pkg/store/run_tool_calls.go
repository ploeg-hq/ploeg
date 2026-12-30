package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/transcript"
)

// ReadToolCalls derives run_tool_calls for at most limit Runs whose transcript
// grew since it was last read, or was read by an older transcript.CallReader,
// and returns how many it read (ADR-0235). The newest Runs come first, so what
// works now does not wait for history.
func (s *Store) ReadToolCalls(ctx context.Context, limit int) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT run_id FROM run_transcript_totals
		WHERE calls_entries < entries OR calls_reader < $1 ORDER BY run_id DESC LIMIT $2`, transcript.CallReader, limit)
	if err != nil {
		return 0, err
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, err
	}
	var read int
	var failed []error
	for _, run := range runs {
		if err := s.readToolCallsOf(ctx, run); err != nil {
			if ctx.Err() != nil {
				return read, ctx.Err()
			}
			failed = append(failed, fmt.Errorf("tool calls of run %d: %w", run, err))
			continue
		}
		read++
	}
	return read, errors.Join(failed...)
}

func (s *Store) readToolCallsOf(ctx context.Context, runID int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var alone bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, "ploeg.run-tool-calls:"+strconv.FormatInt(runID, 10)).Scan(&alone); err != nil || !alone {
		return err
	}
	var entries int
	if err := tx.QueryRow(ctx, `SELECT entries FROM run_transcript_totals WHERE run_id = $1`, runID).Scan(&entries); err != nil {
		return err
	}
	told, err := toolEntries(ctx, tx, runID)
	if err != nil {
		return err
	}
	if err := putToolCalls(ctx, tx, runID, transcript.Calls(told)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE run_transcript_totals SET calls_entries = $2, calls_reader = $3 WHERE run_id = $1`, runID, entries, transcript.CallReader); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func toolEntries(ctx context.Context, tx pgx.Tx, runID int64) ([]transcript.Entry, error) {
	rows, err := tx.Query(ctx, `SELECT seq, at, kind, body FROM run_transcript_entries
		WHERE run_id = $1 AND kind IN ('tool_call', 'tool_output') ORDER BY seq`, runID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTranscriptEntry)
}

func scanTranscriptEntry(row pgx.CollectableRow) (transcript.Entry, error) {
	var e transcript.Entry
	var seq int64
	var at time.Time
	var kind string
	var body []byte
	if err := row.Scan(&seq, &at, &kind, &body); err != nil {
		return e, err
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return e, err
	}
	e.Seq, e.At, e.Kind = seq, at.UTC(), transcript.Kind(kind)
	return e, nil
}

func putToolCalls(ctx context.Context, tx pgx.Tx, runID int64, calls []transcript.Call) error {
	batch := &pgx.Batch{}
	for _, c := range calls {
		var finished *time.Time
		if !c.FinishedAt.IsZero() {
			finished = &c.FinishedAt
		}
		batch.Queue(`INSERT INTO run_tool_calls AS t (run_id, call_id, seq, started_at, finished_at, tool, kind, program, missing_program,
				skill, status, exit_code, symptom, failure, output_bytes)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			ON CONFLICT (run_id, call_id) DO UPDATE SET (seq, started_at, finished_at, tool, kind, program, missing_program, skill, status,
				exit_code, symptom, failure, output_bytes) = (excluded.seq, excluded.started_at, excluded.finished_at, excluded.tool, excluded.kind,
				excluded.program, excluded.missing_program, excluded.skill, excluded.status, excluded.exit_code, excluded.symptom, excluded.failure,
				excluded.output_bytes)
			WHERE t IS DISTINCT FROM excluded`,
			runID, c.ID, c.Seq, c.StartedAt, finished, c.Tool, c.Kind, c.Program, c.Missing, c.Skill, c.Status, c.ExitCode, string(c.Symptom), c.Failure(), c.OutputBytes)
	}
	return tx.SendBatch(ctx, batch).Close()
}
