package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// The goals of the project, as the store knows them: a name each, so that
// cage can count the tasks of each. What a goal is stays in goals.md, which
// cage does not read for it.
//
// A project with no goal here works as before: its tasks need none. Once one
// is open, every new task says which goal it is for, or GoalNone, and where
// it came from: a count that some tasks are left out of says nothing.
type Goal struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	// Planned is how many tasks the goal was planned with, written at
	// PlannedAt; the zero PlannedAt is a goal whose plan was not counted.
	Planned   int       `json:"planned"`
	PlannedAt time.Time `json:"planned_at,omitzero"`
	// EndedAt is when the goal ended; zero while it is open.
	EndedAt time.Time `json:"ended_at,omitzero"`
	// ReopenedAt is when it was last opened again after an end.
	ReopenedAt time.Time `json:"reopened_at,omitzero"`
	// Told is what the operator was last told of its tasks.
	Told GoalTold `json:"told"`
}

// GoalTold is what the operator was told of a goal's tasks.
type GoalTold struct {
	// Open is how many had not ended when it was told that they were many;
	// 0 when it was not, or when they are few again.
	Open int `json:"open,omitempty"`
	// Over is how many more than planned it had when that was told; 0 when
	// it was not, or when it is near its plan again.
	Over int `json:"over,omitempty"`
	// At is when it was last told of either.
	At time.Time `json:"at,omitzero"`
}

// Choice is what the operator does about a goal with many tasks.
type Choice string

const (
	SplitGoal     Choice = "split"
	PostponeTasks Choice = "postpone"
	Continue      Choice = "continue"
)

// Choices are the choices there are.
var Choices = []Choice{SplitGoal, PostponeTasks, Continue}

// Decision is a choice the operator made about a goal, and why.
type Decision struct {
	Goal   string    `json:"goal"`
	At     time.Time `json:"at"`
	Choice Choice    `json:"choice"`
	Reason string    `json:"reason"`
	// Open is how many of the goal's tasks had not ended then.
	Open int `json:"open"`
}

// GoalNone is the goal of a task that is said to be for no goal, apart from
// one of which nothing is said ("").
const GoalNone = "none"

// Origin is where a task came from.
type Origin string

const (
	// FromFollowUp is a task made of a review's follow-up.
	FromFollowUp Origin = "follow-up"
	// FromAnswer is a task that the answer to a developer's question made.
	FromAnswer Origin = "answer"
	// FromSplit is a piece of a task that was split: it adds to the count,
	// not to the work.
	FromSplit Origin = "split"
	FromOther Origin = "other"
)

// Origins are the origins, in the order they are shown.
var Origins = []Origin{FromFollowUp, FromAnswer, FromSplit, FromOther}

// Label says which goal a task is for and where it came from.
type Label struct {
	Goal   string `json:"goal,omitempty"`
	Origin Origin `json:"origin,omitempty"`
	// OriginRef is what it came from: a task's name, or a pull request.
	OriginRef string `json:"origin_ref,omitempty"`
}

// ParseOrigin reads an origin as cage's commands take it: ORIGIN or
// ORIGIN:REF, as split:00012-brave-otter or follow-up:#34.
func ParseOrigin(s string) (Origin, string, error) {
	o, ref, has := strings.Cut(s, ":")
	if !slices.Contains(Origins, Origin(o)) {
		return "", "", fmt.Errorf("%q is no origin: give follow-up, answer, split or other, and what it came from after a colon (split:NAME, follow-up:#N)", o)
	}
	if has && ref == "" {
		return "", "", fmt.Errorf("%q names nothing after the colon", s)
	}
	return Origin(o), ref, nil
}

var (
	// ErrNoGoal means the store has no goal of that name.
	ErrNoGoal = errors.New("no such goal")
	// ErrGoalEnded means the goal has ended: it takes no task.
	ErrGoalEnded = errors.New("the goal has ended")
	// ErrLabel means a new task does not say its goal, or where it came
	// from, in a project that has goals.
	ErrLabel = errors.New("the project has goals: a new task says which one it is for, or none, and where it came from")
)

var goalName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

const maxOriginRef = 200

func validRef(ref string) bool {
	return len(ref) <= maxOriginRef && !strings.ContainsFunc(ref, unicode.IsControl)
}

const goalsTable = `CREATE TABLE goals (
	name       TEXT PRIMARY KEY,
	created_at TEXT NOT NULL,
	planned    INTEGER NOT NULL DEFAULT 0 CHECK (planned >= 0),
	planned_at TEXT NOT NULL DEFAULT '',
	ended_at   TEXT NOT NULL DEFAULT ''
)`

const taskGoalsTable = `CREATE TABLE task_goals (
	task       TEXT PRIMARY KEY REFERENCES tasks(name),
	goal       TEXT NOT NULL,
	origin     TEXT NOT NULL DEFAULT '',
	origin_ref TEXT NOT NULL DEFAULT ''
)`

const goalDecisionsTable = `CREATE TABLE goal_decisions (
	id     INTEGER PRIMARY KEY AUTOINCREMENT,
	goal   TEXT NOT NULL REFERENCES goals(name),
	at     TEXT NOT NULL,
	choice TEXT NOT NULL,
	reason TEXT NOT NULL,
	open   INTEGER NOT NULL
)`

// GoalTold keeps what the operator was told of the goal.
func (s *Store) GoalTold(ctx context.Context, name string, t GoalTold) error {
	return s.setGoal(ctx, name, "UPDATE goals SET told_open = ?, told_over = ?, told_at = ? WHERE name = ?", t.Open, t.Over, stampOrEmpty(t.At), name)
}

// Decide records a choice about the goal, now, with how many of its tasks
// have not ended.
func (s *Store) Decide(ctx context.Context, goal string, c Choice, reason string) (Decision, error) {
	d := Decision{Goal: goal, At: time.Now().UTC().Truncate(time.Second), Choice: c, Reason: strings.TrimSpace(reason)}
	if !slices.Contains(Choices, c) {
		return d, fmt.Errorf("%q is no choice: give split, postpone or continue", c)
	}
	if d.Reason == "" {
		return d, errors.New("give the reason")
	}
	if err := CheckText("reason", d.Reason); err != nil {
		return d, err
	}
	return d, s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM goals WHERE name = ?", goal).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%s: %w", goal, ErrNoGoal)
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_goals g JOIN tasks t ON t.name = g.task WHERE g.goal = ? AND t.state NOT IN (?, ?, ?)", goal, Merged, Closed, Cancelled).Scan(&d.Open); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO goal_decisions (goal, at, choice, reason, open) VALUES (?, ?, ?, ?, ?)", goal, stamp(d.At), string(c), d.Reason, d.Open)
		return err
	})
}

// Decisions are the choices recorded, of every goal, the latest first.
func (s *Store) Decisions(ctx context.Context) ([]Decision, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT goal, at, choice, reason, open FROM goal_decisions ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Decision{}
	for rows.Next() {
		var d Decision
		var at string
		if err := rows.Scan(&d.Goal, &at, &d.Choice, &d.Reason, &d.Open); err != nil {
			return nil, err
		}
		if d.At, err = time.Parse(time.RFC3339, at); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// checkGoalName checks the form of a goal's name.
func checkGoalName(name string) error {
	if !goalName.MatchString(name) || name == GoalNone {
		return fmt.Errorf("%q cannot be a goal's name: letters, digits, '.', '_' and '-', 64 at most, and not %q", name, GoalNone)
	}
	return nil
}

// AddGoal makes the goal, or opens one that ended again, whose plan was of
// what is over, and of which nothing is told yet (when it last was stays, as the notices are told apart by it).
func (s *Store) AddGoal(ctx context.Context, name string) error {
	if err := checkGoalName(name); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO goals (name, created_at) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET ended_at = '', planned = 0, planned_at = '', told_open = 0, told_over = 0, reopened_at = excluded.created_at WHERE ended_at <> ''", name, stamp(time.Now()))
	return err
}

// EndGoal ends the goal: it takes no more tasks. Its tasks stay as they are.
// While an open promise goes to it, it is not ended (GoalHeldError), also when
// the promise goes to another goal too: what the user decided would be left
// with a goal nobody works on. The check is in the transaction of the write,
// so that no promise is given the goal in between.
func (s *Store) EndGoal(ctx context.Context, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM goals WHERE name = ?", name).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%s: %w", name, ErrNoGoal)
		}
		ps, err := readPromises(ctx, tx, "closed_at = '' AND number IN (SELECT promise FROM promise_goals WHERE goal = ?)", name)
		if err != nil {
			return err
		}
		if len(ps) > 0 {
			return &GoalHeldError{Goal: name, Promises: ps}
		}
		_, err = tx.ExecContext(ctx, "UPDATE goals SET ended_at = ? WHERE name = ?", stamp(time.Now()), name)
		return err
	})
}

// PlanGoal writes how many tasks the goal was planned with.
func (s *Store) PlanGoal(ctx context.Context, name string, n int) error {
	if n < 0 {
		return errors.New("a goal is planned with no negative number of tasks")
	}
	return s.setGoal(ctx, name, "UPDATE goals SET planned = ?, planned_at = ?, told_over = 0 WHERE name = ?", n, stamp(time.Now()), name)
}

func (s *Store) setGoal(ctx context.Context, name, q string, args ...any) error {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return fmt.Errorf("%s: %w", name, ErrNoGoal)
}

// Goals are the goals, the oldest first, those that ended too.
func (s *Store) Goals(ctx context.Context) ([]Goal, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name, created_at, planned, planned_at, ended_at, told_open, told_over, told_at, reopened_at FROM goals ORDER BY created_at, name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Goal{}
	for rows.Next() {
		var g Goal
		var made, planned, ended, told, reopened string
		if err := rows.Scan(&g.Name, &made, &g.Planned, &planned, &ended, &g.Told.Open, &g.Told.Over, &told, &reopened); err != nil {
			return nil, err
		}
		for _, f := range []struct {
			from string
			to   *time.Time
		}{{made, &g.CreatedAt}, {planned, &g.PlannedAt}, {ended, &g.EndedAt}, {told, &g.Told.At}, {reopened, &g.ReopenedAt}} {
			if f.from == "" {
				continue
			}
			if *f.to, err = time.Parse(time.RFC3339, f.from); err != nil {
				return nil, fmt.Errorf("goal %s: %w", g.Name, err)
			}
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// OpenGoals are the names of the goals that have not ended.
func OpenGoals(gs []Goal) []string {
	var out []string
	for _, g := range gs {
		if g.EndedAt.IsZero() {
			out = append(out, g.Name)
		}
	}
	return out
}

// LabelTasks says of tasks already there, in any state, which goal they are
// for. An empty Origin leaves what is known of where each came from.
func (s *Store) LabelTasks(ctx context.Context, l Label, names ...string) error {
	if l.Goal == "" {
		return fmt.Errorf("give the goal's name, or %q", GoalNone)
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := checkLabel(ctx, tx, l, false); err != nil {
			return err
		}
		for _, name := range names {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE name = ?", name).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("%s: %w", name, ErrNotFound)
			}
			if err := setLabel(ctx, tx, name, l); err != nil {
				return err
			}
		}
		return nil
	})
}

// checkLabel checks l against the goals. With whole, it is a new task's:
// where the project has an open goal, it says all there is to say.
func checkLabel(ctx context.Context, tx *sql.Tx, l Label, whole bool) error {
	if l.Origin != "" && !slices.Contains(Origins, l.Origin) {
		return fmt.Errorf("%q is no origin", l.Origin)
	}
	if !validRef(l.OriginRef) {
		return errors.New("what the task came from is too long, or has control characters")
	}
	switch l.Goal {
	case "", GoalNone:
	default:
		var ended string
		err := tx.QueryRowContext(ctx, "SELECT ended_at FROM goals WHERE name = ?", l.Goal).Scan(&ended)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%q: %w (cage goal add makes it, cage goal list shows them)", l.Goal, ErrNoGoal)
		}
		if err != nil {
			return err
		}
		if ended != "" {
			return fmt.Errorf("%q: %w (cage goal add opens it again)", l.Goal, ErrGoalEnded)
		}
	}
	if !whole || l.Goal != "" && l.Origin != "" {
		return nil
	}
	var open int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM goals WHERE ended_at = ''").Scan(&open); err != nil {
		return err
	}
	if open > 0 {
		return ErrLabel
	}
	return nil
}

// setLabel writes the task's label; an empty one writes nothing.
func setLabel(ctx context.Context, tx *sql.Tx, task string, l Label) error {
	if l == (Label{}) {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO task_goals (task, goal, origin, origin_ref) VALUES (?, ?, ?, ?)
		ON CONFLICT (task) DO UPDATE SET goal = excluded.goal,
			origin = CASE WHEN excluded.origin = '' THEN origin ELSE excluded.origin END,
			origin_ref = CASE WHEN excluded.origin = '' THEN origin_ref ELSE excluded.origin_ref END`,
		task, l.Goal, string(l.Origin), l.OriginRef)
	return err
}

// withLabels fills in the labels of the tasks.
func (s *Store) withLabels(ctx context.Context, ts []Task) error {
	rows, err := s.db.QueryContext(ctx, "SELECT task, goal, origin, origin_ref FROM task_goals")
	if err != nil {
		return err
	}
	defer rows.Close()
	by := map[string]Label{}
	for rows.Next() {
		var task string
		var l Label
		if err := rows.Scan(&task, &l.Goal, &l.Origin, &l.OriginRef); err != nil {
			return err
		}
		by[task] = l
	}
	for i := range ts {
		ts[i].Label = by[ts[i].Name]
	}
	return rows.Err()
}
