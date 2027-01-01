package dispatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// promiseRig is a rig with the open goal G1. rounds lets the wait go by,
// runs two rounds, each of a dispatcher made anew, and checks how many
// notices there are in all; it returns the text of the last.
func promiseRig(t *testing.T) (r *rig, path string, rounds func(want int, when string) string) {
	t.Helper()
	r, path, clock, told := remindRig(t)
	*clock = time.Now() // the store's times are the real ones
	if err := r.store.AddGoal(ctx, "G1"); err != nil {
		t.Fatal(err)
	}
	return r, path, func(want int, when string) string {
		t.Helper()
		for range 2 {
			*clock = clock.Add(LostGrace + time.Minute)
			r.remake()
			r.round(t)
		}
		ns := told()
		if len(ns) != want {
			t.Fatalf("%s: %d notices, want %d: %v", when, len(ns), want, ns)
		}
		if want == 0 {
			return ""
		}
		last := ns[want-1]
		if last.Kind != notice.PromiseAdrift || last.Task != noTask {
			t.Errorf("%s: %+v", when, last)
		}
		return last.Text
	}
}

// remake is a restart: a dispatcher that remembers nothing.
func (r *rig) remake() {
	o := r.d
	r.d = &Dispatcher{Store: o.Store, Config: o.Config, Look: o.Look, Actor: o.Actor, Notify: o.Notify, Busy: o.Busy, Repo: o.Repo, Log: o.Log, Now: o.Now, DryRun: o.DryRun}
}

func (r *rig) promise(t *testing.T, text string, goals []string, tasks ...string) int64 {
	t.Helper()
	p, err := r.store.AddPromise(ctx, state.PromiseLater, text, "2026-12-01", goals)
	if err == nil && len(tasks) > 0 {
		_, err = r.store.LinkPromise(ctx, p.Number, tasks...)
	}
	if err != nil {
		t.Fatal(err)
	}
	return p.Number
}

func (r *rig) move(t *testing.T, n int64, goals ...string) {
	t.Helper()
	if _, err := r.store.MovePromise(ctx, n, goals); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) link(t *testing.T, n int64, tasks ...string) {
	t.Helper()
	if _, err := r.store.LinkPromise(ctx, n, tasks...); err != nil {
		t.Fatal(err)
	}
}

// ended is a task that ended so.
func (r *rig) ended(t *testing.T, s state.State) string {
	t.Helper()
	n := r.add(t, state.Running)
	var err error
	if s == state.Cancelled {
		_, err = r.store.ForceCancel(ctx, n)
	} else {
		err = r.store.End(ctx, n, s)
	}
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func has(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%q does not have %q", text, w)
		}
	}
}

// A promise that no goal takes is told once, and again when it was given a
// goal and lost it, also when the notices are gone.
func TestAPromiseWithNoGoalIsToldOnce(t *testing.T) {
	r, path, rounds := promiseRig(t)
	n := r.promise(t, "fix \x1b[2Jx\nafter the switch", nil)
	text := rounds(1, "no goal")
	has(t, text, fmt.Sprintf("promise %d (later, decided 2026-12-01", n), "fix ?[2Jx...", "no goal takes it",
		fmt.Sprintf("cage promise move %d ", n), fmt.Sprintf("cage promise close %d --reason TEXT --user TEXT", n))
	if strings.Contains(text, "its tasks") || strings.Contains(text, "promise link") || strings.ContainsAny(text, "\x1b\n") {
		t.Errorf("told %q", text)
	}
	r.move(t, n, "G1")
	rounds(1, "given a goal")
	r.move(t, n)
	rounds(2, "without one again")
	for _, p := range []string{path, path + ".1"} { // rotated twice
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	rounds(0, "the notices gone")
}

// A goal that is not made yet takes the promise; a closed promise is no one's.
func TestAPromiseThatIsCarriedOnIsNotTold(t *testing.T) {
	r, _, rounds := promiseRig(t)
	r.promise(t, "a goal to come", []string{"G9"})
	r.promise(t, "all merged", []string{"G1"}, r.ended(t, state.Merged), r.ended(t, state.Merged))
	r.promise(t, "one is left", []string{"G1"}, r.ended(t, state.Cancelled), r.add(t, state.Waiting))
	n := r.promise(t, "done", nil, r.ended(t, state.Cancelled))
	if _, err := r.store.ClosePromise(ctx, n, "done", "yes"); err != nil {
		t.Fatal(err)
	}
	rounds(0, "nothing adrift")
}

// The goals having all ended is as none: cage goal end refuses it, so it is
// checked alone.
func TestAPromiseOfEndedGoalsHasNoGoal(t *testing.T) {
	ended, open := state.PromiseGoal{Name: "G1", State: state.GoalEnded}, state.PromiseGoal{Name: "G2", State: state.GoalOpen}
	if !noGoalTakes(state.Promise{Goals: []state.PromiseGoal{ended}}) {
		t.Error("only an ended goal: want none that takes it")
	}
	if noGoalTakes(state.Promise{Goals: []state.PromiseGoal{ended, open}}) {
		t.Error("an open goal is left: it takes it")
	}
}

// A promise whose tasks all ended, not all merged, is told once, again for
// another lost task, and again when a task that did the work meanwhile ended.
func TestAPromiseWhoseTasksWereLostIsTold(t *testing.T) {
	r, _, rounds := promiseRig(t)
	a, b := r.ended(t, state.Cancelled), r.ended(t, state.Closed)
	n := r.promise(t, "x", []string{"G1"}, a, r.ended(t, state.Merged))
	has(t, rounds(1, "one cancelled"), a+" (cancelled)", "(1 merged)", fmt.Sprintf("cage promise link %d ", n), fmt.Sprintf("cage promise move %d ", n))
	r.link(t, n, b) // it was lost before any round saw it
	has(t, rounds(2, "another lost"), a+" (cancelled), "+b+" (closed)")
	if _, err := r.store.UnlinkPromise(ctx, n, b); err != nil {
		t.Fatal(err)
	}
	rounds(2, "one of them unlinked")
	c := r.add(t, state.Running)
	r.link(t, n, c)
	rounds(2, "a task does the work")
	if err := r.store.End(ctx, c, state.Merged); err != nil {
		t.Fatal(err)
	}
	has(t, rounds(3, "it merged, and nothing is left"), a+" (cancelled)", "(2 merged)")
	// Both causes are one notice.
	r.move(t, n)
	has(t, rounds(4, "the goal taken away too"), "no goal takes it; and all its tasks ended")
}

// Whoever takes a goal away or cancels a task has the time to give another.
func TestAPromiseIsToldAfterTheWait(t *testing.T) {
	r, _, clock, told := remindRig(t)
	*clock = time.Now()
	r.promise(t, "x", nil)
	r.round(t)
	*clock = clock.Add(LostGrace - time.Minute)
	r.round(t)
	if got := told(); len(got) != 0 {
		t.Fatalf("told before the wait: %v", got)
	}
	*clock = clock.Add(2 * time.Minute)
	r.round(t)
	if got := told(); len(got) != 1 {
		t.Errorf("told %v", got)
	}
}

// deafTo is a notifier that cannot write the notice of one promise.
type deafTo struct {
	Notifier
	promise int64
}

func (n deafTo) NotifyOnce(ctx context.Context, t state.Task, k notice.Kind, key, msg string) bool {
	return t.Title != fmt.Sprintf("promise %d", n.promise) && n.Notifier.NotifyOnce(ctx, t, k, key, msg)
}

// A notice that cannot be written is tried again, and the others are told.
func TestAPromiseThatCouldNotBeToldIsTriedAgain(t *testing.T) {
	r, _, rounds := promiseRig(t)
	n := r.promise(t, "first", nil)
	r.promise(t, "second", nil)
	works := r.d.Notify
	r.d.Notify = deafTo{works, n}
	has(t, rounds(1, "one cannot be written"), "second")
	r.d.Notify = works
	has(t, rounds(2, "it can"), "first")
}

func TestPromisesWaitForANoticesFileThatCanBeWritten(t *testing.T) {
	r, path, rounds := promiseRig(t)
	r.promise(t, "x", nil)
	dir := filepath.Dir(path)
	if err := os.WriteFile(dir, nil, 0o600); err != nil { // a file where the directory goes
		t.Fatal(err)
	}
	r.d.Now = func() time.Time { return time.Now().Add(2 * LostGrace) }
	r.round(t)
	if p, err := r.store.Promise(ctx, 1); err != nil || p.Told.NoGoal || !p.Told.At.IsZero() {
		t.Errorf("kept as told: %+v, %v", p.Told, err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	rounds(1, "it can be written")
}

// A notice whose record was not kept (cage stopped in between) is not
// written again.
func TestAPromiseToldAndNotRecordedIsNotToldAgain(t *testing.T) {
	r, _, rounds := promiseRig(t)
	n := r.promise(t, "x", nil)
	rounds(1, "no goal")
	if err := r.store.PromiseTold(ctx, n, state.PromiseTold{}); err != nil {
		t.Fatal(err)
	}
	rounds(1, "the record lost")
	if p, err := r.store.Promise(ctx, n); err != nil || !p.Told.NoGoal {
		t.Errorf("not recorded at last: %+v, %v", p.Told, err)
	}
}

// One whose record was not kept, and which was changed since (mended, and
// adrift again), is told.
func TestAPromiseChangedSinceAnUnrecordedNoticeIsTold(t *testing.T) {
	r, path, rounds := promiseRig(t)
	p, err := r.store.Promise(ctx, r.promise(t, "x", nil))
	if err != nil {
		t.Fatal(err)
	}
	p.ChangedAt = p.ChangedAt.Add(-time.Hour)
	if _, err := notice.WriteOnce(path, r.d.Now, notice.Notice{Task: noTask, Kind: notice.PromiseAdrift, Text: "before", Key: adriftKey(p, true, nil)}); err != nil {
		t.Fatal(err)
	}
	has(t, rounds(2, "changed since"), "no goal takes it")
}

func TestADryRunTellsNoPromise(t *testing.T) {
	r, _, rounds := promiseRig(t)
	n := r.promise(t, "x", nil)
	r.d.DryRun = true
	rounds(0, "a dry run")
	if p, err := r.store.Promise(ctx, n); err != nil || p.Told.NoGoal {
		t.Errorf("a dry run kept %+v, %v", p.Told, err)
	}
}
