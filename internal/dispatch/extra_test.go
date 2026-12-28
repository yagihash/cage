package dispatch

import (
	"slices"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/state"
)

func (r *rig) extra(t *testing.T, name string) {
	t.Helper()
	if err := r.store.GiveExtra(ctx, name, ""); err != nil {
		t.Fatal(err)
	}
}

// The task in the extra place starts though every developer is busy, and
// though the setting is 0; no other does.
func TestTheExtraTaskStartsBeyondTheSetting(t *testing.T) {
	for _, developers := range []int{0, 1} {
		r := newRig(t, developers)
		for range developers {
			r.busy[r.add(t, state.Running)] = true
		}
		r.add(t, state.Waiting)
		x := r.add(t, state.Waiting)
		r.extra(t, x)
		r.round(t)
		if !slices.Equal(r.actor.starts, []string{x}) {
			t.Errorf("developers %d: started %v, want %s alone", developers, r.actor.starts, x)
		}
	}
}

// The extra task takes none of the setting's places, neither when it starts
// nor while it runs or waits for CI.
func TestTheExtraTaskTakesNoPlace(t *testing.T) {
	r := newRig(t, 1)
	x, a := r.add(t, state.Waiting), r.add(t, state.Waiting)
	r.add(t, state.Waiting)
	r.extra(t, x)
	r.round(t)
	if !slices.Equal(r.actor.starts, []string{x, a}) {
		t.Fatalf("started %v, want %s and %s", r.actor.starts, x, a)
	}

	r = newRig(t, 1)
	x, a = r.add(t, state.Running), r.add(t, state.Waiting)
	r.add(t, state.Waiting)
	r.extra(t, x)
	r.busy[x] = true
	r.round(t)
	if !slices.Equal(r.actor.starts, []string{a}) {
		t.Errorf("beside a running extra task, started %v, want %s", r.actor.starts, a)
	}

	r = newRig(t, 1)
	x, a = r.add(t, state.PROpen), r.add(t, state.Waiting)
	r.add(t, state.Waiting)
	r.extra(t, x)
	m, h := CI, "h1"
	r.d.Look = lookAs(&m, &h)
	r.waitsForCI(t, x, h)
	r.round(t)
	if !slices.Equal(r.actor.starts, []string{a}) {
		t.Errorf("beside an extra task that waits for CI, started %v, want %s", r.actor.starts, a)
	}
}

// A started task in the extra place is woken though every developer is busy.
func TestTheExtraTaskIsWokenBeyondTheSetting(t *testing.T) {
	r := newRig(t, 1)
	r.busy[r.add(t, state.Running)] = true
	other, x := r.add(t, state.PROpen), r.add(t, state.PROpen)
	r.extra(t, x)
	m, h := Developer, "h1"
	r.d.Look = lookAs(&m, &h)
	r.round(t)
	if len(r.actor.wakes) != 1 || r.actor.wakes[0].Task.Name != x {
		t.Errorf("woke %v, want %s and not %s", r.actor.wakes, x, other)
	}
}

// One beyond the setting is the most: when the place moves to another task
// while the first one's developer still runs, the second waits.
func TestTheExtraPlaceWaitsWhileMoreRunThanTheSetting(t *testing.T) {
	r := newRig(t, 1)
	a, was, x := r.add(t, state.Running), r.add(t, state.Running), r.add(t, state.Waiting)
	r.busy[a], r.busy[was] = true, true
	r.extra(t, was)
	if err := r.store.TakeExtra(ctx, was); err != nil {
		t.Fatal(err)
	}
	r.extra(t, x)
	r.round(t)
	if len(r.actor.starts) != 0 {
		t.Fatalf("started %v beside two that run, with a setting of 1", r.actor.starts)
	}
	m, h := User, "h1"
	r.d.Look = lookAs(&m, &h)
	r.busy[was] = false
	r.round(t)
	if !slices.Equal(r.actor.starts, []string{x}) {
		t.Errorf("started %v once one ended, want %s", r.actor.starts, x)
	}
}

// The hold for the account's usage holds the extra place too.
func TestTheUsageHoldsTheExtraPlace(t *testing.T) {
	r := newRig(t, 1)
	x := r.add(t, state.Waiting)
	r.extra(t, x)
	r.d.PullsDir, r.d.Sessions = t.TempDir(), t.TempDir()
	stream(t, r.d.Sessions, "0.99", time.Now().Add(48*time.Hour))
	r.round(t)
	if len(r.actor.starts) != 0 {
		t.Errorf("started %v while the usage holds every agent", r.actor.starts)
	}
}
