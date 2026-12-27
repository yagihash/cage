package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/state"
)

// line adds tasks for the goal, each waiting on the one before.
func (r *rig) line(t *testing.T, goal string, n int) []string {
	t.Helper()
	var names []string
	for i := range n {
		var deps []string
		if i > 0 {
			deps = names[i-1:]
		}
		tk, err := r.store.AddFor(ctx, "t", "", state.Place{}, deps, state.Label{Goal: goal, Origin: state.FromOther})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tk.Name)
	}
	return names
}

// The first task of a goal's longest line is told of once it could start
// for LongQueue and did not, not while developers are paused, and not when
// nothing waits behind it.
func TestTheFirstOfTheLongestLineIsToldWhenItWaits(t *testing.T) {
	r := newRig(t, 1)
	busy := r.add(t, state.Running)
	r.busy[busy] = true
	for _, g := range []string{"G1", "G2"} {
		if err := r.store.AddGoal(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	r.line(t, "G2", 1)
	names := r.line(t, "G1", 3)
	now := time.Now()
	r.d.Now = func() time.Time { return now }
	queue := func(want int, when string) {
		t.Helper()
		r.round(t)
		var got []string
		for i, n := range r.notify.told {
			if n != busy {
				got = append(got, n+": "+r.notify.what[i])
			}
		}
		if len(got) != want || want > 0 && (!strings.HasPrefix(got[0], names[0]) || !strings.Contains(got[0], "2 tasks to the end of the goal G1 wait behind it")) {
			t.Fatalf("%s: told %v, want %d of %s", when, got, want, names[0])
		}
	}
	queue(0, "at first")
	paused := 0
	one := r.cfg.Developers
	r.cfg.Developers = &paused
	now = now.Add(LongQueue)
	queue(0, "paused")
	r.cfg.Developers = one
	now = now.Add(LongQueue - time.Minute)
	queue(0, "just before")
	now = now.Add(2 * time.Minute)
	queue(1, "after LongQueue")
	queue(1, "again")
}

// A task that waits on a cancelled one is told of once, after whoever
// cancelled it had the time to see to it.
func TestATaskThatWaitsOnACancelledOneIsTold(t *testing.T) {
	r := newRig(t, 0)
	names := r.line(t, "", 3)
	now := time.Now()
	r.d.Now = func() time.Time { return now }
	r.cancel(t, names[0])
	r.round(t)
	if len(r.notify.told) != 0 {
		t.Fatalf("told at once: %v", r.notify.what)
	}
	now = now.Add(LostGrace + time.Minute)
	r.round(t)
	r.round(t)
	if len(r.notify.told) != 1 || r.notify.told[0] != names[1] || !strings.Contains(r.notify.what[0], "--remove "+names[0]) {
		t.Errorf("told %v of %v", r.notify.what, r.notify.told)
	}
}
