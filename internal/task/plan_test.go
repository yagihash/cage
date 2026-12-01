package task

import (
	"errors"
	"slices"
	"testing"
)

func waitingNames(t *testing.T, s *Store) []string {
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

// ADR-20261201T141137Z-d5d381f0: a plan adds its tasks with their
// dependencies, and puts the tasks of its order in the places they held
// between them; the others keep theirs.
func TestApplyPlan(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.Add(ctx, "a", "")
	b, _ := s.Add(ctx, "b", "")
	c, _ := s.Add(ctx, "c", "")
	names, err := s.ApplyPlan(ctx, Plan{
		Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{a.Name}}, {Key: "y", Title: "y", DependsOn: []string{"x"}}},
		Order: []string{"y", c.Name, a.Name},
	}, []string{a.Name, b.Name, c.Name})
	if err != nil {
		t.Fatal(err)
	}
	// a and c held places 1 and 3, y the last: y, c, a take them in turn.
	if got, want := waitingNames(t, s), []string{"y", "b", "c", "x", "a"}; !slices.Equal(got, want) {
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
	if err := s.Start(ctx, a.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyPlan(ctx, Plan{Order: []string{c.Name, a.Name, b.Name}}, []string{a.Name, b.Name, c.Name}); err != nil {
		t.Fatal(err)
	}
	if got, want := waitingNames(t, s), []string{"c", "b"}; !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
	if _, err := s.ApplyPlan(ctx, Plan{Tasks: []PlanTask{{Key: "x", Title: "x"}}, Order: []string{a.Name}}, []string{b.Name, c.Name}); !errors.Is(err, ErrPlan) {
		t.Errorf("moving a task that did not wait: %v", err)
	}
	if got := waitingNames(t, s); len(got) != 2 {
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
	r, _ := s.AddReview(ctx, ReviewTitle("o/r", 1), "")
	for name, p := range map[string]Plan{
		"cancelled":  {Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{d.Name}}}},
		"review":     {Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{r.Name}}}},
		"missing":    {Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{"nope"}}}},
		"cycle":      {Tasks: []PlanTask{{Key: "x", Title: "x", DependsOn: []string{"y"}}, {Key: "y", Title: "y", DependsOn: []string{"x"}}}},
		"same key":   {Tasks: []PlanTask{{Key: "x", Title: "x"}, {Key: "x", Title: "y"}}},
		"no title":   {Tasks: []PlanTask{{Key: "x"}}},
		"twice":      {Order: []string{a.Name, a.Name}},
		"key a name": {Tasks: []PlanTask{{Key: a.Name, Title: "x"}}},
	} {
		if _, err := s.ApplyPlan(ctx, p, []string{a.Name}); !errors.Is(err, ErrPlan) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := waitingNames(t, s); !slices.Equal(got, []string{"a"}) {
		t.Errorf("failed plans wrote %v", got)
	}
}
