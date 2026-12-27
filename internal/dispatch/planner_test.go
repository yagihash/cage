package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// fakePlanner answers with what it is given, and counts its runs.
type fakePlanner struct {
	mu     sync.Mutex
	runs   int
	answer string
	plan   state.Plan
	asks   []string
	err    error
	during func() // what happens while it runs
}

func (p *fakePlanner) Plan(context.Context, string, []string, []state.Task) (string, state.Plan, string, []string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs++
	if p.during != nil {
		p.during()
	}
	return p.answer, p.plan, "report", p.asks, p.err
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

// What the planner asks is told once by its words, whatever its answer and
// even when its tasks are refused; no ask costs the answer its tasks.
func TestThePlannersAsksAreToldOnce(t *testing.T) {
	p := &fakePlanner{answer: state.PlanStack, plan: state.Plan{Tasks: []state.PlanTask{{Key: "x", Title: "x"}}},
		asks: []string{"Let the App  write\nchecks.", " ", "", "Let the App write checks."}}
	r, _ := planRig(t, p)
	path := filepath.Join(t.TempDir(), notice.File)
	r.d.Notify = FileNotifier{LogNotifier: LogNotifier{r.d.Log}, Path: path}
	told := func() (out []string) {
		t.Helper()
		ns, err := notice.Read(path, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range ns {
			if n.Kind == notice.PlannerAsk && n.Task == "planner" {
				out = append(out, n.Text)
			}
		}
		return out
	}
	r.round(t)
	if ts, _ := r.store.List(ctx); len(ts) != 1 {
		t.Errorf("tasks %+v", ts)
	}
	if got := told(); !slices.Equal(got, []string{"Let the App write checks."}) {
		t.Fatalf("told %q", got)
	}

	// The next run asks for it again, and for one thing more.
	p.answer, p.plan = state.PlanWait, state.Plan{}
	p.asks = []string{"Let the App write checks.", "Split 00001-x."}
	r.store.Add(ctx, "y", "")
	r.round(t)
	if got := told(); p.count() != 2 || len(got) != 2 || got[1] != "Split 00001-x." {
		t.Fatalf("%d runs, told %q", p.count(), got)
	}

	// An answer whose tasks cannot be written still asks.
	p.err, p.asks = fmt.Errorf("%w: bad", ErrNoAnswer), []string{"Change the ruleset."}
	r.d.plan(ctx, "g", "h", "s", nil, nil)
	if got := told(); len(got) != 3 || got[2] != "Change the ruleset." {
		t.Errorf("told %q", got)
	}
}

// Asks past the limits are cut or dropped, and the answer is kept.
func TestThePlannersAsksAreBounded(t *testing.T) {
	p := &fakePlanner{answer: state.PlanReached, asks: []string{strings.Repeat("é", MaxAsk+5)}}
	for i := range MaxAsks + 3 {
		p.asks = append(p.asks, fmt.Sprintf("ask %d", i))
	}
	r, _ := planRig(t, p)
	r.round(t)
	if st, _ := r.store.PlannerState(ctx); st.Answer != state.PlanReached {
		t.Errorf("state %+v", st)
	}
	what := r.notify.what
	if len(what) != MaxAsks+1 { // and that the goals are reached
		t.Fatalf("told %d: %q", len(what), what)
	}
	if n := utf8.RuneCountInString(what[0]); n != MaxAsk {
		t.Errorf("the long ask has %d characters", n)
	}
	// The planner is shown the cut ask, and writes it again as it is.
	r.d.tellAsks(ctx, what[:1])
	if len(r.notify.what) != len(what) {
		t.Errorf("told again: %q", r.notify.what[len(what):])
	}
	if !strings.Contains(r.logs.String(), "dropped") {
		t.Errorf("the drop is not logged: %s", r.logs)
	}
}

// The asks told already that the planner repeats leave room for its new
// ones, wherever in the answer these are.
func TestRepeatedAsksLeaveRoomForNewOnes(t *testing.T) {
	r, _ := planRig(t, &fakePlanner{})
	var asks []string
	for i := range ToldAsks {
		asks = append(asks, fmt.Sprintf("old %d", i))
	}
	r.d.tellAsks(ctx, asks)
	for i := range NewAsks {
		asks = append(asks, fmt.Sprintf("new %d", i))
	}
	r.d.tellAsks(ctx, asks)
	if !slices.Equal(r.notify.what, asks) {
		t.Errorf("told %q", r.notify.what)
	}
}
