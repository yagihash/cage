package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The planner's answers (ADR-20261201T141137Z-d5d381f0).
const (
	PlanStack   = "stack"
	PlanWait    = "wait"
	PlanReached = "reached"
)

// MaxPlanFailures is how many planner runs in a row may end without an
// answer cage can write before the planner is not started again until the
// goals change (ADR-20261201T141137Z-d5d381f0). A constant: a planner that
// fails this often does not mend by itself.
const MaxPlanFailures = 3

// PlannerState is what the store keeps of the project's planner
// (ADR-20261201T141137Z-d5d381f0), so that a restart forgets none of it.
type PlannerState struct {
	// Answer is the planner's last answer that was written: stack, wait or
	// reached; empty before the first, and after a failure.
	Answer string
	// Goals is the hash of the goals of the last answer or failure, and
	// Seen what the tasks were then (Seen of the store).
	Goals, Seen string
	// Failures counts the runs in a row, on these goals, that ended
	// without an answer that was written.
	Failures int
	// Report is the last answer's report, or why the last run failed.
	Report string
	At     time.Time
}

// Stopped reports whether the planner is not started again until the
// goals change: it failed too often.
func (p PlannerState) Stopped(goals string) bool {
	return p.Failures >= MaxPlanFailures && p.Goals == goals
}

// PlannerState reads the planner's state; the zero state before any run.
func (s *Store) PlannerState(ctx context.Context) (PlannerState, error) {
	var p PlannerState
	var at string
	err := s.db.QueryRowContext(ctx, "SELECT answer, goals, seen, failures, report, at FROM planner WHERE id = 1").
		Scan(&p.Answer, &p.Goals, &p.Seen, &p.Failures, &p.Report, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return PlannerState{}, nil
	}
	if err != nil {
		return p, err
	}
	if at != "" {
		if p.At, err = time.Parse(time.RFC3339, at); err != nil {
			return p, err
		}
	}
	return p, nil
}

// Seen is what the planner's starting depends on in the tasks now: how
// many dev tasks there are, and how many of them have ended. A task added,
// or one that ended, changes it.
func (s *Store) Seen(ctx context.Context) (string, error) {
	var all, ended int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(state IN (?, ?, ?)), 0) FROM tasks WHERE kind = ?", Merged, Closed, Cancelled, Dev).Scan(&all, &ended)
	return fmt.Sprintf("%d/%d", ended, all), err
}

// SeenPlus is seen (of Seen) with added more tasks.
func SeenPlus(seen string, added int) string {
	var ended, all int
	if _, err := fmt.Sscanf(seen, "%d/%d", &ended, &all); err != nil {
		return seen
	}
	return fmt.Sprintf("%d/%d", ended, all+added)
}

// RecordPlanAnswer keeps the planner's answer, written, on goals, with
// what the tasks were when it read them: the failures in a row end.
func (s *Store) RecordPlanAnswer(ctx context.Context, answer, goals, seen, report string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO planner (id, answer, goals, seen, failures, report, at) VALUES (1, ?, ?, ?, 0, ?, ?)
		ON CONFLICT (id) DO UPDATE SET answer = excluded.answer, goals = excluded.goals, seen = excluded.seen, failures = 0, report = excluded.report, at = excluded.at`,
		answer, goals, seen, Question(report), stamp(time.Now()))
	return err
}

// RecordPlanFailure counts a run on goals that ended without an answer
// that was written, when the tasks were seen, and returns the failures in
// a row. A failure on other goals counts from one. The last answer is
// forgotten: it was given on what has changed since.
func (s *Store) RecordPlanFailure(ctx context.Context, goals, seen, why string) (int, error) {
	var n int
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var was string
		err := tx.QueryRowContext(ctx, "SELECT goals, failures FROM planner WHERE id = 1").Scan(&was, &n)
		if errors.Is(err, sql.ErrNoRows) {
			n = 0
		} else if err != nil {
			return err
		}
		if was != goals {
			n = 0
		}
		n++
		_, err = tx.ExecContext(ctx, `INSERT INTO planner (id, answer, goals, seen, failures, report, at) VALUES (1, '', ?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET answer = '', goals = excluded.goals, seen = excluded.seen, failures = excluded.failures, report = excluded.report, at = excluded.at`,
			goals, seen, n, Question(why), stamp(time.Now()))
		return err
	})
	return n, err
}
