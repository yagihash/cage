package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yagihash/cage/internal/state"
)

// fakePlanner answers with what it is given, and counts its runs.
type fakePlanner struct {
	mu     sync.Mutex
	runs   int
	answer string
	plan   state.Plan
	err    error
	during func() // what happens while it runs
}

func (p *fakePlanner) Plan(context.Context, string, []string, []state.Task) (string, state.Plan, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs++
	if p.during != nil {
		p.during()
	}
	return p.answer, p.plan, "report", p.err
}

func (p *fakePlanner) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.runs
}

// planRig is a rig that starts no developer, with goals and a planner.
func planRig(t *testing.T, p *fakePlanner) (*rig, string) {
	t.Helper()
	r := newRig(t, 0)
	goals := filepath.Join(t.TempDir(), "goals.md")
	if err := os.WriteFile(goals, []byte("Build a todo CLI.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.d.Plan = NewPlan(p, goals)
	return r, goals
}

func (r *rig) round(t *testing.T) {
	t.Helper()
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.WaitPlans()
}

// With fewer tasks under way than
// PlanBelow, the planner is started and its tasks are written; it is not
// started again until what it read changes.
func TestThePlannerStacksTasks(t *testing.T) {
	p := &fakePlanner{answer: state.PlanStack, plan: state.Plan{Tasks: []state.PlanTask{{Key: "x", Title: "x"}}}}
	r, _ := planRig(t, p)
	r.round(t)
	if ts, _ := r.store.List(ctx); p.count() != 1 || len(ts) != 1 || ts[0].Title != "x" {
		t.Fatalf("%d runs, tasks %+v", p.count(), ts)
	}
	r.round(t)
	if p.count() != 1 {
		t.Errorf("started again with nothing changed: %d runs", p.count())
	}
	// A task the user adds is a change.
	r.store.Add(ctx, "y", "")
	r.round(t)
	if p.count() != 2 {
		t.Errorf("not started after a change: %d runs", p.count())
	}
}

// Enough tasks under way, or no goals, start no planner.
func TestThePlannerWaitsForItsTurn(t *testing.T) {
	p := &fakePlanner{answer: state.PlanWait}
	r, _ := planRig(t, p)
	for i := 0; i < PlanBelow; i++ {
		r.add(t, state.Waiting)
	}
	r.round(t)
	if p.count() != 0 {
		t.Errorf("started with %d tasks under way", PlanBelow)
	}
	r2, goals2 := planRig(t, p)
	os.Remove(goals2)
	r2.round(t)
	if p.count() != 0 {
		t.Errorf("started with no goals")
	}
}

// A reached answer is told to the user; failures stop the planner after
// MaxPlanFailures, until the goals change, and that is told once.
func TestThePlannerReachesAndFails(t *testing.T) {
	p := &fakePlanner{answer: state.PlanReached}
	r, _ := planRig(t, p)
	r.round(t)
	r.round(t)
	if p.count() != 1 || len(r.notify.told) != 1 {
		t.Fatalf("%d runs, told %v", p.count(), r.notify.told)
	}

	p = &fakePlanner{err: fmt.Errorf("%w: bad json", ErrNoAnswer)}
	r, goals := planRig(t, p)
	for i := 0; i < state.MaxPlanFailures+2; i++ {
		r.round(t)
	}
	if p.count() != state.MaxPlanFailures || len(r.notify.told) != 1 || !strings.Contains(r.notify.what[0], "stopped until goals.md changes") {
		t.Fatalf("%d runs, told %v", p.count(), r.notify.what)
	}
	os.WriteFile(goals, []byte("Build a todo CLI, in Go.\n"), 0o600)
	r.round(t)
	if p.count() != state.MaxPlanFailures+1 {
		t.Errorf("not started after the goals changed: %d runs", p.count())
	}
}

// An answer the store refuses counts as the planner's failure.
func TestAPlanTheStoreRefusesIsAFailure(t *testing.T) {
	p := &fakePlanner{answer: state.PlanStack, plan: state.Plan{Tasks: []state.PlanTask{{Key: "x", Title: "x", DependsOn: []string{"nope"}}}}}
	r, _ := planRig(t, p)
	r.round(t)
	st, _ := r.store.PlannerState(ctx)
	if st.Failures != 1 || !strings.Contains(st.Report, "not there") && !strings.Contains(st.Report, "nope") {
		t.Errorf("state %+v", st)
	}
	if ts, _ := r.store.List(ctx); len(ts) != 0 {
		t.Errorf("wrote %v", ts)
	}
}

// A task added while the planner runs is a change it did not see: it is
// started again.
func TestAChangeDuringThePlanStartsItAgain(t *testing.T) {
	p := &fakePlanner{answer: state.PlanWait}
	r, _ := planRig(t, p)
	p.during = func() { r.store.Add(ctx, "added meanwhile", "") }
	r.round(t)
	p.during = nil
	r.round(t)
	if p.count() != 2 {
		t.Errorf("%d runs", p.count())
	}
}

// A run that fails for something else than its answer (GitHub, the
// clone) is not counted, and the planner waits PlanRetry before the next.
func TestAPlannerThatCannotRunIsNotCounted(t *testing.T) {
	p := &fakePlanner{err: errors.New("cannot fetch main")}
	r, _ := planRig(t, p)
	r.round(t)
	r.round(t)
	st, _ := r.store.PlannerState(ctx)
	if p.count() != 1 || st.Failures != 0 || len(r.notify.told) != 0 {
		t.Errorf("%d runs, state %+v, told %v", p.count(), st, r.notify.told)
	}
}

// An answer that does not fit the goals because they changed while the
// planner ran is not the planner's failure.
func TestGoalsThatChangeDuringTheRunAreNoFailure(t *testing.T) {
	p := &fakePlanner{answer: state.PlanStack, plan: state.Plan{Tasks: []state.PlanTask{{Key: "x", Title: "x"}}}}
	r, _ := planRig(t, p)
	r.d.plan(ctx, "g", "h", "s", nil, nil)
	if st, _ := r.store.PlannerState(ctx); st.Failures != 0 || st.Answer == "" {
		t.Fatalf("without goals: %+v", st)
	}
	p.during = func() {
		if err := r.store.AddGoal(ctx, "G1"); err != nil {
			t.Error(err)
		}
	}
	r.d.plan(ctx, "g", "h", "s", nil, nil)
	if st, _ := r.store.PlannerState(ctx); st.Failures != 0 {
		t.Errorf("counted as a failure: %+v", st)
	}
	r.d.plan(ctx, "g", "h", "s", nil, nil) // the goal was there from the start
	if st, _ := r.store.PlannerState(ctx); st.Failures != 1 {
		t.Errorf("a plan with no goal: %+v", st)
	}
}
