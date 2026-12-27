package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A note is what the operator tells a task's developer at its next wake
// (cage task note), for a task that has started, whose text can no longer
// be revised.
//
// It is kept as a timer with no time, whose Ref is the text. The task's
// name is in the kind, not in the task column: what drops a task's timers (a
// retry, a design question) would drop the note with them, unread.
const notePrefix = "note/"

// ErrNoNote means no note waits for the task's developer.
var ErrNoNote = errors.New("no note waits for the task's developer")

// SetNote leaves the note for the developer of the task, which has started
// and not ended, in place of one not given yet.
func (s *Store) SetNote(ctx context.Context, name, text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("the note is empty")
	}
	if err := checkBody("note", text); err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var st State
		err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE name = ?", name).Scan(&st)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		if err != nil {
			return err
		}
		if st != Running && st != PROpen && st != ReviewStuck {
			return fmt.Errorf("%s is %s: %w", name, st, ErrNotUnderWay)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO timers (kind, ref, created_at) VALUES (?, ?, ?)
			ON CONFLICT (kind, task) DO UPDATE SET ref = excluded.ref`, notePrefix+name, text, stamp(time.Now()))
		return err
	})
}

// ErrNotUnderWay means the task has not started, waits for a design
// decision, or has ended: no wake would give its developer a note.
var ErrNotUnderWay = errors.New("a note is only for a task that has started and not ended")

// TakeNote takes the note that waits for the task's developer out of the
// store: to give it, or for the operator who takes it back. Of the two at
// once, one gets it and the other is told ErrNoNote.
func (s *Store) TakeNote(ctx context.Context, name string) (text string, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE name = ?", name).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		err := tx.QueryRowContext(ctx, "SELECT ref FROM timers WHERE kind = ?", notePrefix+name).Scan(&text)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", name, ErrNoNote)
		}
		if err != nil {
			return err
		}
		return dropNote(ctx, tx, name)
	})
	return text, err
}

// PutBackNote puts back a note that was taken to be given, when the
// developer did not start. One left since stays in its place, and a task
// that is not under way any more needs none.
func (s *Store) PutBackNote(ctx context.Context, name, text string) error {
	if text == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO timers (kind, ref, created_at)
		SELECT ?, ?, ? FROM tasks WHERE name = ? AND state IN (?, ?, ?)
		ON CONFLICT (kind, task) DO NOTHING`, notePrefix+name, text, stamp(time.Now()), name, Running, PROpen, ReviewStuck)
	return err
}

// NoteOf is the note that waits for the task's developer; "" for none.
func (s *Store) NoteOf(ctx context.Context, name string) (string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, "SELECT ref FROM timers WHERE kind = ?", notePrefix+name).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return text, err
}

func dropNote(ctx context.Context, tx *sql.Tx, name string) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM timers WHERE kind = ?", notePrefix+name)
	return err
}

// notesOf are the notes that wait, by task. One that an older cage left on
// a task it ended is not read.
func notesOf(ctx context.Context, db *sql.DB) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT t.name, t.state, n.ref FROM timers n JOIN tasks t ON n.kind = ? || t.name", notePrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, text string
		var st State
		if err := rows.Scan(&name, &st, &text); err != nil {
			return nil, err
		}
		if !st.Ended() {
			out[name] = text
		}
	}
	return out, rows.Err()
}
