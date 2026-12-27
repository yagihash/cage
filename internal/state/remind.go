package state

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// remindPrefix starts the kind of a reminder's timer; its number follows.
//
// A reminder is something the operator asked to be told (cage remind): at a
// time, or when a task has ended. It is a timer about no task, of a kind of
// its own, so that there may be many of them, and what drops a task's timers
// (its end, a design question, a retry) leaves it: the task it waits on is
// in its Ref. One that waits on a task has no time, and never comes due.
const remindPrefix = "remind/"

// MaxReminder is the longest text of a reminder, in characters: a notice
// shows it on one line.
const MaxReminder = 500

// ErrNoReminder means there is no reminder of that number.
var ErrNoReminder = errors.New("no such reminder")

// Reminder is what the operator asked to be told, and when.
type Reminder struct {
	// Number is the timer's id, which the table never gives again.
	Number int64  `json:"number"`
	Text   string `json:"text"`
	// Task is the task whose end it waits for, or "" for one with a time.
	Task string `json:"task,omitempty"`
	// At is its time; zero for one that waits for a task.
	At time.Time `json:"at,omitzero"`
	// CreatedAt tells it from a reminder with the same number in a store
	// that was made anew.
	CreatedAt time.Time `json:"created_at"`
}

// reminderRef is the Ref of a reminder's timer.
type reminderRef struct {
	Text      string    `json:"text"`
	Task      string    `json:"task,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// IsReminder reports whether the timer is a reminder's.
func (t Timer) IsReminder() bool { return strings.HasPrefix(t.Kind, remindPrefix) }

// Reminder reads the reminder from its timer.
func (t Timer) Reminder() (Reminder, error) {
	var ref reminderRef
	if err := json.Unmarshal([]byte(t.Ref), &ref); err != nil {
		return Reminder{}, fmt.Errorf("reminder %d: %w", t.ID, err)
	}
	return Reminder{Number: t.ID, Text: ref.Text, Task: ref.Task, At: t.Due, CreatedAt: ref.CreatedAt}, nil
}

// AddReminder keeps a reminder of text for the end of the task, or for the
// time at: one of the two is given. The task has not ended.
func (s *Store) AddReminder(ctx context.Context, text, task string, at time.Time) (Reminder, error) {
	text = strings.TrimSpace(text)
	switch n := utf8.RuneCountInString(text); {
	case text == "":
		return Reminder{}, errors.New("the reminder has no text")
	case n > MaxReminder:
		return Reminder{}, fmt.Errorf("the reminder is %d characters; the most is %d", n, MaxReminder)
	case !utf8.ValidString(text) || strings.ContainsFunc(text, unicode.IsControl):
		return Reminder{}, errors.New("the reminder is more than one line, has a control character or is not UTF-8")
	case (task == "") == at.IsZero():
		return Reminder{}, errors.New("a reminder is for the end of a task or for a time: give one of them")
	case at.UTC().Year() > 9999:
		// Times are kept, and compared, as text with a year of 4 digits.
		return Reminder{}, errors.New("the reminder's time is too far ahead")
	}
	ref, err := json.Marshal(reminderRef{Text: text, Task: task, CreatedAt: time.Now().UTC()})
	if err != nil {
		return Reminder{}, err
	}
	var tm Timer
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if task != "" {
			var st State
			err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE name = ?", task).Scan(&st)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%s: %w", task, ErrNotFound)
			}
			if err != nil {
				return err
			}
			if st.Ended() {
				return fmt.Errorf("%s has ended already: it is %s", task, st)
			}
		}
		// The number is the row's id, so the kind is known once it is made.
		res, err := tx.ExecContext(ctx, "INSERT INTO timers (kind, due_at, ref, created_at) VALUES (?, ?, ?, ?)", remindPrefix, stampOrEmpty(at), string(ref), stamp(time.Now()))
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE timers SET kind = ? WHERE id = ?", remindPrefix+strconv.FormatInt(id, 10), id); err != nil {
			return err
		}
		tm, err = scanTimer(tx.QueryRowContext(ctx, "SELECT "+timerColumns+" FROM timers WHERE id = ?", id))
		return err
	})
	if err != nil {
		return Reminder{}, err
	}
	return tm.Reminder()
}

// Reminders are the reminders not told yet, in the order they were made.
func (s *Store) Reminders(ctx context.Context) ([]Reminder, error) {
	tms, err := s.timers(ctx, "kind GLOB ?", remindPrefix+"*")
	if err != nil {
		return nil, err
	}
	out := make([]Reminder, 0, len(tms))
	for _, tm := range tms {
		r, err := tm.Reminder()
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Reminder) int { return cmp.Compare(a.Number, b.Number) })
	return out, nil
}

// HasReminder reports whether the reminder is still kept.
func (s *Store) HasReminder(ctx context.Context, number int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM timers WHERE id = ? AND kind GLOB ?", number, remindPrefix+"*").Scan(&n)
	return n > 0, err
}

// DropReminder deletes the reminder: the operator takes it back, or it was
// told.
func (s *Store) DropReminder(ctx context.Context, number int64) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM timers WHERE id = ? AND kind GLOB ?", number, remindPrefix+"*")
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%d: %w", number, ErrNoReminder)
	}
	return nil
}
