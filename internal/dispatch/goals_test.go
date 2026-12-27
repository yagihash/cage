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

// A goal is told of when it takes half its plan more, however fast its tasks
// end, again each half more, and anew once it was back near its plan or was
// planned again.
func TestAGoalFarPastItsPlanIsTold(t *testing.T) {
	r, add := goalRig(t)
	r.cfg.GoalTasks.Limit = 100
	now := time.Now()
	r.d.Now = func() time.Time { return now }
	told := func(want int, when string) {
		t.Helper()
		now = now.Add(time.Minute)
		r.round(t)
		r.d.told = nil
		r.round(t)
		if len(r.notify.told) != want {
			t.Fatalf("%s: told %d times, want %d: %v", when, len(r.notify.told), want, r.notify.what)
		}
	}
	plan := func(n int) {
		t.Helper()
		if err := r.store.PlanGoal(ctx, "G1", n); err != nil {
			t.Fatal(err)
		}
	}
	add(8, state.FromOther)
	told(0, "no plan counted")
	plan(8)
	told(0, "as planned")
	first := add(3, state.FromFollowUp)
	told(0, "less than half more")
	r.cancel(t, first...)
	others := add(3, state.FromAnswer)
	told(0, "three others in place of three")
	more := add(1, state.FromAnswer)
	told(1, "half more")
	if !strings.Contains(r.notify.what[0], "takes 4 tasks more than the 8 it was planned with") {
		t.Errorf("told %q", r.notify.what[0])
	}
	more = append(more, add(3, state.FromSplit)...)
	told(1, "less than a half more again")
	more = append(more, add(1, state.FromSplit)...)
	told(2, "twice the half")
	r.cancel(t, more...)
	told(2, "3 more than planned")
	r.cancel(t, others[0])
	told(2, "near the plan")
	add(2, state.FromOther)
	told(3, "half more anew")
	plan(12)
	told(3, "planned again")
	add(6, state.FromOther)
	told(4, "half of the new plan more")
	add(6, state.FromOther)
	told(5, "twice")
	trimmed := add(6, state.FromOther)
	told(6, "three times")
	r.cancel(t, trimmed...)
	r.cancel(t, add(1, state.FromOther)...)
	told(6, "trimmed")
	add(6, state.FromOther)
	told(7, "grown again")
	// Opened again, it has no plan until one is counted.
	if err := r.store.EndGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	if err := r.store.AddGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	told(7, "opened again")
}

func TestOver(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		planned, merged, open, over, step int
	}{
		{10, 0, 10, 0, 5},
		{10, 9, 6, 5, 5},
		{11, 2, 3, -6, 6},
		{2, 1, 3, 2, 3},
		{0, 1, 2, 3, 3},
	} {
		r := GoalReport{Goal: state.Goal{Planned: c.planned, PlannedAt: at}, Merged: c.merged, Open: c.open}
		if r.Over() != c.over || overStep(c.planned) != c.step {
			t.Errorf("%+v: over %d, step %d", c, r.Over(), overStep(c.planned))
		}
	}
	if over := (GoalReport{Open: 9}).Over(); over != 0 {
		t.Errorf("with no plan, over %d", over)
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
	if r.Joined != 0 {
		t.Errorf("joined %d", r.Joined)
	}
	if r := ReportGoal(state.Goal{Name: "G1", PlannedAt: planned}, tasks); r.Joined != 1 || !strings.Contains(r.Text(func(string) string { return "" }), "1 tasks from before the plan are not in it") {
		t.Errorf("joined %d: %s", r.Joined, r.Text(func(string) string { return "" }))
	}
	if r.Open != 2 || r.Merged != 1 || r.Dropped != 1 || strings.Join(chain, " ") != "first mid end" {
		t.Errorf("open %d, merged %d, dropped %d, chain %v", r.Open, r.Merged, r.Dropped, chain)
	}
	text := r.Text(func(string) string { return "" })
	for _, want := range []string{"planned with 1 tasks", "and 2 have not ended", "since then 0 merged and 3 were added (follow-up 0, answer 1, split 2, other 0;", "first → mid → end", "it can start, and waits for a free developer"} {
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
