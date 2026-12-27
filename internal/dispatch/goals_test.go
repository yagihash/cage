package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/state"
)

// goalRig is a rig that starts no developer, with the goal G1 planned with
// 2 tasks long ago as its clock has it, and a limit of 4 and a step of 2.
func goalRig(t *testing.T) (*rig, func(n int, o state.Origin) []string) {
	t.Helper()
	r := newRig(t, 0)
	r.cfg.GoalTasks = GoalTasks{Limit: 4, Step: 2}
	if err := r.store.AddGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	add := func(n int, o state.Origin) []string {
		t.Helper()
		var names []string
		for range n {
			tk, err := r.store.AddFor(ctx, "t", "", state.Place{}, nil, state.Label{Goal: "G1", Origin: o})
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, tk.Name)
		}
		return names
	}
	return r, add
}

func (r *rig) cancel(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := r.store.Cancel(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
}

// The operator is told once past the limit, again each step more, and anew
// only after the tasks were well below the limit.
func TestAGoalPastTheLimitIsToldOnce(t *testing.T) {
	r, add := goalRig(t)
	now := time.Now()
	r.d.Now = func() time.Time { return now }
	told := func(want int, when string) {
		t.Helper()
		now = now.Add(time.Minute)
		r.round(t)
		r.d.told = nil // a restart does not tell it again
		r.round(t)
		if len(r.notify.told) != want {
			t.Fatalf("%s: told %d times, want %d: %v", when, len(r.notify.told), want, r.notify.what)
		}
	}
	first := add(4, state.FromOther)
	told(0, "at the limit")
	fifth := add(1, state.FromSplit)
	told(1, "past it")
	if r.notify.told[0] != "G1" || !strings.Contains(r.notify.what[0], "cage goal decide G1 split|postpone|continue") {
		t.Errorf("told %q of %s", r.notify.what[0], r.notify.told[0])
	}
	sixth := add(1, state.FromSplit)
	told(1, "one more")
	r.cancel(t, fifth...)
	r.cancel(t, sixth...)
	told(1, "back at the limit")
	add(1, state.FromOther)
	told(1, "past it again, never well below")
	add(2, state.FromAnswer)
	told(2, "a step more")
	r.cancel(t, first...)
	told(2, "3 left")
	r.cancel(t, add(1, state.FromOther)...)
	ts, _ := r.store.List(ctx)
	for _, tk := range ts {
		if tk.State == state.Waiting {
			r.cancel(t, tk.Name)
			break
		}
	}
	told(2, "2 left")
	add(3, state.FromOther)
	told(3, "past it anew")
	// An ended goal is not counted.
	if err := r.store.EndGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	told(3, "ended")
	// Opened again, it is told of anew, whatever it was told of before.
	if err := r.store.AddGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	told(4, "opened again")
	// Not past a limit that was raised, however many more there are.
	r.cfg.GoalTasks.Limit = 100
	add(5, state.FromOther)
	told(4, "the limit raised")
}

// A goal below the limit is told of when more of its tasks were added than
// ended in a day, once until that is over, and not in its first day.
func TestAGoalThatGrowsIsToldOnce(t *testing.T) {
	r, add := goalRig(t)
	r.cfg.GoalTasks.Limit = 100
	if err := r.store.PlanGoal(ctx, "G1", 0); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r.d.Now = func() time.Time { return now }
	names := add(3, state.FromFollowUp)
	r.round(t)
	if len(r.notify.told) != 0 {
		t.Fatalf("told on its first day: %v", r.notify.what)
	}
	goals, _ := r.store.Goals(ctx)
	tasks, _ := r.store.List(ctx)
	if added, ended := growth("G1", tasks, now); added != 3 || ended != 0 {
		t.Errorf("growth %d, %d", added, ended)
	}
	if added, _ := growth("G1", tasks, now.Add(GrowthWindow+time.Minute)); added != 0 {
		t.Errorf("%d added a day later", added)
	}
	// As if it was planned the day before.
	now = goals[0].PlannedAt.Add(GrowthWindow)
	r.round(t)
	r.round(t)
	if len(r.notify.told) != 1 || !strings.Contains(r.notify.what[0], "3 were added and 0 ended") {
		t.Fatalf("told %v", r.notify.what)
	}
	r.cancel(t, names...)
	r.round(t)
	if gs, _ := r.store.Goals(ctx); gs[0].Told.Growing || gs[0].Told.At.IsZero() {
		t.Errorf("after it stopped growing: %+v", gs[0].Told)
	}
}

// The first tasks of a goal are no growth, however long before them it was
// made, or opened again; those a day after are.
func TestBegun(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }
	tasks := []state.Task{
		{Label: state.Label{Goal: "G1"}, CreatedAt: at(9)},
		{Label: state.Label{Goal: "G1"}, CreatedAt: at(5)},
		{Label: state.Label{Goal: "G2"}, CreatedAt: at(3)},
	}
	for _, c := range []struct {
		g    state.Goal
		want int
	}{
		{state.Goal{Name: "G1", CreatedAt: at(1)}, 5},
		{state.Goal{Name: "G1", CreatedAt: at(1), PlannedAt: at(6)}, 6},
		{state.Goal{Name: "G1", CreatedAt: at(1), PlannedAt: at(6), ReopenedAt: at(8)}, 9},
		{state.Goal{Name: "G1", CreatedAt: at(10)}, 10}, // its tasks were assigned
		{state.Goal{Name: "G3", CreatedAt: at(1)}, 1},
	} {
		if got := begun(c.g, tasks); !got.Equal(at(c.want)) {
			t.Errorf("%+v began at %s, want day %d", c.g, got, c.want)
		}
	}
}

func TestReportGoal(t *testing.T) {
	planned := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	task := func(name, goal string, st state.State, o state.Origin, after time.Duration, deps ...string) state.Task {
		tk := state.Task{Name: name, Title: "title of " + name, State: st, Label: state.Label{Goal: goal, Origin: o}, CreatedAt: planned.Add(after)}
		for _, d := range deps {
			dst := state.Waiting
			if strings.HasPrefix(d, "done") {
				dst = state.Merged
			}
			tk.DependsOn = append(tk.DependsOn, state.Dependency{Name: d, State: dst})
		}
		return tk
	}
	h := time.Hour
	tasks := []state.Task{
		task("done", "G1", state.Merged, state.FromOther, -h),
		task("gone", "G1", state.Cancelled, state.FromSplit, h),
		task("short", "G1", state.Running, state.FromSplit, h, "done"),
		task("end", "G1", state.Waiting, state.FromAnswer, h, "short", "mid"),
		task("mid", "", state.Waiting, "", h, "first"), // not the goal's, but on its way
		task("first", "G2", state.Waiting, state.FromOther, h),
		task("past", "G2", state.Waiting, state.FromOther, h, "end"), // longer, but not G1's
	}
	r := ReportGoal(state.Goal{Name: "G1", Planned: 1, PlannedAt: planned}, tasks)
	var chain []string
	for _, tk := range r.Chain {
		chain = append(chain, tk.Name)
	}
	if r.Open != 2 || r.Merged != 1 || r.Dropped != 1 || strings.Join(chain, " ") != "first mid end" {
		t.Errorf("open %d, merged %d, dropped %d, chain %v", r.Open, r.Merged, r.Dropped, chain)
	}
	text := r.Text(func(string) string { return "" })
	for _, want := range []string{"planned with 1 tasks", "2 have not ended", "added since: 3 (follow-up 0, answer 1, split 2, other 0;", "first → mid → end", "it can start, and waits for a free developer"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %s", want, text)
		}
	}
	// With no plan counted, it says so, and with nothing left, no line.
	r = ReportGoal(state.Goal{Name: "G3"}, tasks)
	if text := r.Text(func(string) string { return "" }); !strings.Contains(text, "was not recorded") || strings.Contains(text, "longest") {
		t.Errorf("text %s", text)
	}
}

func TestStanding(t *testing.T) {
	for want, tk := range map[string]state.Task{
		"never starts":  {State: state.Waiting, DependsOn: []state.Dependency{{Name: "x", State: state.Cancelled, Lost: true}}},
		"has started":   {State: state.Running},
		"waits for CI":  {State: state.PROpen, CIHeads: map[int]string{1: "h"}},
		"question":      {State: state.DesignQuestion},
		"task retry":    {State: state.ReviewStuck},
		"for a review,": {State: state.PROpen},
	} {
		if got := Standing(tk, ""); !strings.Contains(got, want) {
			t.Errorf("%s: %q", want, got)
		}
	}
	for _, st := range []state.State{state.Running, state.PROpen} {
		if got := Standing(state.Task{State: st}, "as a round found it"); got != "as a round found it" {
			t.Errorf("%s: %q", st, got)
		}
	}
	if got := Standing(state.Task{State: state.Waiting}, "of an earlier run"); !strings.Contains(got, "can start") {
		t.Errorf("waiting: %q", got)
	}
}
