package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// checkPromises tells the operator of the open promises that nothing carries
// on: those no goal takes, and those whose tasks all ended, not all of them
// merged. What was told is kept in the store, so that each is told once, and
// again only when it was mended and came back, or when another task was lost.
// A failure leaves the promise for the next round, and the others go on.
func (d *Dispatcher) checkPromises(ctx context.Context) error {
	if d.DryRun {
		return nil
	}
	ps, err := d.Store.Promises(ctx, false)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range ps {
		if err := d.checkPromise(ctx, p); err != nil {
			errs = append(errs, fmt.Errorf("promise %d: %w", p.Number, err))
		}
	}
	return errors.Join(errs...)
}

func (d *Dispatcher) checkPromise(ctx context.Context, p state.Promise) error {
	noGoal, lost := noGoalTakes(p), lostTasks(p)
	var names []string
	// told is what was told before and still holds.
	told := state.PromiseTold{NoGoal: noGoal && p.Told.NoGoal, At: p.Told.At}
	for _, t := range lost {
		names = append(names, t.Name)
		if slices.Contains(p.Told.Tasks, t.Name) {
			told.Tasks = append(told.Tasks, t.Name)
		}
	}
	isNew := noGoal != told.NoGoal || len(names) != len(told.Tasks)
	// Whoever takes the goals away or cancels a task often gives others
	// next. The wait is from times in the store: a restart does not start it
	// anew.
	if isNew && d.now().Sub(lastChange(p)) >= LostGrace {
		if d.Notify.NotifyOnce(ctx, state.Task{Name: noTask, Title: fmt.Sprintf("promise %d", p.Number)}, notice.PromiseAdrift, adriftKey(p, noGoal, names), adriftText(p, noGoal, lost)) {
			told = state.PromiseTold{NoGoal: noGoal, Tasks: names, At: d.now()}
		}
	}
	if told.NoGoal == p.Told.NoGoal && slices.Equal(told.Tasks, p.Told.Tasks) && told.At.Equal(p.Told.At) {
		return nil
	}
	return d.Store.PromiseTold(ctx, p.Number, told)
}

// adriftKey is the key of the promise's notice. It is of what was told
// before, so that a notice whose record could not be kept is not written
// again; and of when the promise was last changed, so that one mended before
// the record was kept is told when it comes back. It has when the promise was
// made too: the notices outlive a store that is made anew.
func adriftKey(p state.Promise, noGoal bool, lost []string) string {
	return fmt.Sprintf("%s %d@%d changed %d no goal %t, lost %s after %d", notice.PromiseAdrift, p.Number, p.CreatedAt.Unix(), p.ChangedAt.Unix(), noGoal, strings.Join(lost, " "), p.Told.At.Unix())
}

// noGoalTakes reports whether the promise goes to no goal, or only to goals
// that ended. One that is not made yet counts as a goal: its turn comes.
func noGoalTakes(p state.Promise) bool {
	return !slices.ContainsFunc(p.Goals, func(g state.PromiseGoal) bool { return g.State != state.GoalEnded })
}

// lostTasks are the promise's tasks that ended without a merge; none while
// another of its tasks has not ended, as that one may do the work.
func lostTasks(p state.Promise) []state.PromiseTask {
	var lost []state.PromiseTask
	for _, t := range p.Tasks {
		if !t.State.Ended() {
			return nil
		}
		if t.State != state.Merged {
			lost = append(lost, t)
		}
	}
	return lost
}

// lastChange is when the promise was last changed by hand, or a task of it
// last was.
func lastChange(p state.Promise) time.Time {
	at := p.ChangedAt
	for _, t := range p.Tasks {
		if t.UpdatedAt.After(at) {
			at = t.UpdatedAt
		}
	}
	return at
}

// adriftText is the notice of the promise: one for both causes, as what to
// do is chosen once.
func adriftText(p state.Promise, noGoal bool, lost []state.PromiseTask) string {
	n := p.Number
	// A linked task gives the promise no goal, so link is said only for the
	// lost tasks.
	var why, do []string
	if noGoal {
		why = append(why, "no goal takes it")
		do = append(do, fmt.Sprintf("give it the goals that take it (cage promise move %d GOAL...)", n))
	}
	if len(lost) > 0 {
		names := make([]string, len(lost))
		for i, t := range lost {
			names[i] = fmt.Sprintf("%s (%s)", t.Name, t.State)
		}
		what := "all its tasks ended, and these did not merge: " + strings.Join(names, ", ")
		if merged := len(p.Tasks) - len(lost); merged > 0 {
			what += fmt.Sprintf(" (%d merged)", merged)
		}
		why = append(why, what)
		link := fmt.Sprintf("link the task that does the work now (cage promise link %d TASK)", n)
		if !noGoal {
			link += fmt.Sprintf(" or move it to a later goal (cage promise move %d GOAL...)", n)
		}
		do = append(do, link)
	}
	return fmt.Sprintf("promise %d (%s, decided %s: %q) is carried on by nothing: %s. Read it (cage promise show %d), then %s, or close it, which needs the user's word (cage promise close %d --reason TEXT --user TEXT). If it is right as it is, leave it: this is not told again",
		n, p.Kind, p.DecidedOn, p.Head(), strings.Join(why, "; and "), n, strings.Join(do, " and "), n)
}
