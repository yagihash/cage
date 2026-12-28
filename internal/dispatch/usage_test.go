package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/state"
)

// stream writes a developer's stream whose last report of the 7d window is
// at utilization u, resetting at reset.
func stream(t *testing.T, dir string, u string, reset time.Time) {
	t.Helper()
	line := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","rateLimitType":"seven_day","unifiedWindows":{"seven_day":{"utilization":` + u + `,"resetsAt":` + strconv.FormatInt(reset.Unix(), 10) + `,"status":"allowed_warning"}}}}`
	if err := os.WriteFile(filepath.Join(dir, "00001-a-20261211T000000.000000000Z.jsonl"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Past a window's limit, no developer is
// started or woken, and the planner is not started, until the window
// starts again; cage review and cage task list read the hold from the
// state directory.
func TestUsagePastItsLimitHoldsEveryAgent(t *testing.T) {
	dev := &reasonOf{name: "changes requested", on: map[string]bool{}, head: "h1"}
	r := newRig(t, 2, dev)
	stateDir, sessions := t.TempDir(), t.TempDir()
	r.d.PullsDir, r.d.Sessions = stateDir, sessions
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	reset := now.Add(48 * time.Hour)
	r.d.Now = func() time.Time { return now }
	stream(t, sessions, "0.98", reset)

	started := r.add(t, state.PROpen)
	dev.on[started] = true
	waiting := r.add(t, state.Waiting)
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.starts) != 0 || len(r.actor.wakes) != 0 {
		t.Fatalf("held, yet started %v and woke %v", r.actor.starts, r.actor.wakes)
	}
	kept, err := quota.Read(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := kept.Held(now); !ok || h.Window != quota.SevenDay || h.Limit != 98 || !h.Until.Equal(reset) {
		t.Errorf("kept %+v %v", h, ok)
	}
	if n := strings.Count(r.logs.String(), "holding every agent"); n != 1 {
		t.Errorf("logged the hold %d times, want 1", n)
	}
	// Another round says nothing new.
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(r.logs.String(), "holding every agent"); n != 1 {
		t.Errorf("logged the hold %d times after two rounds, want 1", n)
	}

	// The window starts again: the agents go on.
	now = reset
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.wakes) != 1 || len(r.actor.starts) != 1 || r.actor.starts[0] != waiting {
		t.Errorf("after the reset, woke %v and started %v", r.actor.wakes, r.actor.starts)
	}
	if !strings.Contains(r.logs.String(), "no longer held") {
		t.Errorf("the end of the hold is not logged:\n%s", r.logs)
	}
}

func TestUsageBelowItsLimitHoldsNothing(t *testing.T) {
	r := newRig(t, 1)
	sessions := t.TempDir()
	r.d.PullsDir, r.d.Sessions = t.TempDir(), sessions
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	r.d.Now = func() time.Time { return now }
	stream(t, sessions, "0.97", now.Add(time.Hour))
	r.add(t, state.Waiting)
	if err := r.d.Round(ctx); err != nil || len(r.actor.starts) != 1 {
		t.Errorf("started %v, %v", r.actor.starts, err)
	}
	// The limit is read each round: lowered, it holds.
	r.cfg.Usage = quota.Limits{quota.SevenDay: 90}
	r.add(t, state.Waiting)
	r.actor.starts = nil
	n := 2
	r.cfg.Developers = &n
	if err := r.d.Round(ctx); err != nil || len(r.actor.starts) != 0 {
		t.Errorf("with the limit at 90%%, started %v, %v", r.actor.starts, err)
	}
}

// modelRig is a rig whose store has a task in the extra place on fable, and
// whose streams say that fable's own limit is used up until reset.
func modelRig(t *testing.T, developers int, st state.State) (r *rig, x string, now *time.Time, reset time.Time) {
	t.Helper()
	r = newRig(t, developers)
	x = r.add(t, st)
	r.model(t, x, "fable")
	r.d.PullsDir, r.d.Sessions = t.TempDir(), t.TempDir()
	at := time.Now()
	now, reset = &at, at.Add(48*time.Hour).Truncate(time.Second)
	r.d.Now = func() time.Time { return *now }
	name := filepath.Join(r.d.Sessions, "00009-gone-20261211T000000.000000000Z.jsonl")
	if err := quota.WriteRunModel(name, "fable"); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"seven_day","usageScopes":{"claimed":{"usage_scope":"s1","utilization":1,"resets_at":` + strconv.FormatInt(reset.Unix(), 10) + `,"at_limit":true},"others":{}}},"written_at":"` + at.UTC().Format(time.RFC3339Nano) + `"}`
	if err := os.WriteFile(name, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return r, x, now, reset
}

func (r *rig) model(t *testing.T, name, model string) {
	t.Helper()
	if err := r.store.GiveExtra(ctx, name, model); err != nil {
		t.Fatal(err)
	}
}

// The used-up limit of the extra place's model holds the start of that task
// alone, until the limit resets; the task keeps the place.
func TestAModelsLimitHoldsItsTaskAlone(t *testing.T) {
	r, x, now, reset := modelRig(t, 1, state.Waiting)
	a := r.add(t, state.Waiting)
	r.round(t)
	r.round(t)
	if len(r.actor.starts) == 0 || slices.Contains(r.actor.starts, x) || r.actor.starts[0] != a {
		t.Fatalf("started %v, want %s and not %s", r.actor.starts, a, x)
	}
	log := r.logs.String()
	if strings.Count(log, "holding the task in the extra place") != 1 || strings.Contains(log, "holding every agent") || !strings.Contains(log, "cage task extra "+x) {
		t.Errorf("the hold is not logged once, as the task's:\n%s", log)
	}
	if tk, _ := r.store.Get(ctx, x); !tk.Extra || tk.ExtraModel != "fable" {
		t.Errorf("the task lost the place or the model: %+v", tk)
	}
	if kept, err := quota.Read(r.d.PullsDir); err != nil {
		t.Error(err)
	} else if _, all := kept.Held(*now); all {
		t.Error("cage review is told to hold the reviewers")
	} else if h, held := kept.HeldModel("fable", *now); !held || !h.Until.Equal(reset) {
		t.Errorf("kept %+v %v", h, held)
	}
	*now = reset
	r.actor.starts = nil
	r.round(t)
	r.round(t)
	if !slices.Contains(r.actor.starts, x) {
		t.Errorf("after the reset, started %v, want %s", r.actor.starts, x)
	}
	if n := strings.Count(r.logs.String(), "no longer held for its model"); n != 1 {
		t.Errorf("logged the end %d times, want 1", n)
	}
}

// Wakes are held as starts are, and the others' are not.
func TestAModelsLimitHoldsItsTasksWakes(t *testing.T) {
	r, x, _, _ := modelRig(t, 1, state.PROpen)
	a := r.add(t, state.PROpen)
	m, h := Developer, "h1"
	r.d.Look = lookAs(&m, &h)
	r.round(t)
	if len(r.actor.wakes) != 1 || r.actor.wakes[0].Task.Name != a {
		t.Fatalf("woke %v, want %s and not %s", r.actor.wakes, a, x)
	}
	if at := r.d.lastTurn[x]; !strings.Contains(at, "fable") {
		t.Errorf("found at %q", at)
	}
}

// The task runs at once when it is given another model, or none, or loses
// the place.
func TestTheOperatorEndsAModelsHold(t *testing.T) {
	for name, end := range map[string]func(*testing.T, *rig, string){
		"no model":      func(t *testing.T, r *rig, x string) { r.model(t, x, "") },
		"another model": func(t *testing.T, r *rig, x string) { r.model(t, x, "opus") },
		"--off": func(t *testing.T, r *rig, x string) {
			if err := r.store.TakeExtra(ctx, x); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, x, _, _ := modelRig(t, 1, state.Waiting)
			r.round(t)
			if len(r.actor.starts) != 0 {
				t.Fatalf("started %v", r.actor.starts)
			}
			end(t, r, x)
			r.round(t)
			if !slices.Equal(r.actor.starts, []string{x}) {
				t.Errorf("started %v, want %s", r.actor.starts, x)
			}
			if !strings.Contains(r.logs.String(), "no longer held for its model") {
				t.Errorf("the end is not logged:\n%s", r.logs)
			}
		})
	}
}

// The planner goes on while one model's limit holds its task.
func TestThePlannerGoesOnBesideAModelsHold(t *testing.T) {
	r, _, _, _ := modelRig(t, 1, state.Waiting)
	goals := filepath.Join(t.TempDir(), "goals.md")
	if err := os.WriteFile(goals, []byte("# g\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &countPlanner{}
	r.d.Plan = NewPlan(p, goals)
	r.round(t)
	r.d.WaitPlans()
	if p.n != 1 {
		t.Errorf("the planner ran %d times, want 1", p.n)
	}
}

type countPlanner struct{ n int }

func (p *countPlanner) Plan(context.Context, string, []string, []state.Task) (string, state.Plan, string, []string, error) {
	p.n++
	return state.PlanWait, state.Plan{}, "", nil, nil
}

// The time cage holds a task for its model's limit is not a turn, nor a
// place in the queue, that lasts too long.
func TestAModelsHoldIsNotToldAsAStall(t *testing.T) {
	r, x, now, _ := modelRig(t, 1, state.PROpen)
	m, h := Developer, "h1"
	r.d.Look = lookAs(&m, &h)
	r.round(t)
	*now = now.Add(LongWait + time.Hour)
	r.round(t)
	if len(r.notify.told) != 0 {
		t.Errorf("told of %s: %v", x, r.notify.what)
	}

	r, x, now, _ = modelRig(t, 0, state.Waiting)
	if err := r.store.AddGoal(ctx, "G"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.AddFor(ctx, "behind", "", state.Place{}, []string{x}, state.Label{Goal: "G", Origin: state.FromOther}); err != nil {
		t.Fatal(err)
	}
	one := 1
	r.cfg.Developers = &one
	r.busy[r.add(t, state.Running)] = true
	r.round(t)
	*now = now.Add(LongQueue + time.Minute)
	r.round(t)
	for i, n := range r.notify.told {
		if n == x {
			t.Errorf("told of %s: %s", x, r.notify.what[i])
		}
	}
}

// The model given while the round reads GitHub counts: the run would start
// on it.
func TestAModelGivenDuringTheRoundIsHeld(t *testing.T) {
	r, x, _, _ := modelRig(t, 1, state.PROpen)
	r.model(t, x, "")
	r.d.Look = func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
		r.model(t, x, "fable")
		return TaskSnapshot{}, Developer, "x", nil
	}
	r.round(t)
	if len(r.actor.wakes) != 0 {
		t.Errorf("woke %v on a model whose limit is used up", r.actor.wakes)
	}
}

// A run that the limit cuts off after the round read the streams, and before
// it looks at the task, is not woken again in that round.
func TestALimitReachedDuringTheRoundHolds(t *testing.T) {
	r, x, _, _ := modelRig(t, 1, state.PROpen)
	if err := r.store.RecordWake(ctx, x, "h1", true); err != nil {
		t.Fatal(err)
	}
	stream := filepath.Join(r.d.Sessions, "00009-gone-20261211T000000.000000000Z.jsonl")
	said, err := os.ReadFile(stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stream, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ended := false
	r.d.Busy = func(string) (bool, error) {
		if !ended {
			ended = true
			if err := os.WriteFile(stream, said, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := r.store.RecordStopped(ctx, x); err != nil {
				t.Fatal(err)
			}
		}
		return false, nil
	}
	m, h := Developer, "h1"
	r.d.Look = lookAs(&m, &h)
	r.round(t)
	r.round(t)
	if len(r.actor.wakes) != 0 {
		t.Errorf("woke %v", r.actor.wakes)
	}
	if w, _ := r.store.Wakes(ctx, x); !w.Stopped {
		t.Errorf("wakes = %+v", w)
	}
}
