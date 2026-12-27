package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/yagihash/cage/internal/agent"
)

// PlanTask is a task the planner adds. Key
// names it within its plan: the plan's dependencies and order refer to it
// by its key, as the store gives it its name only when it is added.
type PlanTask struct {
	Key, Title, Body string
	// DependsOn are the keys of other tasks of the plan, or the names of
	// tasks in the store.
	DependsOn []string
	// Label is the goal it is for; with no Origin, it is FromOther.
	Label
}

// Plan is the planner's answer: the tasks to add, and the new order of the
// tasks that wait, by name, or by key for a new task.
type Plan struct {
	Tasks []PlanTask
	Order []string
}

// ErrPlan means the plan does not hold: nothing of it is written.
var ErrPlan = errors.New("the plan does not hold")

// maxKey bounds a plan task's key.
const maxKey = 64

// A plan adds at most MaxPlanTasks tasks, each with at most MaxPlanDeps
// dependencies: the answer is an agent's, and one transaction writes all
// of it while every other reader of the store waits.
const (
	MaxPlanTasks = 50
	MaxPlanDeps  = 20
)

// ApplyPlan writes the plan in one transaction, or nothing of it. waited are the tasks that waited when the
// planner read the list, with when each was last changed then.
//
// A task of the order that has changed since (it was started, cancelled,
// or revised) is left out of the order: the round that started the planner
// starts tasks too. A task of the order that did not wait then, a
// dependency that can never be met (on a task that ended without being
// merged, or that waits on one, however far down), on a
// task that is not there, or one that would make a cycle, fails the whole
// plan. The tasks of the order take the places they held between them, in
// the plan's order, new ones counted at the bottom; every other task keeps
// its place, and a new task not in the order goes to the bottom. It
// returns the names of the new tasks, by key.
func (s *Store) ApplyPlan(ctx context.Context, p Plan, waited map[string]time.Time) (map[string]string, error) {
	if len(p.Tasks) > MaxPlanTasks {
		return nil, fmt.Errorf("the plan adds %d tasks; the limit is %d: %w", len(p.Tasks), MaxPlanTasks, ErrPlan)
	}
	keys := map[string]bool{}
	for _, t := range p.Tasks {
		if len(t.DependsOn) > MaxPlanDeps {
			return nil, fmt.Errorf("%q has %d dependencies; the limit is %d: %w", t.Key, len(t.DependsOn), MaxPlanDeps, ErrPlan)
		}
		if t.Key == "" || keys[t.Key] || len(t.Key) > maxKey || CheckText(t.Key, "") != nil {
			return nil, fmt.Errorf("a task's key %q is empty, too long, not text, or given twice: %w", t.Key, ErrPlan)
		}
		keys[t.Key] = true
		if err := CheckText(t.Title, t.Body); err != nil {
			return nil, fmt.Errorf("%q: %w: %w", t.Key, err, ErrPlan)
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
				return fmt.Errorf("the key %q is a task's name: %w", t.Key, ErrPlan)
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
			l := t.Label
			if l.Origin == "" && l.Goal != "" {
				l.Origin = FromOther
			}
			if !validRef(l.OriginRef) {
				l.OriginRef = "" // it only informs: not worth the whole plan
			}
			if err := checkLabel(ctx, tx, l, true); err != nil {
				return fmt.Errorf("%q: %w: %w", t.Key, err, ErrPlan)
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO tasks (number, name, title, body, state, created_at, updated_at, rank) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
				n, names[t.Key], t.Title, t.Body, Waiting, now, now, rank); err != nil {
				return err
			}
			if err := setLabel(ctx, tx, names[t.Key], l); err != nil {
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
				on = append(on, resolve(d))
			}
			err := addDeps(ctx, tx, names[t.Key], on)
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrCycle) {
				return fmt.Errorf("%q: %w: %w", t.Key, err, ErrPlan)
			}
			if err != nil {
				return err
			}
		}
		// A new task that waits on a task that ended without being merged,
		// however far down, would never start, and would hold the planner
		// back with it.
		for _, t := range p.Tasks {
			lost, err := lostBelow(ctx, tx, names[t.Key])
			if err != nil {
				return err
			}
			if lost != "" {
				return fmt.Errorf("%q waits on %s, which ended without being merged: %w", t.Key, lost, ErrPlan)
			}
		}
		if err := reorder(ctx, tx, p.Order, waited, names); err != nil {
			return err
		}
		// A new task not in the order goes to the bottom, below the new
		// tasks the order placed.
		listed := map[string]bool{}
		for _, ref := range p.Order {
			listed[ref] = true
		}
		for _, t := range p.Tasks {
			if listed[t.Key] {
				continue
			}
			rank, err := placeRank(ctx, tx, names[t.Key], Place{Bottom: true})
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE tasks SET rank = ? WHERE name = ?", rank, names[t.Key]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}

// lostBelow returns a task that name waits on, however far down, that
// ended without being merged ("" if there is none).
func lostBelow(ctx context.Context, tx *sql.Tx, name string) (string, error) {
	edges, err := loadEdges(ctx, tx)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	stack := append([]string{}, edges[name]...)
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[n] {
			continue
		}
		seen[n] = true
		var st State
		if err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE name = ?", n).Scan(&st); err != nil {
			return "", err
		}
		switch st {
		case Closed, Cancelled:
			return n, nil
		case Merged:
			continue // met: what it waited on does not matter
		}
		stack = append(stack, edges[n]...)
	}
	return "", nil
}

// reorder puts the tasks of order in the places they hold between them, in
// that order, in tx.
func reorder(ctx context.Context, tx *sql.Tx, order []string, waited map[string]time.Time, names map[string]string) error {
	var moving, ranks []string
	seen := map[string]bool{}
	for _, ref := range order {
		name, isNew := names[ref]
		var then time.Time
		if !isNew {
			name = ref
			var ok bool
			if then, ok = waited[name]; !ok {
				return fmt.Errorf("%q did not wait when the planner read the tasks: %w", name, ErrPlan)
			}
		}
		if seen[name] {
			return fmt.Errorf("%q is in the order twice: %w", name, ErrPlan)
		}
		seen[name] = true
		var st State
		var rank, updated string
		err := tx.QueryRowContext(ctx, "SELECT state, rank, updated_at FROM tasks WHERE name = ?", name).Scan(&st, &rank, &updated)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (st != Waiting || !isNew && updated != stamp(then)) {
			continue // changed since the planner read it: its place stays
		}
		if err != nil {
			return err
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
