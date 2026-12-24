package state

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// waitingTitles are the titles of the tasks that wait, in their order.
func waitingTitles(t *testing.T, s *Store) []string {
	t.Helper()
	ts, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, k := range ts {
		if k.State == Waiting {
			out = append(out, k.Title)
		}
	}
	return out
}

// read is what the planner read: the tasks that wait, with when each last
// changed.
func read(t *testing.T, s *Store) map[string]time.Time {
	t.Helper()
	ts, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]time.Time{}
	for _, k := range ts {
		if k.State == Waiting {
			m[k.Name] = k.UpdatedAt
		}
	}
	return m
}

// manyPlanTasks are n tasks, each waiting on the one before it.
func manyPlanTasks(n int) []PlanTask {
	var ts []PlanTask
	for i := range n {
		k := PlanTask{Key: fmt.Sprintf("k%d", i), Title: "t"}
		if i > 0 {
			k.DependsOn = []string{fmt.Sprintf("k%d", i-1)}
		}
		ts = append(ts, k)
	}
	return ts
}

// A plan as large as the limits is taken.
func TestApplyPlanAtTheLimit(t *testing.T) {
	s, _, _ := open(t)
	names, err := s.ApplyPlan(ctx, Plan{Tasks: manyPlanTasks(MaxPlanTasks)}, read(t, s))
	if err != nil || len(names) != MaxPlanTasks {
		t.Fatalf("%d names, %v", len(names), err)
	}
}

// A plan adds its tasks with their
// dependencies, and puts the tasks of its order in the places they held
// between them; the others keep theirs.
func TestApplyPlan(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.Add(ctx, "a", "")
	s.Add(ctx, "b", "")
	c, _ := s.Add(ctx, "c", "")
	names, err := s.ApplyPlan(ctx, Plan{
		Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{a.Name}}, {Key: "y", Title: "y", DependsOn: []string{"x"}}},
		Order: []string{"y", c.Name, a.Name},
	}, read(t, s))
	if err != nil {
		t.Fatal(err)
	}
	// a, c and y held places 1, 3 and 5: y, c, a take them in turn; x,
	// not in the order, goes to the bottom.
	if got, want := waitingTitles(t, s), []string{"y", "b", "c", "a", "x"}; !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
	y, _ := s.Get(ctx, names["y"])
	if len(y.DependsOn) != 1 || y.DependsOn[0].Name != names["x"] {
		t.Errorf("y depends on %+v", y.DependsOn)
	}
}

// A task started since the planner read the list is left out of the
// order; one that did not wait then fails the plan, and nothing is written.
func TestApplyPlanAfterAStart(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.Add(ctx, "a", "")
	b, _ := s.Add(ctx, "b", "")
	c, _ := s.Add(ctx, "c", "")
	then := read(t, s)
	if err := s.Start(ctx, a.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyPlan(ctx, Plan{Order: []string{c.Name, a.Name, b.Name}}, then); err != nil {
		t.Fatal(err)
	}
	if got, want := waitingTitles(t, s), []string{"c", "b"}; !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
	if _, err := s.ApplyPlan(ctx, Plan{Tasks: []PlanTask{{Key: "x", Title: "x"}}, Order: []string{a.Name}}, read(t, s)); !errors.Is(err, ErrPlan) {
		t.Errorf("moving a task that did not wait: %v", err)
	}
	if got := waitingTitles(t, s); len(got) != 2 {
		t.Errorf("a failed plan wrote %v", got)
	}
}

// Dependencies that would never be met, or that do not hold, fail the plan.
func TestApplyPlanRefuses(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.Add(ctx, "a", "")
	d, _ := s.Add(ctx, "d", "")
	if err := s.Cancel(ctx, d.Name); err != nil {
		t.Fatal(err)
	}
	w, _ := s.AddAt(ctx, "w", "", Place{}, []string{d.Name})
	for name, p := range map[string]Plan{
		"cancelled":         {Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{d.Name}}}},
		"below a cancelled": {Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{w.Name}}}},
		"a bad key":         {Tasks: []PlanTask{{Key: "x\ny", Title: "x"}}},
		"missing":           {Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{"nope"}}}},
		"cycle":             {Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{"y"}}, {Key: "y", Title: "y", DependsOn: []string{"x"}}}},
		"same key":          {Tasks: []PlanTask{{Key: "x", Title: "x"}, {Key: "x", Title: "y"}}},
		"no title":          {Tasks: []PlanTask{{Key: "x"}}},
		"twice":             {Order: []string{a.Name, a.Name}},
		"key a name":        {Tasks: []PlanTask{{Key: a.Name, Title: "x"}}},
		"too many tasks":    {Tasks: manyPlanTasks(MaxPlanTasks + 1)},
		"too many deps":     {Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: slices.Repeat([]string{a.Name}, MaxPlanDeps+1)}}},
	} {
		if _, err := s.ApplyPlan(ctx, p, read(t, s)); !errors.Is(err, ErrPlan) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := waitingTitles(t, s); !slices.Equal(got, []string{"a", "w"}) {
		t.Errorf("failed plans wrote %v", got)
	}
}

// A new task the order does not name goes to the bottom, below the new
// tasks the order placed; a task revised since the planner read it keeps
// its place.
func TestApplyPlanBottomAndRevised(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.Add(ctx, "a", "")
	b, _ := s.Add(ctx, "b", "")
	then := read(t, s)
	time.Sleep(time.Second) // updated_at is to the second
	title := "b2"
	if err := s.Revise(ctx, b.Name, &title, nil, Place{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyPlan(ctx, Plan{
		Tasks: []PlanTask{{Key: "z", Title: "z"}, {Key: "x", Title: "x"}},
		Order: []string{"x", b.Name, a.Name},
	}, then); err != nil {
		t.Fatal(err)
	}
	// b kept its place; x and a swapped theirs; z is last.
	if got, want := waitingTitles(t, s), []string{"x", "b2", "a", "z"}; !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
}
