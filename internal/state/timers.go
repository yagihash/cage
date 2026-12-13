package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// A Timer is something the dispatcher does at a time. It is a row of the
// store, so that it outlives cage up: a timer that came due while cage up
// was stopped is handled once, at the first round after.
//
// A timer is for a kind of thing (Kind: the dispatcher knows what each does)
// and, if it is about a task, that task. There is one timer of a kind for a
// task (or for no task, Task ""), so that making it again moves it.
//
// A timer with no Due is kept, and does not come due: its kind uses N, the
// times it has fired, to remember something across the times it is made
// again (the retries of a review_stuck task).
type Timer struct {
	ID   int64
	Kind string
	Task string // "" for a timer that is about no task
	// Due is when the timer fires; the zero time is a timer that waits
	// to be made again.
	Due time.Time
	// Every is the interval of a timer that repeats: it is moved on by it
	// each time it fires. Zero fires once, and is then done.
	Every time.Duration
	// N is how many times the timer has fired.
	N int
	// Ref is what the timer is about (a head, for example). A timer made
	// again with another Ref starts counting again: N goes back to 0.
	Ref string
}

const timersTable = `CREATE TABLE timers (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	kind       TEXT NOT NULL,
	task       TEXT NOT NULL DEFAULT '',
	due_at     TEXT NOT NULL DEFAULT '',
	every_s    INTEGER NOT NULL DEFAULT 0 CHECK (every_s >= 0),
	n          INTEGER NOT NULL DEFAULT 0,
	ref        TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	UNIQUE (kind, task)
)`

const timerColumns = "id, kind, task, due_at, every_s, n, ref"

func scanTimer(sc interface{ Scan(...any) error }) (Timer, error) {
	var t Timer
	var due string
	var every int64
	if err := sc.Scan(&t.ID, &t.Kind, &t.Task, &due, &every, &t.N, &t.Ref); err != nil {
		return t, err
	}
	t.Every = time.Duration(every) * time.Second
	if due != "" {
		var err error
		if t.Due, err = time.Parse(time.RFC3339, due); err != nil {
			return t, fmt.Errorf("timer %d: %w", t.ID, err)
		}
	}
	return t, nil
}

func stampOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return stamp(t)
}

// SetTimer makes the timer of its kind and task, or moves it to the due and
// the interval: the times it has fired are kept, if its Ref is the same.
// Only its Kind, Task, Due, Every and Ref are read.
func (s *Store) SetTimer(ctx context.Context, t Timer) (Timer, error) {
	if t.Kind == "" || t.Every < 0 {
		return Timer{}, errors.New("a timer has a kind and no negative interval")
	}
	var out Timer
	err := s.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO timers (kind, task, due_at, every_s, ref, created_at) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (kind, task) DO UPDATE SET due_at = excluded.due_at, every_s = excluded.every_s,
				n = CASE WHEN ref = excluded.ref THEN n ELSE 0 END, ref = excluded.ref`,
			t.Kind, t.Task, stampOrEmpty(t.Due), int64(t.Every/time.Second), t.Ref, stamp(time.Now()))
		if err != nil {
			return err
		}
		out, err = scanTimer(tx.QueryRowContext(ctx, "SELECT "+timerColumns+" FROM timers WHERE kind = ? AND task = ?", t.Kind, t.Task))
		return err
	})
	return out, err
}

// TimerOf is the timer of the kind for the task; ok is false when there is
// none.
func (s *Store) TimerOf(ctx context.Context, kind, task string) (t Timer, ok bool, err error) {
	t, err = scanTimer(s.db.QueryRowContext(ctx, "SELECT "+timerColumns+" FROM timers WHERE kind = ? AND task = ?", kind, task))
	if errors.Is(err, sql.ErrNoRows) {
		return Timer{}, false, nil
	}
	return t, err == nil, err
}

func (s *Store) timers(ctx context.Context, where string, args ...any) ([]Timer, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+timerColumns+" FROM timers WHERE "+where+" ORDER BY due_at, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Timer
	for rows.Next() {
		t, err := scanTimer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DueTimers are the timers that are due at now, the earliest first.
func (s *Store) DueTimers(ctx context.Context, now time.Time) ([]Timer, error) {
	return s.timers(ctx, "due_at <> '' AND due_at <= ?", stamp(now))
}

// TaskTimers are the task's timers that have a time, the earliest first.
func (s *Store) TaskTimers(ctx context.Context, task string) ([]Timer, error) {
	return s.timers(ctx, "task = ? AND due_at <> ''", task)
}

// NextDue is the time of the earliest timer due after after (any timer
// with a time, when after is zero); ok is false when none is.
func (s *Store) NextDue(ctx context.Context, after time.Time) (due time.Time, ok bool, err error) {
	var d sql.NullString
	if err := s.db.QueryRowContext(ctx, "SELECT MIN(due_at) FROM timers WHERE due_at <> '' AND due_at > ?", stampOrEmpty(after)).Scan(&d); err != nil {
		return time.Time{}, false, err
	}
	if !d.Valid {
		return time.Time{}, false, nil
	}
	due, err = time.Parse(time.RFC3339, d.String)
	return due, err == nil, err
}

// FinishTimer is what follows a timer's firing at now: a timer that repeats
// is moved to its next time after now (the times that passed while cage up
// was stopped fire once, not each), and one that does not is deleted.
// The count of firings goes up either way.
func (s *Store) FinishTimer(ctx context.Context, id int64, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		t, err := scanTimer(tx.QueryRowContext(ctx, "SELECT "+timerColumns+" FROM timers WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil // the timer was dropped meanwhile
		}
		if err != nil {
			return err
		}
		if t.Every <= 0 {
			_, err = tx.ExecContext(ctx, "DELETE FROM timers WHERE id = ?", id)
			return err
		}
		next := t.Due.Add(t.Every)
		if !next.After(now) {
			next = next.Add(now.Sub(next)/t.Every*t.Every + t.Every)
		}
		_, err = tx.ExecContext(ctx, "UPDATE timers SET due_at = ?, n = n + 1 WHERE id = ?", stamp(next), id)
		return err
	})
}

// SpendTimer counts a firing of the timer and leaves it with no time: it is
// made again with SetTimer, and keeps the count.
func (s *Store) SpendTimer(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE timers SET due_at = '', n = n + 1 WHERE id = ?", id)
	return err
}

// DisarmTimer leaves the timer with no time, and does not count a firing.
func (s *Store) DisarmTimer(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE timers SET due_at = '' WHERE id = ?", id)
	return err
}

// DropTimers deletes the task's timers of the kinds, or all of them with no
// kind.
func (s *Store) DropTimers(ctx context.Context, task string, kinds ...string) error {
	if len(kinds) == 0 {
		_, err := s.db.ExecContext(ctx, "DELETE FROM timers WHERE task = ?", task)
		return err
	}
	for _, k := range kinds {
		if _, err := s.db.ExecContext(ctx, "DELETE FROM timers WHERE task = ? AND kind = ?", task, k); err != nil {
			return err
		}
	}
	return nil
}
