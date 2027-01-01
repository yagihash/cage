package state

import (
	"errors"
	"testing"
)

// A project with no goal needs none; once one is open, a new task says its
// goal, or none, and where it came from.
func TestANewTaskSaysItsGoalOnceThereIsOne(t *testing.T) {
	s, _, _ := open(t)
	add := func(l Label) (Task, error) { return s.AddFor(ctx, "t", "", Place{}, nil, l) }
	if _, err := add(Label{}); err != nil {
		t.Fatalf("with no goal: %v", err)
	}
	if _, err := add(Label{Goal: "G1", Origin: FromOther}); !errors.Is(err, ErrNoGoal) {
		t.Errorf("an unknown goal: %v", err)
	}
	for _, bad := range []string{"", "none", "a b", "-x", "é"} {
		if err := s.AddGoal(ctx, bad); err == nil {
			t.Errorf("%q was taken as a goal's name", bad)
		}
	}
	if err := s.AddGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	for _, l := range []Label{{}, {Goal: "G1"}, {Origin: FromSplit}} {
		if _, err := add(l); !errors.Is(err, ErrLabel) {
			t.Errorf("%+v: %v", l, err)
		}
	}
	if _, err := add(Label{Goal: "G1", Origin: "elsewhere"}); err == nil {
		t.Error("an unknown origin was taken")
	}
	before, _ := s.List(ctx)
	for _, l := range []Label{{Goal: "G1", Origin: FromSplit, OriginRef: before[0].Name}, {Goal: GoalNone, Origin: FromOther}} {
		tk, err := add(l)
		if err != nil {
			t.Fatal(err)
		}
		if tk.Label != l {
			t.Errorf("label %+v, want %+v", tk.Label, l)
		}
	}
	// An ended goal takes no task, and with none open none is needed.
	if err := s.EndGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	if _, err := add(Label{Goal: "G1", Origin: FromOther}); !errors.Is(err, ErrGoalEnded) {
		t.Errorf("an ended goal: %v", err)
	}
	if _, err := add(Label{}); err != nil {
		t.Errorf("with no open goal: %v", err)
	}
	if err := s.EndGoal(ctx, "G2"); !errors.Is(err, ErrNoGoal) {
		t.Errorf("the end of no goal: %v", err)
	}
}

func TestLabelTasksAndThePlan(t *testing.T) {
	s, _, _ := open(t)
	a, _ := s.AddFor(ctx, "a", "", Place{}, nil, Label{Goal: GoalNone, Origin: FromFollowUp, OriginRef: "#3"})
	b, _ := s.Add(ctx, "b", "")
	if err := s.AddGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	// One that is not there changes nothing.
	if err := s.LabelTasks(ctx, Label{Goal: "G1"}, a.Name, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no task: %v", err)
	}
	if got, _ := s.Get(ctx, a.Name); got.Goal != GoalNone {
		t.Errorf("changed all the same: %+v", got.Label)
	}
	if err := s.LabelTasks(ctx, Label{Origin: FromSplit}, a.Name); err == nil {
		t.Error("no goal was taken")
	}
	// The origin stays when none is given.
	if err := s.LabelTasks(ctx, Label{Goal: "G1"}, a.Name, b.Name); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, a.Name); got.Label != (Label{"G1", FromFollowUp, "#3"}) {
		t.Errorf("label %+v", got.Label)
	}
	if err := s.PlanGoal(ctx, "G1", 2); err != nil {
		t.Fatal(err)
	}
	if err := s.AddGoal(ctx, "G1"); err != nil { // again: opened, not made anew
		t.Fatal(err)
	}
	gs, err := s.Goals(ctx)
	if err != nil || len(gs) != 1 || gs[0].Planned != 2 || gs[0].PlannedAt.IsZero() || !gs[0].EndedAt.IsZero() {
		t.Errorf("goals %+v, %v", gs, err)
	}
	// A plan's task needs a goal too; with no origin, it is another.
	if _, err := s.ApplyPlan(ctx, Plan{Tasks: []PlanTask{{Key: "x", Title: "x"}}}, nil); !errors.Is(err, ErrPlan) {
		t.Errorf("a plan's task of no goal: %v", err)
	}
	names, err := s.ApplyPlan(ctx, Plan{Tasks: []PlanTask{{Key: "x", Title: "x", Label: Label{Goal: "G1", OriginRef: "a\nb"}}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, names["x"]); got.Label != (Label{Goal: "G1", Origin: FromOther}) {
		t.Errorf("the plan's label %+v", got.Label)
	}
}

func TestParseOrigin(t *testing.T) {
	for in, want := range map[string]Label{
		"split:00012-brave-otter": {Origin: FromSplit, OriginRef: "00012-brave-otter"},
		"follow-up:#34":           {Origin: FromFollowUp, OriginRef: "#34"},
		"other":                   {Origin: FromOther},
	} {
		if o, ref, err := ParseOrigin(in); err != nil || o != want.Origin || ref != want.OriginRef {
			t.Errorf("%s: %s %s %v", in, o, ref, err)
		}
	}
	for _, bad := range []string{"", "followup", "split:"} {
		if _, _, err := ParseOrigin(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// A store of form 20 has no goals: the upgrade makes them, and keeps the
// tasks, which say none.
func TestUpgradeFromForm20MakesTheGoals(t *testing.T) {
	s, st, claims := open(t)
	d, _ := s.Add(ctx, "a", "")
	for _, q := range []string{"DROP TABLE promise_goals", "DROP TABLE promise_tasks", "DROP TABLE promises", "DROP TABLE goal_decisions", "DROP TABLE goals", "DROP TABLE task_goals", "PRAGMA user_version = 20"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	s, err := Open(st, claims)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := s.Get(ctx, d.Name); err != nil || got.Label != (Label{}) {
		t.Errorf("after the upgrade: %+v, %v", got, err)
	}
	if err := s.AddGoal(ctx, "G1"); err != nil {
		t.Error(err)
	}
}
