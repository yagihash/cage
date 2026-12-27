package dispatch

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/state"
)

// KindReviewRetry is the timer of a review_stuck task: when it is due, the
// dispatcher retries the reviewer as cage task retry does. Its N is how many
// retries were made without the user.
const KindReviewRetry = "review_retry"

// ReviewRetryDelays is how long a review_stuck task waits before each of
// its automatic retries, and so how many there are. A constant, not a
// setting, as MaxWakes. The count starts again with a push or the user's
// retry; after the last, the task waits for the user as it did before.
var ReviewRetryDelays = []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour}

// kindReport is the repeating timer of the progress report, which cage no
// longer makes. A store that an older cage used may still have it.
const kindReport = "report"

// minTimerWait is the least Run waits for a timer: one that cannot be
// handled stays due, and is not tried in a loop.
const minTimerWait = 10 * time.Second

func (d *Dispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// fireTimers handles the timers that are due. A timer that came due while
// cage up was stopped is due once, however many times it would have
// fired, and fires once. A failure is returned and the timer stays due: the
// next round tries again.
func (d *Dispatcher) fireTimers(ctx context.Context) error {
	now := d.now()
	due, err := d.Store.DueTimers(ctx, now)
	if err != nil {
		return fmt.Errorf("timers: %w", err)
	}
	var errs []error
	d.timersLeft, d.timersAt = false, now
	for _, tm := range due {
		switch {
		case tm.IsReminder():
			err = d.fireReminder(ctx, tm)
		case tm.Kind == KindReviewRetry:
			err = d.fireReviewRetry(ctx, tm)
		case tm.Kind == kindReport:
			err = d.dropReport(ctx)
		case tm.Kind == KindWake:
			err = d.fireWake(ctx, tm)
		case tm.Kind == KindUsageProbe:
			err = d.fireUsageProbe(ctx, tm)
		default:
			// A timer of a newer cage (a kind this one does not know)
			// stays as it is.
			d.Log.Warn("a timer of a kind this cage does not know", "kind", tm.Kind, "task", tm.Task)
			d.timersLeft = true
			continue
		}
		if err != nil || d.DryRun {
			d.timersLeft = true
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("timer %s%s: %w", tm.Kind, map[bool]string{true: " of " + tm.Task}[tm.Task != ""], err))
		}
	}
	return errors.Join(errs...)
}

// dropReport removes the timer an older cage left for the progress report,
// so that it is not due, and logged, again at every round.
func (d *Dispatcher) dropReport(ctx context.Context) error {
	if d.DryRun {
		d.Log.Info("would remove the timer of the progress report, which cage no longer makes")
		return nil
	}
	return d.Store.DropTimers(ctx, "", kindReport)
}

// fireReviewRetry retries the reviewer of a review_stuck task.
func (d *Dispatcher) fireReviewRetry(ctx context.Context, tm state.Timer) error {
	t, err := d.Store.Get(ctx, tm.Task)
	if errors.Is(err, state.ErrNotFound) {
		return d.Store.DropTimers(ctx, tm.Task)
	}
	if err != nil {
		return err
	}
	if d.DryRun {
		d.Log.Info("would retry the reviewer", "task", t.Name, "attempt", tm.N+1)
		return nil
	}
	switch t.State {
	case state.ReviewStuck:
	case state.Merged, state.Closed, state.Cancelled:
		return d.Store.DropTimers(ctx, t.Name)
	default:
		// Not stuck any more (a push): nothing to retry, and the
		// retry is not counted. The stick that comes next sets it again.
		return d.Store.DisarmTimer(ctx, tm.ID)
	}
	heads, _, err := d.Store.RetryByTimer(ctx, t.Name)
	if errors.Is(err, state.ErrNotGivenUp) {
		return d.Store.DisarmTimer(ctx, tm.ID)
	}
	if err != nil {
		return err
	}
	d.Log.Info("retried the reviewer of a review_stuck task", "task", t.Name, "attempt", tm.N+1, "of", len(ReviewRetryDelays), "heads", heads)
	return d.Store.SpendTimer(ctx, tm.ID)
}

// armReviewRetry sets the retry timer of a task that is review_stuck now.
// With force, it is set again from the retries made so far; without, only
// when the task has none (a task that was stuck before timers). It reports
// the delay set, or 0 when the retries are used up.
func (d *Dispatcher) armReviewRetry(ctx context.Context, t state.Task, force bool) (n int, delay time.Duration, err error) {
	name := t.Name
	// The heads given up on: a push makes another, and the count starts
	// again, as a new give-up is a new case.
	var heads []string
	for _, n := range slices.Sorted(maps.Keys(t.ReadyHeads)) {
		heads = append(heads, t.ReadyHeads[n])
	}
	ref := strings.Join(heads, ",")
	tm, ok, err := d.Store.TimerOf(ctx, KindReviewRetry, name)
	if err != nil {
		return 0, 0, err
	}
	if ok && tm.Ref == ref {
		n = tm.N
	}
	if ok && !force {
		return tm.N, 0, nil
	}
	if n >= len(ReviewRetryDelays) {
		// Kept, so that the count is: a push (another Ref) resets it.
		_, err = d.Store.SetTimer(ctx, state.Timer{Kind: KindReviewRetry, Task: name, Ref: ref})
		return n, 0, err
	}
	delay = ReviewRetryDelays[n]
	_, err = d.Store.SetTimer(ctx, state.Timer{Kind: KindReviewRetry, Task: name, Due: d.now().Add(delay), Ref: ref})
	return n, delay, err
}

// waitFor is how long Run waits before the next round: the interval, or
// less when a timer comes due sooner.
func (d *Dispatcher) waitFor(ctx context.Context, interval time.Duration) time.Duration {
	now := d.now()
	// A timer that stayed due (a dry run, a failure, a wake that waits
	// for its round) is tried at the next round, not in a loop; a timer
	// that came due after the timers were read (during the round, too)
	// still shortens the wait.
	var after time.Time
	if d.timersLeft {
		after = d.timersAt
	}
	due, ok, err := d.Store.NextDue(ctx, after)
	if err != nil || !ok {
		return interval
	}
	return min(interval, max(due.Sub(now), minTimerWait))
}
