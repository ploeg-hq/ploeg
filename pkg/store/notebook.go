package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/notes"
)

// Notebook keeps Work Item Notes in Ploeg's own database (ADR-0212). The
// outbox row is the note: writing it settles it, which gives it its place in
// the notes' order and what it does to the notes on its subject.
type Notebook struct{ Store *Store }

const (
	revisionPrefix = "notes-"
	// notebookLock serializes settling, so positions become visible in order
	// and two ploegds never decide on the same subject at once.
	notebookLock = "ploeg:notebook"
)

func revisionOf(seq int64) string { return revisionPrefix + strconv.FormatInt(seq, 10) }

func positionOf(revision string) (int64, error) {
	seq, err := strconv.ParseInt(strings.TrimPrefix(revision, revisionPrefix), 10, 64)
	if err != nil || !strings.HasPrefix(revision, revisionPrefix) {
		return 0, fmt.Errorf("%q is not a notebook revision", revision)
	}
	return seq, nil
}

// ScopeNotes reads the settled notes a Run in scope may be briefed with, its
// root's and its repository's, and the revision they were read at. The rows
// are not filtered: pass them to notes.ForRun.
func (b Notebook) ScopeNotes(ctx context.Context, rootWorkItemID int64, repository string) ([]notes.Note, string, error) {
	return b.read(ctx, `root_work_item_id = $1 OR ($2 <> '' AND level = 'repository' AND repository = $2)`, rootWorkItemID, repository)
}

// SubjectNotes reads every settled note on one subject, the read a new note
// on that subject is decided on.
func (b Notebook) SubjectNotes(ctx context.Context, subject string) ([]notes.Note, string, error) {
	return b.read(ctx, `subject = $1`, subject)
}

// Has reports whether the note with key is settled.
func (b Notebook) Has(ctx context.Context, key string) (bool, error) {
	var has bool
	err := b.Store.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM work_item_note_outbox
		WHERE note_key = $1 AND settled_seq IS NOT NULL)`, key).Scan(&has)
	return has, err
}

// Write settles note as decided against the notes at basedOn, the revision of
// the SubjectNotes read the decision came from, and returns its own revision.
// notes.ErrMoved means another note on the subject was settled since: read
// the subject again and decide again. A note already settled stays as it is.
func (b Notebook) Write(ctx context.Context, note notes.Note, d notes.Decision, basedOn string) (string, error) {
	note.Supersedes, note.Contradicts = d.Supersedes, d.Contradicts
	if err := note.Validate(); err != nil {
		return "", err
	}
	base, err := positionOf(basedOn)
	if err != nil {
		return "", err
	}
	tx, err := b.Store.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := lockNotebook(ctx, tx); err != nil {
		return "", err
	}
	var settled *int64
	var moved bool
	err = tx.QueryRow(ctx, `SELECT settled_seq, EXISTS (SELECT 1 FROM work_item_note_outbox o
			WHERE o.subject = $2 AND o.settled_seq > $3)
		FROM work_item_note_outbox WHERE note_key = $1`, note.Key, note.Subject, base).Scan(&settled, &moved)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", ErrNoteNotFound
	case err != nil:
		return "", err
	case settled != nil:
		return revisionOf(*settled), nil
	case moved:
		return "", notes.ErrMoved
	}
	seq, err := settleNote(ctx, tx, note.Key, note.Subject, d)
	if err != nil {
		return "", err
	}
	return revisionOf(seq), tx.Commit(ctx)
}

// TakeOver settles, oldest first, the notes an earlier notes graph already
// holds, so their history reads the same from the database. It decides each
// one as it was decided then, and does nothing once every such note is
// settled. A note that no longer passes the rules is skipped.
func (b Notebook) TakeOver(ctx context.Context) (settled, skipped int, err error) {
	tx, err := b.Store.pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := lockNotebook(ctx, tx); err != nil {
		return 0, 0, err
	}
	due, err := pendingNotes(ctx, tx, `written_at IS NOT NULL AND settled_seq IS NULL ORDER BY written_at, id`)
	if err != nil {
		return 0, 0, err
	}
	for _, p := range due {
		note := p.Note()
		if note.Validate() != nil {
			skipped++
			continue
		}
		existing, err := pendingNotes(ctx, tx, `subject = $1 AND settled_seq IS NOT NULL ORDER BY settled_seq`, note.Subject)
		if err != nil {
			return 0, 0, err
		}
		if _, err := settleNote(ctx, tx, note.Key, note.Subject, notes.Decide(note, asNotes(existing), p.RunStartedAt)); err != nil {
			return 0, 0, err
		}
		settled++
	}
	return settled, skipped, tx.Commit(ctx)
}

func lockNotebook(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, notebookLock)
	return err
}

func settleNote(ctx context.Context, tx pgx.Tx, key, subject string, d notes.Decision) (int64, error) {
	var seq int64
	if err := tx.QueryRow(ctx, `UPDATE work_item_note_outbox
		SET settled_seq = nextval('work_item_note_settlements'), supersedes = $2, subject = $3,
		    written_at = COALESCE(written_at, now()), claimed_until = NULL, last_error = ''
		WHERE note_key = $1 RETURNING settled_seq`, key, d.Supersedes, subject).Scan(&seq); err != nil {
		return 0, err
	}
	return seq, flagContradiction(ctx, tx, key, d.Contradicts)
}

func (b Notebook) read(ctx context.Context, where string, args ...any) ([]notes.Note, string, error) {
	tx, err := b.Store.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var seq int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(max(settled_seq), 0) FROM work_item_note_outbox`).Scan(&seq); err != nil {
		return nil, "", err
	}
	found, err := pendingNotes(ctx, tx, `settled_seq IS NOT NULL AND (`+where+`) ORDER BY settled_seq`, args...)
	if err != nil {
		return nil, "", err
	}
	return asNotes(found), revisionOf(seq), nil
}

func pendingNotes(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]PendingNote, error) {
	rows, err := tx.Query(ctx, `SELECT `+pendingNoteColumns+` FROM work_item_note_outbox WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingNote
	for rows.Next() {
		n, err := scanPendingNote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func asNotes(pending []PendingNote) []notes.Note {
	out := make([]notes.Note, 0, len(pending))
	for _, p := range pending {
		out = append(out, p.Note())
	}
	return out
}
