package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// RecordRunMessages keeps what the agent of a running Run says to other
// agents (ADR-0220) and returns how many of said were new. A key the Run used
// before changes nothing, and a Run keeps at most work.MaxRunMessages.
func (s *Store) RecordRunMessages(ctx context.Context, runToken string, said []work.RunMessage) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var runID, workItemID int64
	var kept int
	err = tx.QueryRow(ctx, `SELECT id, work_item_id FROM agent_runs WHERE run_token = $1 AND state = 'running' FOR UPDATE`, runToken).Scan(&runID, &workItemID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrUnknownRun
	}
	if err != nil {
		return 0, err
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM run_messages WHERE run_id = $1`, runID).Scan(&kept); err != nil {
		return 0, err
	}
	added := 0
	for _, m := range said {
		text := clipRunes(readable(m.Text), work.MaxRunMessageRunes)
		if text == "" || kept+added == work.MaxRunMessages {
			continue
		}
		tag, err := tx.Exec(ctx, `INSERT INTO run_messages (run_id, work_item_id, message_key, addressee, text)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (run_id, message_key) DO NOTHING`,
			runID, workItemID, m.Key, clipRunes(strings.Join(strings.Fields(readable(m.To)), " "), work.MaxAddresseeRunes), text)
		if err != nil {
			return 0, err
		}
		added += int(tag.RowsAffected())
	}
	return added, tx.Commit(ctx)
}

// readable is text an agent wrote without credentials and without the control
// characters that no reader shows and the database does not store.
func readable(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, transcript.WithoutKeys(strings.ToValidUTF8(text, "")))
}

// TellOthersCite names the one reminder a Run's agent gets to say what others
// need to know.
const TellOthersCite = "agents beside you"

// maxNamedOthers is how many Work Items a silent Run is told are beside it.
const maxNamedOthers = 10

// OthersBesideSilentRun lists the Work Items that are being worked on in the
// Team or the repository of a running Run, oldest Shift first, and none once
// the Run's agent said something to others. Versions of its own task are left
// out (ADR-0215).
func (s *Store) OthersBesideSilentRun(ctx context.Context, runToken string) ([]work.WorkItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT w.provider, w.external_id, left(w.title, 200)
		FROM agent_runs r JOIN work_items me ON me.id = r.work_item_id JOIN shifts mine ON mine.id = r.shift_id
		JOIN shifts sh ON sh.closed_at IS NULL AND sh.work_item_id <> me.id JOIN work_items w ON w.id = sh.work_item_id
		WHERE r.run_token = $1 AND r.state = 'running' AND `+familySQL("w")+` <> `+familySQL("me")+`
		  AND NOT EXISTS (SELECT 1 FROM run_messages m WHERE m.run_id = r.id)
		  AND (sh.team = mine.team OR (me.target_repo <> '' AND w.target_forge = me.target_forge
			AND lower(w.target_owner) = lower(me.target_owner) AND lower(w.target_repo) = lower(me.target_repo)))
		ORDER BY sh.opened_at, sh.id LIMIT $2`, runToken, maxNamedOthers)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (work.WorkItem, error) {
		var w work.WorkItem
		err := row.Scan(&w.Provider, &w.ExternalID, &w.Title)
		return w, err
	})
}

const maxListedMessages = 200

// saidMessages are the newest messages the Runs of a Work Item sent to other
// agents, oldest first.
func saidMessages(ctx context.Context, q querier, workItemID int64) ([]work.SaidMessage, error) {
	rows, err := q.Query(ctx, `SELECT m.id::text, r.id::text, r.shift_id::text, COALESCE(r.role, ''), r.round, m.addressee, m.text, m.said_at
		FROM (SELECT * FROM run_messages WHERE work_item_id = $1 ORDER BY id DESC LIMIT $2) m
		JOIN agent_runs r ON r.id = m.run_id ORDER BY m.id`, workItemID, maxListedMessages)
	if err != nil {
		return nil, err
	}
	messages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (work.SaidMessage, error) {
		var m work.SaidMessage
		err := row.Scan(&m.ID, &m.RunID, &m.ShiftID, &m.Role, &m.Round, &m.To, &m.Text, &m.SaidAt)
		m.SaidAt = m.SaidAt.UTC()
		return m, err
	})
	if messages == nil {
		messages = []work.SaidMessage{}
	}
	return messages, err
}

// WhileWorking returns what a running Run's agent should be told now and has
// not been told yet, oldest first: instructions people left and answers they
// gave since its claim, and others, which the caller read. told are the
// Cites the agent was told since the last call; they are recorded on the Run
// and never returned again.
func (s *Store) WhileWorking(ctx context.Context, runToken string, told []string, others []work.BoardChange) ([]work.BoardChange, error) {
	run, err := s.loadBoardRun(ctx, runToken)
	if err != nil {
		return nil, err
	}
	open := slices.Clone(others)
	for _, read := range []func(context.Context, boardRun) ([]work.BoardChange, error){s.boardOperatorNotes, s.boardQuestionAnswers} {
		changes, err := read(ctx, run)
		if err != nil {
			return nil, err
		}
		open = append(open, changes...)
	}
	heard, err := s.toldWhileWorking(ctx, run.id)
	if err != nil {
		return nil, err
	}
	told = slices.DeleteFunc(slices.Clone(told), func(cite string) bool { return heard[cite] })
	if err := s.recordTold(ctx, run, told, open); err != nil {
		return nil, err
	}
	for _, cite := range told {
		heard[cite] = true
	}
	open = slices.DeleteFunc(open, func(c work.BoardChange) bool { return heard[c.Cite] })
	slices.SortStableFunc(open, func(a, b work.BoardChange) int { return a.At.Compare(b.At) })
	return open, nil
}

func (s *Store) recordTold(ctx context.Context, run boardRun, told []string, open []work.BoardChange) error {
	if len(told) == 0 {
		return nil
	}
	changes := make([]work.BoardChange, 0, len(told))
	for _, cite := range told {
		i := slices.IndexFunc(open, func(c work.BoardChange) bool { return c.Cite == cite })
		if i < 0 {
			kind := work.BoardOverlap
			if cite == TellOthersCite {
				kind = work.BoardTellOthers
			}
			changes = append(changes, work.BoardChange{Source: work.SourcePloeg, Kind: kind, Cite: cite, Summary: "It no longer held when the agent was told."})
			continue
		}
		kept := open[i]
		kept.Edits = nil
		changes = append(changes, kept)
	}
	versions, err := json.Marshal(run.since)
	if err != nil {
		return err
	}
	body, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO run_board_catch_ups (run_id, checkpoint, delivery, versions, changes, digest)
		VALUES ($1, $2, $3, $4, $5, $6)`, run.id, work.CatchUpWhileWorking, work.DeliveryMessage, versions, body, changesDigest(changes))
	return err
}

func (s *Store) toldWhileWorking(ctx context.Context, runID int64) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT c->>'cite' FROM run_board_catch_ups, jsonb_array_elements(changes) c
		WHERE run_id = $1 AND checkpoint = $2`, runID, work.CatchUpWhileWorking)
	if err != nil {
		return nil, err
	}
	cites, err := pgx.CollectRows(rows, pgx.RowTo[string])
	heard := make(map[string]bool, len(cites))
	for _, c := range cites {
		heard[c] = true
	}
	return heard, err
}

// WorkItemOfRun returns the Work Item and the Team of a running Run and
// whether the Run writes.
func (s *Store) WorkItemOfRun(ctx context.Context, runToken string) (workItemID int64, team string, writes bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT work_item_id, team, writes FROM agent_runs WHERE run_token = $1 AND state = 'running'`, runToken).Scan(&workItemID, &team, &writes)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", false, ErrUnknownRun
	}
	return workItemID, team, writes, err
}
