package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Promise is something the user decided that outlives the goal it was said
// in: a policy, or work put off until something else is done. It is kept
// here, and not in goals.md, because the operator rewrites that file and
// splits and ends the goals of it, and what the user decided fell out on the
// way with nobody seeing it. Only the operator reads and writes promises:
// what the planner is given stays small.
type Promise struct {
	// Number is never given again: a promise is closed, not deleted.
	Number int64       `json:"number"`
	Kind   PromiseKind `json:"kind"`
	// Text is what was decided, in the user's words; it may have many lines.
	Text string `json:"text"`
	// DecidedOn is the day the user decided it (2006-01-02), which may be
	// before the day it was written here.
	DecidedOn string    `json:"decided_on"`
	CreatedAt time.Time `json:"created_at"`
	// Goals are where it goes, by name; none is a promise that no goal takes
	// yet.
	Goals []PromiseGoal `json:"goals"`
	// Tasks are the tasks linked to it, as they are now. They stay linked
	// when they end, however they end: the promise outlives a cancelled task.
	Tasks []PromiseTask `json:"tasks"`
	// Closed is how it ended; nil while it is open.
	Closed *PromiseEnd `json:"closed,omitempty"`
	// ChangedAt is when its goals or its links were last changed by hand.
	ChangedAt time.Time `json:"-"`
	// Told is what the operator was told of it, and still holds.
	Told PromiseTold `json:"-"`
}

// PromiseTold is what the operator was told of a promise that nothing
// carries on. What no longer holds is taken out, so that it is told again
// when it comes back.
type PromiseTold struct {
	// NoGoal is that no goal takes it.
	NoGoal bool
	// Tasks are the tasks that ended without a merge, with none of the
	// promise's left to do.
	Tasks []string
	// At is when it was last told of either; it stays when they are taken
	// out, as the notices are told apart by it.
	At time.Time
}

// Head is the start of the promise's text, for a line of a list or of a
// notice: its first line, cut short, with no control character.
func (p Promise) Head() string {
	const most = 80
	head, _, more := strings.Cut(p.Text, "\n")
	r := []rune(strings.TrimSpace(head))
	if len(r) > most {
		r, more = r[:most], true
	}
	head = strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case unicode.IsPrint(r):
			return r
		}
		return '?'
	}, string(r))
	if more {
		head += "..."
	}
	return head
}

// PromiseKind is what sort of thing was decided.
type PromiseKind string

const (
	// PromisePolicy is a policy: how things are done.
	PromisePolicy PromiseKind = "policy"
	// PromiseLater is work put off until something else is done.
	PromiseLater PromiseKind = "later"
)

// PromiseKinds are the kinds there are.
var PromiseKinds = []PromiseKind{PromisePolicy, PromiseLater}

// PromiseGoal is a goal a promise goes to.
type PromiseGoal struct {
	Name  string    `json:"name"`
	State GoalState `json:"state"`
	// At is when the promise was given this goal. Of a goal not made, an old
	// one tells of a name that changed, and was forgotten here.
	At time.Time `json:"at"`
}

// GoalState is how a goal that a promise names stands.
type GoalState string

const (
	GoalOpen GoalState = "open"
	// GoalNotMade is a name the store has no goal of: a promise may name a
	// goal before its turn comes (cage goal add).
	GoalNotMade GoalState = "not_made"
	GoalEnded   GoalState = "ended"
)

// PromiseTask is a task linked to a promise, as it is now.
type PromiseTask struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	State State  `json:"state"`
	// UpdatedAt is the task's own: of one that ended, when it did.
	UpdatedAt time.Time `json:"-"`
}

// PromiseEnd is how a promise ended.
type PromiseEnd struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
	// User is what the user said, as the operator wrote it down: the store
	// cannot tell whether the user said it.
	User string `json:"user"`
}

var (
	// ErrNoPromise means there is no promise of that number.
	ErrNoPromise = errors.New("no such promise")
	// ErrPromiseClosed means the promise has ended: it is a record now.
	ErrPromiseClosed = errors.New("the promise is closed")
)

// GoalHeldError means a goal was not ended, as open promises go to it.
type GoalHeldError struct {
	Goal     string
	Promises []Promise
}

func (e *GoalHeldError) Error() string {
	return fmt.Sprintf("%s is not ended: %d open promises go to it", e.Goal, len(e.Promises))
}

// The goal is no foreign key: a promise may name one that is not made yet.
var promiseTables = []string{
	`CREATE TABLE promises (
		number       INTEGER PRIMARY KEY AUTOINCREMENT,
		kind         TEXT NOT NULL,
		text         TEXT NOT NULL,
		decided_on   TEXT NOT NULL,
		created_at   TEXT NOT NULL,
		closed_at    TEXT NOT NULL DEFAULT '',
		close_reason TEXT NOT NULL DEFAULT '',
		close_user   TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE promise_goals (
		promise INTEGER NOT NULL REFERENCES promises(number),
		goal    TEXT NOT NULL,
		at      TEXT NOT NULL,
		PRIMARY KEY (promise, goal)
	)`,
	`CREATE TABLE promise_tasks (
		promise INTEGER NOT NULL REFERENCES promises(number),
		task    TEXT NOT NULL REFERENCES tasks(name),
		PRIMARY KEY (promise, task)
	)`,
}

// promiseToldColumns are form 25's.
var promiseToldColumns = []string{
	"ALTER TABLE promises ADD COLUMN changed_at TEXT NOT NULL DEFAULT ''", // '': not since it was made
	"ALTER TABLE promises ADD COLUMN told_no_goal INTEGER NOT NULL DEFAULT 0",
	"ALTER TABLE promises ADD COLUMN told_tasks TEXT NOT NULL DEFAULT ''", // names, with a space between
	"ALTER TABLE promises ADD COLUMN told_at TEXT NOT NULL DEFAULT ''",
}

// promiseText checks a text a promise keeps, and trims it; the error calls
// it what. The length is checked before the trim: a file that is too long
// comes here cut just past the limit, and the trim could bring it under.
func promiseText(what, text string) (string, error) {
	if err := checkBody(what, text); err != nil {
		return "", err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", fmt.Errorf("the %s is empty", what)
	}
	return text, nil
}

// AddPromise keeps what the user decided on the day decidedOn (2006-01-02;
// "" is today), for the goals named. A goal may be one that is not made yet,
// but not one that has ended.
func (s *Store) AddPromise(ctx context.Context, kind PromiseKind, text, decidedOn string, goals []string) (Promise, error) {
	if !slices.Contains(PromiseKinds, kind) {
		return Promise{}, fmt.Errorf("%q is no kind of promise: give policy or later", kind)
	}
	text, err := promiseText("promise", text)
	if err != nil {
		return Promise{}, err
	}
	now := time.Now()
	today := now.Local().Format(time.DateOnly)
	if decidedOn == "" {
		decidedOn = today
	}
	if _, err := time.Parse(time.DateOnly, decidedOn); err != nil {
		return Promise{}, fmt.Errorf("%q is not a day: give it as 2006-01-02", decidedOn)
	}
	if decidedOn > today {
		return Promise{}, fmt.Errorf("%s is after today (%s): give the day the user decided it", decidedOn, today)
	}
	var p Promise
	err = s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "INSERT INTO promises (kind, text, decided_on, created_at) VALUES (?, ?, ?, ?)", string(kind), text, decidedOn, stamp(now))
		if err != nil {
			return err
		}
		n, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if err := addPromiseGoals(ctx, tx, n, goals, now); err != nil {
			return err
		}
		p, err = getPromise(ctx, tx, n)
		return err
	})
	return p, err
}

// MovePromise gives the promise these goals in place of those it had; none
// leaves it with no goal. One it had already keeps when it was given.
func (s *Store) MovePromise(ctx context.Context, number int64, goals []string) (Promise, error) {
	return s.changePromise(ctx, number, func(tx *sql.Tx, p Promise) error {
		for _, g := range p.Goals {
			if slices.Contains(goals, g.Name) {
				continue
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM promise_goals WHERE promise = ? AND goal = ?", number, g.Name); err != nil {
				return err
			}
		}
		return addPromiseGoals(ctx, tx, number, goals, time.Now())
	})
}

func addPromiseGoals(ctx context.Context, tx *sql.Tx, number int64, goals []string, at time.Time) error {
	for _, g := range goals {
		if err := checkGoalName(g); err != nil {
			return err
		}
		var ended string
		err := tx.QueryRowContext(ctx, "SELECT ended_at FROM goals WHERE name = ?", g).Scan(&ended)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if ended != "" {
			return fmt.Errorf("%q: %w (name the goal that takes the promise now)", g, ErrGoalEnded)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO promise_goals (promise, goal, at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING", number, g, stamp(at)); err != nil {
			return err
		}
	}
	return nil
}

// LinkPromise links the tasks, in any state, to the promise.
func (s *Store) LinkPromise(ctx context.Context, number int64, tasks ...string) (Promise, error) {
	return s.changePromise(ctx, number, func(tx *sql.Tx, _ Promise) error {
		for _, name := range tasks {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE name = ?", name).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("%s: %w", name, ErrNotFound)
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO promise_tasks (promise, task) VALUES (?, ?) ON CONFLICT DO NOTHING", number, name); err != nil {
				return err
			}
		}
		return nil
	})
}

// UnlinkPromise takes the links to the tasks away.
func (s *Store) UnlinkPromise(ctx context.Context, number int64, tasks ...string) (Promise, error) {
	return s.changePromise(ctx, number, func(tx *sql.Tx, p Promise) error {
		for _, name := range tasks {
			if !slices.ContainsFunc(p.Tasks, func(t PromiseTask) bool { return t.Name == name }) {
				return fmt.Errorf("%s is not linked to promise %d", name, number)
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM promise_tasks WHERE promise = ? AND task = ?", number, name); err != nil {
				return err
			}
		}
		return nil
	})
}

// ClosePromise ends the promise, and keeps why, and what the user said of it.
func (s *Store) ClosePromise(ctx context.Context, number int64, reason, user string) (Promise, error) {
	reason, err := promiseText("reason", reason)
	if err != nil {
		return Promise{}, err
	}
	if user, err = promiseText("user's word", user); err != nil {
		return Promise{}, err
	}
	return s.changePromise(ctx, number, func(tx *sql.Tx, _ Promise) error {
		_, err := tx.ExecContext(ctx, "UPDATE promises SET closed_at = ?, close_reason = ?, close_user = ? WHERE number = ?", stamp(time.Now()), reason, user, number)
		return err
	})
}

// changePromise runs f on the promise, which is open, and returns it as it
// is after.
func (s *Store) changePromise(ctx context.Context, number int64, f func(tx *sql.Tx, p Promise) error) (Promise, error) {
	var p Promise
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if p, err = getPromise(ctx, tx, number); err != nil {
			return err
		}
		if p.Closed != nil {
			return fmt.Errorf("%d: %w", number, ErrPromiseClosed)
		}
		if err := f(tx, p); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE promises SET changed_at = ? WHERE number = ?", stamp(time.Now()), number); err != nil {
			return err
		}
		p, err = getPromise(ctx, tx, number)
		return err
	})
	return p, err
}

// PromiseTold keeps what the operator was told of the promise.
func (s *Store) PromiseTold(ctx context.Context, number int64, t PromiseTold) error {
	_, err := s.db.ExecContext(ctx, "UPDATE promises SET told_no_goal = ?, told_tasks = ?, told_at = ? WHERE number = ?", t.NoGoal, strings.Join(t.Tasks, " "), stampOrEmpty(t.At), number)
	return err
}

// Promise is the promise of that number, open or closed.
func (s *Store) Promise(ctx context.Context, number int64) (Promise, error) {
	var p Promise
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		p, err = getPromise(ctx, tx, number)
		return err
	})
	return p, err
}

// Promises are the open promises, in the order they were written; with
// closed, those that ended too.
func (s *Store) Promises(ctx context.Context, closed bool) ([]Promise, error) {
	where := "closed_at = ''"
	if closed {
		where = "1"
	}
	var ps []Promise
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		ps, err = readPromises(ctx, tx, where)
		return err
	})
	return ps, err
}

func getPromise(ctx context.Context, tx *sql.Tx, number int64) (Promise, error) {
	ps, err := readPromises(ctx, tx, "number = ?", number)
	if err != nil {
		return Promise{}, err
	}
	if len(ps) == 0 {
		return Promise{}, fmt.Errorf("%d: %w", number, ErrNoPromise)
	}
	return ps[0], nil
}

// readPromises reads the promises that where, on the promises table, picks.
func readPromises(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]Promise, error) {
	ps := []Promise{}
	at := map[int64]int{}
	err := eachRow(ctx, tx, func(r scanner) error {
		p := Promise{Goals: []PromiseGoal{}, Tasks: []PromiseTask{}}
		var made, closed, changed, toldTasks, told string
		var end PromiseEnd
		err := r.Scan(&p.Number, &p.Kind, &p.Text, &p.DecidedOn, &made, &closed, &end.Reason, &end.User, &changed, &p.Told.NoGoal, &toldTasks, &told)
		if err != nil {
			return err
		}
		if p.CreatedAt, err = time.Parse(time.RFC3339, made); err != nil {
			return fmt.Errorf("promise %d: %w", p.Number, err)
		}
		if closed != "" {
			if end.At, err = time.Parse(time.RFC3339, closed); err != nil {
				return fmt.Errorf("promise %d: %w", p.Number, err)
			}
			p.Closed = &end
		}
		p.ChangedAt = p.CreatedAt
		if changed != "" {
			if p.ChangedAt, err = time.Parse(time.RFC3339, changed); err != nil {
				return fmt.Errorf("promise %d: %w", p.Number, err)
			}
		}
		p.Told.Tasks = strings.Fields(toldTasks)
		if told != "" {
			if p.Told.At, err = time.Parse(time.RFC3339, told); err != nil {
				return fmt.Errorf("promise %d: %w", p.Number, err)
			}
		}
		at[p.Number] = len(ps)
		ps = append(ps, p)
		return nil
	}, "SELECT number, kind, text, decided_on, created_at, closed_at, close_reason, close_user, changed_at, told_no_goal, told_tasks, told_at FROM promises WHERE "+where+" ORDER BY number", args...)
	if err != nil {
		return nil, err
	}
	picked := " WHERE promise IN (SELECT number FROM promises WHERE " + where + ")"
	err = eachRow(ctx, tx, func(r scanner) error {
		var n int64
		var g PromiseGoal
		var given string
		var ended sql.NullString // NULL: no such goal
		err := r.Scan(&n, &g.Name, &given, &ended)
		if err != nil {
			return err
		}
		if g.At, err = time.Parse(time.RFC3339, given); err != nil {
			return fmt.Errorf("promise %d: %w", n, err)
		}
		switch {
		case !ended.Valid:
			g.State = GoalNotMade
		case ended.String != "":
			g.State = GoalEnded
		default:
			g.State = GoalOpen
		}
		p := &ps[at[n]]
		p.Goals = append(p.Goals, g)
		return nil
	}, "SELECT promise, goal, at, ended_at FROM promise_goals LEFT JOIN goals ON name = goal"+picked+" ORDER BY promise, goal", args...)
	if err != nil {
		return nil, err
	}
	err = eachRow(ctx, tx, func(r scanner) error {
		var n int64
		var t PromiseTask
		var updated string
		err := r.Scan(&n, &t.Name, &t.Title, &t.State, &updated)
		if err != nil {
			return err
		}
		if t.UpdatedAt, err = time.Parse(time.RFC3339, updated); err != nil {
			return fmt.Errorf("promise %d: task %s: %w", n, t.Name, err)
		}
		p := &ps[at[n]]
		p.Tasks = append(p.Tasks, t)
		return nil
	}, "SELECT promise, name, title, state, updated_at FROM promise_tasks JOIN tasks ON name = task"+picked+" ORDER BY promise, tasks.number", args...)
	return ps, err
}

// eachRow runs f on each row of the query q.
func eachRow(ctx context.Context, tx *sql.Tx, f func(scanner) error, q string, args ...any) error {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
