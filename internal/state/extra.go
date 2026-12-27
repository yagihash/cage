package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The extra place is one developer's place beyond the setting, which the
// operator gives to a task (cage task extra). The task keeps it until it
// ends, or until it is taken back.
//
// It is kept as a timer with no time, about no task, whose Ref is the
// task's name: the table allows one timer of a kind for no task, so there is
// one place, and what drops a task's timers (a design question, a retry)
// leaves it. A task that has ended does not hold it, whatever the row says.
const kindExtra = "extra"

var (
	// ErrExtraTaken means another task holds the extra place.
	ErrExtraTaken = errors.New("another task holds the extra place")
	// ErrNotExtra means the task does not hold the extra place.
	ErrNotExtra = errors.New("the task does not hold the extra place")
)

// GiveExtra gives the task the extra place. The task has not ended, and one
// that waits may start: every task it depends on is merged. A task that
// holds the place already keeps it.
func (s *Store) GiveExtra(ctx context.Context, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var st State
		err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE name = ?", name).Scan(&st)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		if err != nil {
			return err
		}
		if st.Ended() {
			return fmt.Errorf("%s is %s: %w", name, st, ErrMove)
		}
		if st == Waiting {
			if err := mustBeStartable(ctx, tx, name); err != nil {
				return err
			}
		}
		holder, err := extraOf(ctx, tx)
		if err != nil {
			return err
		}
		if holder != "" && holder != name {
			return fmt.Errorf("%s: %w", holder, ErrExtraTaken)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO timers (kind, ref, created_at) VALUES (?, ?, ?)
			ON CONFLICT (kind, task) DO UPDATE SET ref = excluded.ref`, kindExtra, name, stamp(time.Now()))
		return err
	})
}

// TakeExtra takes the extra place back from the task.
func (s *Store) TakeExtra(ctx context.Context, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		holder, err := extraOf(ctx, tx)
		if err != nil {
			return err
		}
		if holder != name {
			return fmt.Errorf("%s: %w", name, ErrNotExtra)
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM timers WHERE kind = ?", kindExtra)
		return err
	})
}

// extraOf is the name of the task that holds the extra place; "" when none
// does.
func extraOf(ctx context.Context, q queryer) (string, error) {
	var name string
	var st State
	err := q.QueryRowContext(ctx, "SELECT t.name, t.state FROM timers e JOIN tasks t ON t.name = e.ref WHERE e.kind = ?", kindExtra).Scan(&name, &st)
	if errors.Is(err, sql.ErrNoRows) || err == nil && st.Ended() {
		return "", nil
	}
	return name, err
}
