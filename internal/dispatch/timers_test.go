package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

// stuckRig is a rig with a clock the test moves, and a task cage review
// gave up on: the look says Stuck while *m is, and the task has a ready head.
func stuckRig(t *testing.T) (r *rig, name string, m *Mover, clock *time.Time) {
	t.Helper()
	r = newRig(t, 2)
	name = r.add(t, state.PROpen)
	tk, _ := r.store.Get(ctx, name)
	if err := r.store.SetReadyHeads(ctx, name, []state.Pull{{Number: 7, Branch: agent.StackBranch(name, 1), Head: "h1"}}, tk.Starts); err != nil {
		t.Fatal(err)
	}
	mv := Stuck
	m = &mv
	r.d.Look = func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{Pulls: []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "h1"}}}, Branches: map[string]string{"b": "h1"}}, *m, "cage review gave up on the head", nil
	}
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	clock = &now
	r.d.Now = func() time.Time { return *clock }
	return r, name, m, clock
}

// A task that becomes review_stuck gets a timer for the first retry; when
// it is due the task is retried as cage task retry does, and each time it is
// stuck again the wait is longer, until the retries are used up.
func TestAReviewStuckTaskIsRetriedWithLongerWaits(t *testing.T) {
	r, n, _, clock := stuckRig(t)
	for i, delay := range ReviewRetryDelays {
		r.round(t)
		if r.state(t, n) != state.ReviewStuck {
			t.Fatalf("retry %d: %s, want review_stuck", i, r.state(t, n))
		}
		tm, ok, _ := r.store.TimerOf(ctx, KindReviewRetry, n)
		if !ok || tm.N != i || !tm.Due.Equal(clock.Add(delay)) {
			t.Fatalf("retry %d: timer %+v %v, want due in %s", i, tm, ok, delay)
		}
		*clock = clock.Add(delay - time.Second)
		r.round(t)
		if r.state(t, n) != state.ReviewStuck {
			t.Fatalf("retry %d: retried before its time", i)
		}
		*clock = clock.Add(time.Second)
		// The retry moves the task to pr_open; the next round finds it
		// given up on again (the look says so), and it is stuck again.
		r.round(t)
		if got := r.state(t, n); got != state.ReviewStuck && i < len(ReviewRetryDelays)-1 {
			t.Fatalf("retry %d: %s", i, got)
		}
	}
	// The retries are used up: stuck, with no timer, and the user is told.
	if tm, _, _ := r.store.TimerOf(ctx, KindReviewRetry, n); tm.N != len(ReviewRetryDelays) || !tm.Due.IsZero() {
		t.Errorf("timer after the last retry: %+v", tm)
	}
	if got := r.notify.what[len(r.notify.what)-1]; !strings.Contains(got, "does not any more") {
		t.Errorf("told: %q", got)
	}
	*clock = clock.Add(1000 * time.Hour)
	r.round(t)
	if r.state(t, n) != state.ReviewStuck {
		t.Errorf("retried past the limit: %s", r.state(t, n))
	}
}

// A new push (the give-up is gone and the head moved) drops the timer, so
// that the retries start again, and the user's retry does too.
func TestAPushOrARetryEndsTheRetryTimer(t *testing.T) {
	r, n, m, clock := stuckRig(t)
	r.round(t)
	if _, ok, _ := r.store.TimerOf(ctx, KindReviewRetry, n); !ok {
		t.Fatal("no timer")
	}
	*m = Reviewer // the head moved: the turn is no longer a give-up
	r.round(t)
	if got := r.state(t, n); got != state.PROpen {
		t.Fatalf("state %s", got)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindReviewRetry, n); ok {
		t.Error("the timer stayed after a push")
	}
	*m = Stuck
	r.round(t)
	if _, _, err := r.store.Retry(ctx, n); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.store.TimerOf(ctx, KindReviewRetry, n); ok {
		t.Error("the timer stayed after the user's retry")
	}
	*clock = clock.Add(100 * time.Hour)
	*m = Reviewer
	r.round(t)
	if got := r.state(t, n); got != state.PROpen {
		t.Errorf("state %s", got)
	}
}

// A task stuck from before timers has its first one at the next round, and a
// timer that is due while cage up was stopped fires once.
func TestATimerThatCameDueWhileStoppedFiresOnce(t *testing.T) {
	r, n, _, clock := stuckRig(t)
	if err := r.store.StuckOnReview(ctx, n); err != nil {
		t.Fatal(err)
	}
	r.round(t)
	if tm, ok, _ := r.store.TimerOf(ctx, KindReviewRetry, n); !ok || tm.N != 0 {
		t.Fatalf("timer %+v %v", tm, ok)
	}
	*clock = clock.Add(1000 * time.Hour)
	if err := r.d.fireTimers(ctx); err != nil {
		t.Fatal(err)
	}
	if r.state(t, n) != state.PROpen {
		t.Fatalf("not retried: %s", r.state(t, n))
	}
	if tm, _, _ := r.store.TimerOf(ctx, KindReviewRetry, n); tm.N != 1 || !tm.Due.IsZero() {
		t.Errorf("timer %+v", tm)
	}
}

// A dry run changes nothing, and a timer for a task that is no longer stuck
// is not a retry.
func TestADueTimerOfATaskThatIsNotStuckDoesNothing(t *testing.T) {
	r, n, m, clock := stuckRig(t)
	r.round(t)
	*clock = clock.Add(time.Hour)
	r.d.DryRun = true
	if err := r.d.fireTimers(ctx); err != nil {
		t.Fatal(err)
	}
	if r.state(t, n) != state.ReviewStuck {
		t.Fatal("a dry run retried")
	}
	r.d.DryRun = false
	_ = m
	if err := r.store.PROpened(ctx, n); err != nil {
		t.Fatal(err)
	}
	if err := r.d.fireTimers(ctx); err != nil {
		t.Fatal(err)
	}
	if tm, _, _ := r.store.TimerOf(ctx, KindReviewRetry, n); tm.N != 0 || !tm.Due.IsZero() {
		t.Errorf("timer %+v", tm)
	}
}

// Run waits only until the next timer when it is sooner than the interval.
func TestRunWaitsForTheNextTimer(t *testing.T) {
	r, n, _, clock := stuckRig(t)
	r.round(t)
	if got := r.d.waitFor(context.Background(), time.Hour*10); got != ReviewRetryDelays[0] {
		t.Errorf("wait %s", got)
	}
	if got := r.d.waitFor(context.Background(), time.Minute); got != time.Minute {
		t.Errorf("wait %s", got)
	}
	*clock = clock.Add(time.Hour)
	if got := r.d.waitFor(context.Background(), time.Hour); got != minTimerWait {
		t.Errorf("wait %s for a timer that is due", got)
	}
	_ = n
}

// A timer that stayed due (here: a wake that waits for its round) does not
// make the wait a loop, nor hide a timer that comes due later.
func TestRunWaitsPastATimerThatStayedDue(t *testing.T) {
	r, _, _, clock := stuckRig(t)
	r.round(t)
	*clock = clock.Add(ReviewRetryDelays[0])
	r.d.timersLeft, r.d.timersAt = true, *clock // the retry timer is due and stays so
	if got := r.d.waitFor(context.Background(), time.Hour); got != time.Hour {
		t.Errorf("wait %s with only a timer that stayed due", got)
	}
	if _, err := r.store.SetTimer(ctx, state.Timer{Kind: "later", Due: clock.Add(5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got := r.d.waitFor(context.Background(), time.Hour); got != 5*time.Minute {
		t.Errorf("wait %s, want the later timer's 5m", got)
	}
	// One that came due while the round ran (after the timers were read)
	// is not hidden: the wait is the shortest.
	*clock = clock.Add(10 * time.Minute)
	if got := r.d.waitFor(context.Background(), time.Hour); got != minTimerWait {
		t.Errorf("wait %s for a timer that came due during the round", got)
	}
}

// A push after an automatic retry is a new give-up: the count starts again,
// and a task that ended has no timers.
func TestANewHeadStartsTheRetriesAgain(t *testing.T) {
	r, n, _, clock := stuckRig(t)
	r.round(t)
	*clock = clock.Add(ReviewRetryDelays[0])
	r.round(t) // retried, and given up on again
	if tm, _, _ := r.store.TimerOf(ctx, KindReviewRetry, n); tm.N != 1 {
		t.Fatalf("timer %+v", tm)
	}
	if err := r.store.PROpened(ctx, n); err != nil {
		t.Fatal(err)
	}
	tk, _ := r.store.Get(ctx, n)
	if err := r.store.SetReadyHeads(ctx, n, []state.Pull{{Number: 7, Branch: agent.StackBranch(n, 1), Head: "h2"}}, tk.Starts); err != nil {
		t.Fatal(err)
	}
	r.round(t) // stuck on the new head
	tm, _, _ := r.store.TimerOf(ctx, KindReviewRetry, n)
	if tm.N != 0 || !tm.Due.Equal(clock.Add(ReviewRetryDelays[0])) {
		t.Errorf("timer after a new head %+v", tm)
	}
}

// A store that an older cage used may still have the timer of its progress
// report. It is removed when it comes due, once, and is no error; a dry run
// leaves it.
func TestAnOldReportTimerIsRemoved(t *testing.T) {
	r := newRig(t, 2)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r.d.Now = func() time.Time { return now }
	if _, err := r.store.SetTimer(ctx, state.Timer{Kind: "report", Due: now.Add(time.Hour), Every: 6 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	r.round(t)
	if _, ok, _ := r.store.TimerOf(ctx, "report", ""); !ok {
		t.Error("removed before it was due")
	}
	now = now.Add(time.Hour)
	r.d.DryRun = true
	r.round(t)
	r.d.DryRun = false
	if _, ok, _ := r.store.TimerOf(ctx, "report", ""); !ok {
		t.Error("a dry run removed it")
	}
	r.round(t)
	if tm, ok, err := r.store.TimerOf(ctx, "report", ""); ok || err != nil {
		t.Errorf("timer %+v %v, %v: want it gone", tm, ok, err)
	}
	if r.d.timersLeft || strings.Contains(r.logs.String(), "level=WARN") || strings.Contains(r.logs.String(), "level=ERROR") {
		t.Errorf("left %v, logs:\n%s", r.d.timersLeft, r.logs)
	}
	if wait := r.d.waitFor(ctx, time.Minute); wait != time.Minute {
		t.Errorf("the next round is in %s, want the interval", wait)
	}
}
