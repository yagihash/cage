package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

func TestWaitDueKeepsTheTimeWithinTheBounds(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		o       Outcome
		want    time.Time
		wantErr bool
	}{
		"minutes":        {Outcome{WaitMinutes: 90}, now.Add(90 * time.Minute), false},
		"a time":         {Outcome{WakeAt: "2026-12-01T12:00:00Z"}, now.Add(3 * time.Hour), false},
		"a time, zoned":  {Outcome{WakeAt: "2026-12-01T21:00:00+09:00"}, now.Add(3 * time.Hour), false},
		"too soon":       {Outcome{WaitMinutes: 1}, now.Add(MinWait), false},
		"a past time":    {Outcome{WakeAt: "2026-11-01T00:00:00Z"}, now.Add(MinWait), false},
		"too far":        {Outcome{WaitMinutes: 60 * 24 * 30}, now.Add(MaxWait), false},
		"both":           {Outcome{WaitMinutes: 5, WakeAt: "2026-12-01T12:00:00Z"}, time.Time{}, true},
		"none":           {Outcome{}, time.Time{}, true},
		"negative":       {Outcome{WaitMinutes: -3}, time.Time{}, true},
		"not a time":     {Outcome{WakeAt: "tomorrow"}, time.Time{}, true},
		"no zone in RFC": {Outcome{WakeAt: "2026-12-01T12:00:00"}, time.Time{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := waitDue(now, c.o)
			if (err != nil) != c.wantErr || !got.Equal(c.want) {
				t.Errorf("waitDue = %v, %v; want %v (error %v)", got, err, c.want, c.wantErr)
			}
		})
	}
}

// A developer that ends to wait keeps a wake timer with its reason, whatever
// the pull requests are; a time it cannot use keeps none.
func TestEndedWaitKeepsAWakeTimer(t *testing.T) {
	r := endedRig(t, `[{"number":7,"draft":true,"head":{"sha":"h1"}}]`)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r.d.Now = func() time.Time { return now }
	n := r.add(t, state.PROpen)
	before := r.state(t, n)
	if err := r.d.Ended(ctx, n, Outcome{Status: StatusWait, WaitReason: "x"}); err != nil {
		t.Fatal(err)
	}
	if tm, ok, _ := r.store.TimerOf(ctx, KindWake, n); !ok || !tm.Due.Equal(now.Add(MinWait)) || !strings.Contains(WaitReason(tm), "could not use the time") {
		t.Fatalf("a wait that cannot be used: %+v %v", tm, ok)
	}
	if err := r.d.Ended(ctx, n, Outcome{Status: StatusWait, WaitMinutes: 120, WaitReason: "release of o/dep"}); err != nil {
		t.Fatal(err)
	}
	tm, ok, _ := r.store.TimerOf(ctx, KindWake, n)
	if !ok || !tm.Due.Equal(now.Add(2*time.Hour)) || WaitReason(tm) != "release of o/dep" {
		t.Fatalf("timer %+v %v", tm, ok)
	}
	if got, _ := r.store.Get(ctx, n); got.State != before || len(got.CIHeads) != 0 || len(got.ReadyHeads) != 0 {
		t.Errorf("the task changed: %+v", got)
	}
}

// waitRig is a rig of one developer, with a task that waits until an hour
// from the clock for "the release", on a draft pull request whose heads are
// *head. The turn the look says is the developer's.
func waitRig(t *testing.T) (r *rig, name string, head *string, clock *time.Time) {
	t.Helper()
	r = newRig(t, 1)
	name = r.add(t, state.PROpen)
	h := "h1"
	head = &h
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	clock = &now
	r.d.Now = func() time.Time { return *clock }
	r.d.Reviewer, r.d.User = "rev[bot]", "usr"
	r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{
			Pulls:    []Snapshot{{Pull: github.OpenPull{Number: 7, Head: *head, Draft: true}}},
			Branches: map[string]string{agent.StackBranch(tk.Name, 1): *head},
		}, Developer, "the pull request is a draft", nil
	}
	if _, err := r.store.SetTimer(ctx, state.Timer{Kind: KindWake, Task: name, Due: now.Add(time.Hour), Ref: waitRef{Heads: h, Reason: "the release"}.String()}); err != nil {
		t.Fatal(err)
	}
	return r, name, head, clock
}

// Until its time the developer is not woken, though its pull request is a
// draft; the wait holds no place, so another task starts; at its time it is
// woken once, with the reason, and the timer is gone.
func TestAWaitingDeveloperIsWokenAtItsTimeAndHoldsNoPlace(t *testing.T) {
	r, n, _, clock := waitRig(t)
	other, err := r.store.Add(ctx, "next", "")
	if err != nil {
		t.Fatal(err)
	}
	r.round(t)
	if len(r.actor.wakes) != 0 {
		t.Fatalf("woken while it waits: %v", r.actor.wakes)
	}
	if len(r.actor.starts) != 1 || r.actor.starts[0] != other.Name {
		t.Fatalf("starts %v: the wait held the only place", r.actor.starts)
	}
	*clock = clock.Add(time.Hour)
	r.cfg.Developers = new(int)
	*r.cfg.Developers = 2
	r.round(t)
	if len(r.actor.wakes) != 1 || r.actor.wakes[0].Task.Name != n {
		t.Fatalf("wakes %v", r.actor.wakes)
	}
	if msg := r.actor.wakes[0].Message; !strings.Contains(msg, "the wait you asked for is over") || !strings.Contains(msg, "the release") {
		t.Errorf("message %q", msg)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindWake, n); ok {
		t.Error("the timer stayed after the wake")
	}
}

// A due wait needs a free place to wake: with none it stays due, and is
// woken when one is free.
func TestADueWaitWaitsForAFreePlace(t *testing.T) {
	r, n, _, clock := waitRig(t)
	other, _ := r.store.Add(ctx, "next", "")
	r.busy[other.Name] = true
	if err := r.store.Start(ctx, other.Name); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(time.Hour)
	r.round(t)
	if len(r.actor.wakes) != 0 {
		t.Fatalf("woken with no place: %v", r.actor.wakes)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindWake, n); !ok {
		t.Fatal("the timer went with no wake")
	}
	r.busy[other.Name] = false
	r.round(t)
	if len(r.actor.wakes) != 1 {
		t.Errorf("wakes %v", r.actor.wakes)
	}
}

// A push while it waits cancels the wait: the developer is woken now, and
// told that the wait is cancelled.
func TestAPushCancelsTheWait(t *testing.T) {
	r, n, head, _ := waitRig(t)
	*head = "h2"
	r.round(t)
	if len(r.actor.wakes) != 1 {
		t.Fatalf("wakes %v", r.actor.wakes)
	}
	if msg := r.actor.wakes[0].Message; !strings.Contains(msg, "that wait is cancelled") || !strings.Contains(msg, "the release") {
		t.Errorf("message %q", msg)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindWake, n); ok {
		t.Error("the timer stayed after the wake")
	}
}

// The user's request for changes on the head cancels the wait too.
func TestAnAskOfTheUserCancelsTheWait(t *testing.T) {
	r, n, _, _ := waitRig(t)
	asked := false
	r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		var talk []gate.Talk
		if asked {
			talk = []gate.Talk{{Login: "usr", State: "CHANGES_REQUESTED", CommitID: "h1"}}
		}
		return TaskSnapshot{
			Pulls:    []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "h1"}, Talk: talk}},
			Branches: map[string]string{agent.StackBranch(tk.Name, 1): "h1"},
		}, Developer, "the user requested changes on the head", nil
	}
	r.round(t)
	if len(r.actor.wakes) != 0 {
		t.Fatalf("woken before the ask: %v", r.actor.wakes)
	}
	asked = true
	r.round(t)
	if len(r.actor.wakes) != 1 || !strings.Contains(r.actor.wakes[0].Message, "requested changes on the head") {
		t.Fatalf("wakes %v", r.actor.wakes)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindWake, n); ok {
		t.Error("the timer stayed")
	}
}

// A request for changes that stood when the wait began does not cancel it.
func TestAnAskThatStoodBeforeTheWaitDoesNotCancelIt(t *testing.T) {
	r, n, _, _ := waitRig(t)
	r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{
			Pulls:    []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "h1"}, Talk: []gate.Talk{{Login: "usr", State: "CHANGES_REQUESTED", CommitID: "h1"}}}},
			Branches: map[string]string{agent.StackBranch(tk.Name, 1): "h1"},
		}, Developer, "the user requested changes on the head", nil
	}
	r.round(t)
	r.round(t)
	if len(r.actor.wakes) != 0 {
		t.Fatalf("woken: %v", r.actor.wakes)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindWake, n); !ok {
		t.Error("the timer went")
	}
}

// A developer may wait again and again on the same heads: the wakes at its
// time are not counted against MaxWakes.
func TestWaitingAgainOnTheSameHeadsIsNotStopped(t *testing.T) {
	r, n, _, clock := waitRig(t)
	for i := 0; i < MaxWakes+3; i++ {
		*clock = clock.Add(2 * time.Hour)
		r.round(t)
		if _, err := r.store.SetTimer(ctx, state.Timer{Kind: KindWake, Task: n, Due: clock.Add(time.Hour), Ref: waitRef{Heads: "h1", Reason: "again"}.String()}); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.actor.wakes) != MaxWakes+3 || r.state(t, n) == state.DesignQuestion {
		t.Errorf("%d wakes, state %s", len(r.actor.wakes), r.state(t, n))
	}
}

// A wake that fails puts the wait back, so that the next round tries again.
func TestAFailedWakeKeepsTheWait(t *testing.T) {
	r, n, _, clock := waitRig(t)
	*clock = clock.Add(time.Hour)
	r.actor.err = errors.New("boom")
	if err := r.d.Round(ctx); err == nil {
		t.Fatal("no error")
	}
	tm, ok, _ := r.store.TimerOf(ctx, KindWake, n)
	if !ok || WaitReason(tm) != "the release" || tm.Due.IsZero() {
		t.Errorf("timer %+v %v", tm, ok)
	}
}

// A wait ends with the task: a design question (the user's now), and a
// pull request that merged.
func TestTheWaitEndsWithTheTask(t *testing.T) {
	r, n, _, _ := waitRig(t)
	if err := r.store.AskDesign(ctx, n, "q"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindWake, n); ok {
		t.Error("the timer stayed after a design question")
	}
	r, n, _, clock := waitRig(t)
	if err := r.store.End(ctx, n, state.Merged); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(2 * time.Hour)
	if err := r.d.fireTimers(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindWake, n); ok {
		t.Error("the timer stayed after the task ended")
	}
}

// A request for changes that comes while the developer waits wakes it, also
// on the head it was last woken on: it ended there to wait, not without a
// push, and the request is news.
func TestARequestForChangesDuringAWaitWakesOnTheHeadOfTheLastWake(t *testing.T) {
	r, n, _, _ := waitRig(t)
	if err := r.store.RecordWake(ctx, n, "h1", true); err != nil {
		t.Fatal(err)
	}
	var talk []gate.Talk
	r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{
			Pulls:    []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "h1"}, Talk: talk}},
			Branches: map[string]string{agent.StackBranch(tk.Name, 1): "h1"},
		}, Developer, "the user requested changes on the head", nil
	}
	r.round(t)
	if len(r.actor.wakes) != 0 {
		t.Fatalf("woken before the request: %v", r.actor.wakes)
	}
	talk = []gate.Talk{{Login: "usr", State: "CHANGES_REQUESTED", CommitID: "h1", ReviewID: 1}}
	r.round(t)
	if len(r.actor.wakes) != 1 || r.state(t, n) == state.DesignQuestion {
		t.Fatalf("%d wakes, state %s; want one wake", len(r.actor.wakes), r.state(t, n))
	}
	// The developer ends again without a push, and the request stands:
	// waking it once more would not mend the task.
	r.round(t)
	if len(r.actor.wakes) != 1 || r.state(t, n) != state.DesignQuestion {
		t.Errorf("after it ended on the same head and request: %d wakes, state %s", len(r.actor.wakes), r.state(t, n))
	}
}

// With no wait: the developer ended as ready on the head it was woken on,
// and the reviewer requested changes on it before a round saw the
// reviewer's turn. The request is a new event on the same head.
func TestARequestForChangesOnTheHeadOfTheLastWakeWakes(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.PROpen)
	r.d.Reviewer, r.d.User = "rev[bot]", "usr"
	if err := r.store.RecordWake(ctx, n, "h1", true); err != nil {
		t.Fatal(err)
	}
	r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{
			Pulls: []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "h1"},
				Talk: []gate.Talk{{Login: "rev[bot]", State: "CHANGES_REQUESTED", CommitID: "h1", ReviewID: 5}}}},
			Branches: map[string]string{agent.StackBranch(tk.Name, 1): "h1"},
		}, Developer, "the reviewer requested changes on the head", nil
	}
	r.round(t)
	if len(r.actor.wakes) != 1 {
		t.Fatalf("%d wakes, state %s; want one wake", len(r.actor.wakes), r.state(t, n))
	}
	r.round(t)
	if len(r.actor.wakes) != 1 || r.state(t, n) != state.DesignQuestion {
		t.Errorf("after it ended on the same head and request: %d wakes, state %s", len(r.actor.wakes), r.state(t, n))
	}
}

// A wait that follows a request for changes is not cancelled by it, but is
// by each later one on the same head: the reviewer's after the user's, and
// the user's second.
func TestALaterRequestForChangesOnTheSameHeadCancelsTheWait(t *testing.T) {
	r, n, _, clock := waitRig(t)
	talk := []gate.Talk{{Login: "usr", State: "CHANGES_REQUESTED", CommitID: "h1", ReviewID: 1}}
	r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{
			Pulls:    []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "h1"}, Talk: talk}},
			Branches: map[string]string{agent.StackBranch(tk.Name, 1): "h1"},
		}, Developer, "the user requested changes on the head", nil
	}
	r.round(t)
	if len(r.actor.wakes) != 0 {
		t.Fatalf("woken for the request the wait followed: %v", r.actor.wakes)
	}
	wait := func() {
		t.Helper()
		if _, err := r.store.SetTimer(ctx, state.Timer{Kind: KindWake, Task: n, Due: clock.Add(time.Hour), Ref: waitRef{Heads: "h1", Reason: "the release"}.String()}); err != nil {
			t.Fatal(err)
		}
		r.round(t) // the round that notes what stands
	}
	talk = append(talk, gate.Talk{Login: "rev[bot]", State: "CHANGES_REQUESTED", CommitID: "h1", ReviewID: 2})
	r.round(t)
	if len(r.actor.wakes) != 1 {
		t.Fatalf("the reviewer's request after the user's: %d wakes", len(r.actor.wakes))
	}
	wait()
	if len(r.actor.wakes) != 1 {
		t.Fatalf("woken for the requests the second wait followed: %v", r.actor.wakes)
	}
	talk = append(talk, gate.Talk{Login: "usr", State: "CHANGES_REQUESTED", CommitID: "h1", ReviewID: 3})
	r.round(t)
	if len(r.actor.wakes) != 2 {
		t.Errorf("the user's second request: %d wakes, state %s", len(r.actor.wakes), r.state(t, n))
	}
}

// The reason for a wait is the developer's text, shown to the user and
// given back to the developer: cage keeps one line of it, with no control
// character, and no more than MaxWaitReason.
func TestTheReasonForAWaitIsKeptAsOneShortLine(t *testing.T) {
	r := endedRig(t, `[{"number":7,"draft":true,"head":{"sha":"h1"}}]`)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r.d.Now = func() time.Time { return now }
	n := r.add(t, state.PROpen)
	reason := "a release\n\x1b[2K\rstate:      merged\n" + strings.Repeat("あ", 1000)
	if err := r.d.Ended(ctx, n, Outcome{Status: StatusWait, WaitMinutes: 5, WaitReason: reason}); err != nil {
		t.Fatal(err)
	}
	tm, ok, err := r.store.TimerOf(ctx, KindWake, n)
	if err != nil || !ok {
		t.Fatalf("timer %v, %v", ok, err)
	}
	got := WaitReason(tm)
	if !strings.HasPrefix(got, "a release [2K state: merged あ") || strings.ContainsAny(got, "\n\r\x1b") || len(got) > MaxWaitReason+len("…") || !utf8.ValidString(got) {
		t.Errorf("kept %d bytes: %q", len(got), got)
	}
}
