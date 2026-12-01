package task

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/yagihash/cage/internal/agent"
)

// PlanTask is a task the planner adds (ADR-20261201T141137Z-d5d381f0). Key
// names it within its plan: the plan's dependencies and order refer to it
// by its key, as the store gives it its name only when it is added.
type PlanTask struct {
	Key, Title, Body string
	// DependsOn are the keys of other tasks of the plan, or the names of
	// tasks in the store.
	DependsOn []string
}

// Plan is the planner's answer: the tasks to add, and the new order of the
// tasks that wait, by name, or by key for a new task.
type Plan struct {
	Tasks []PlanTask
	Order []string
}

// ErrPlan means the plan does not hold: nothing of it is written.
var ErrPlan = errors.New("the plan does not hold")

// ApplyPlan writes the plan in one transaction, or nothing of it
// (ADR-20261201T141137Z-d5d381f0). waited are the tasks that waited when the
// planner read the list.
//
// A task of the order that waited then and does not now (it was started or
// cancelled since) is left out of the order: the round that started the
// planner starts tasks too. A task of the order that did not wait then, a
// dependency on a task that ended without being merged, on a review task, on
// a task that is not there, or one that would make a cycle, fails the whole
// plan. New tasks go to the bottom; then the tasks of the order take the
// places they held between them, in the plan's order, and every other task
// keeps its place. It returns the names of the new tasks, by key.
func (s *Store) ApplyPlan(ctx context.Context, p Plan, waited []string) (map[string]string, error) {
	keys := map[string]bool{}
	for _, t := range p.Tasks {
		if t.Key == "" || keys[t.Key] {
			return nil, fmt.Errorf("a task's key %q is empty or given twice: %w", t.Key, ErrPlan)
		}
		keys[t.Key] = true
		if err := CheckText(t.Title, t.Body); err != nil {
			return nil, fmt.Errorf("%s: %w: %w", t.Key, err, ErrPlan)
		}
	}
	names := map[string]string{}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, t := range p.Tasks {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE name = ?", t.Key).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return fmt.Errorf("the key %s is a task's name: %w", t.Key, ErrPlan)
			}
		}
		now := stamp(time.Now())
		for _, t := range p.Tasks {
			n, err := nextNumber(ctx, tx)
			if err != nil {
				return err
			}
			rank, err := placeRank(ctx, tx, "", Place{})
			if err != nil {
				return err
			}
			names[t.Key] = agent.TaskName(n)
			if _, err := tx.ExecContext(ctx, "INSERT INTO tasks (number, name, title, body, state, created_at, updated_at, rank, kind) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
				n, names[t.Key], t.Title, t.Body, Waiting, now, now, rank, Dev); err != nil {
				return err
			}
		}
		resolve := func(ref string) string {
			if n, ok := names[ref]; ok {
				return n
			}
			return ref
		}
		for _, t := range p.Tasks {
			var on []string
			for _, d := range t.DependsOn {
				d = resolve(d)
				var st State
				err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE name = ?", d).Scan(&st)
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("%s depends on %s, which is not there: %w", t.Key, d, ErrPlan)
				}
				if err != nil {
					return err
				}
				// It would never start, and would hold the planner back
				// with it.
				if st == Closed || st == Cancelled {
					return fmt.Errorf("%s depends on %s, which is %s: %w", t.Key, d, st, ErrPlan)
				}
				on = append(on, d)
			}
			if err := addDeps(ctx, tx, names[t.Key], on); err != nil {
				return fmt.Errorf("%s: %w: %w", t.Key, err, ErrPlan)
			}
		}
		return reorder(ctx, tx, p.Order, waited, names)
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}

// reorder puts the tasks of order in the places they hold between them, in
// that order, in tx.
func reorder(ctx context.Context, tx *sql.Tx, order, waited []string, names map[string]string) error {
	var moving, ranks []string
	seen := map[string]bool{}
	for _, ref := range order {
		name, isNew := names[ref]
		if !isNew {
			name = ref
			if !slices.Contains(waited, name) {
				return fmt.Errorf("%s did not wait when the planner read the tasks: %w", name, ErrPlan)
			}
		}
		if seen[name] {
			return fmt.Errorf("%s is in the order twice: %w", name, ErrPlan)
		}
		seen[name] = true
		var st State
		var k Kind
		var rank string
		err := tx.QueryRowContext(ctx, "SELECT state, kind, rank FROM tasks WHERE name = ?", name).Scan(&st, &k, &rank)
		if errors.Is(err, sql.ErrNoRows) || err == nil && st != Waiting {
			continue // changed since the planner read it: its place stays
		}
		if err != nil {
			return err
		}
		if k != Dev {
			return fmt.Errorf("%s is a %s task, which is not in the order: %w", name, k, ErrPlan)
		}
		moving = append(moving, name)
		ranks = append(ranks, rank)
	}
	slices.Sort(ranks)
	// The ranks are UNIQUE: the moving tasks step aside first, to ranks no
	// task holds (no rank has "~"), and then take their places.
	for _, name := range moving {
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET rank = '~' || name WHERE name = ?", name); err != nil {
			return err
		}
	}
	now := stamp(time.Now())
	for i, name := range moving {
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET rank = ?, updated_at = ? WHERE name = ?", ranks[i], now, name); err != nil {
			return err
		}
	}
	return nil
}
