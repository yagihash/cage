package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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

// kindExtraModel is the model that the developer of the task in the extra
// place runs on, when the operator named one: a second row like the place's,
// written and deleted with it, whose Ref is the task's name, a space and the
// model. The name is there because an older cage, which does not know the
// row, may move the place and leave it: a model named for another task is
// not read.
const kindExtraModel = "extra_model"

var (
	// ErrExtraTaken means another task holds the extra place.
	ErrExtraTaken = errors.New("another task holds the extra place")
	// ErrNotExtra means the task does not hold the extra place.
	ErrNotExtra = errors.New("the task does not hold the extra place")
)

// CheckModel refuses a model that claude could read as something else than
// the value of its --model: an empty one, one that looks like an option, one
// with a space or a control character. Whether claude knows the model is not
// checked: the names change without cage.
func CheckModel(model string) error {
	switch {
	case model == "":
		return errors.New("the model is empty")
	case strings.HasPrefix(model, "-"):
		return fmt.Errorf("the model %q starts with \"-\"", model)
	case !utf8.ValidString(model) || strings.ContainsFunc(model, func(r rune) bool { return r == ' ' || !unicode.IsPrint(r) }):
		return fmt.Errorf("the model %q has a space or a character that is not printed", model)
	}
	return nil
}

// GiveExtra gives the task the extra place. The task has not ended, and one
// that waits may start: every task it depends on is merged. A task that
// holds the place already keeps it.
//
// The task's developer runs on model from its next run on, for as long as
// the task holds the place; "" is the setting's model, also for a task that
// had another.
func (s *Store) GiveExtra(ctx context.Context, name, model string) error {
	if model != "" {
		if err := CheckModel(model); err != nil {
			return err
		}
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
		if st.Ended() {
			return fmt.Errorf("%s is %s: %w", name, st, ErrMove)
		}
		if st == Waiting {
			if err := mustBeStartable(ctx, tx, name); err != nil {
				return err
			}
		}
		holder, _, err := extraOf(ctx, tx)
		if err != nil {
			return err
		}
		if holder != "" && holder != name {
			return fmt.Errorf("%s: %w", holder, ErrExtraTaken)
		}
		const put = `INSERT INTO timers (kind, ref, created_at) VALUES (?, ?, ?)
			ON CONFLICT (kind, task) DO UPDATE SET ref = excluded.ref`
		if _, err := tx.ExecContext(ctx, put, kindExtra, name, stamp(time.Now())); err != nil {
			return err
		}
		if model == "" {
			_, err = tx.ExecContext(ctx, "DELETE FROM timers WHERE kind = ?", kindExtraModel)
		} else {
			_, err = tx.ExecContext(ctx, put, kindExtraModel, name+" "+model, stamp(time.Now()))
		}
		return err
	})
}

// TakeExtra takes the extra place back from the task, and the model with it.
func (s *Store) TakeExtra(ctx context.Context, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		holder, _, err := extraOf(ctx, tx)
		if err != nil {
			return err
		}
		if holder != name {
			return fmt.Errorf("%s: %w", name, ErrNotExtra)
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM timers WHERE kind IN (?, ?)", kindExtra, kindExtraModel)
		return err
	})
}

// extraOf is the name of the task that holds the extra place, "" when none
// does, and the model its developer runs on, "" for the setting's.
func extraOf(ctx context.Context, q queryer) (name, model string, err error) {
	var st State
	var ref string
	err = q.QueryRowContext(ctx, `SELECT t.name, t.state, COALESCE(m.ref, '') FROM timers e JOIN tasks t ON t.name = e.ref
		LEFT JOIN timers m ON m.kind = ? WHERE e.kind = ?`, kindExtraModel, kindExtra).Scan(&name, &st, &ref)
	if errors.Is(err, sql.ErrNoRows) || err == nil && st.Ended() {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if m, ok := strings.CutPrefix(ref, name+" "); ok {
		model = m
	}
	return name, model, nil
}
