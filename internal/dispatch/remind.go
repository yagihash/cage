package dispatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// noTask stands for the task in the notice of a reminder that is about none.
const noTask = "-"

// fireReminder tells the operator of a reminder whose time has come.
func (d *Dispatcher) fireReminder(ctx context.Context, tm state.Timer) error {
	r, err := tm.Reminder()
	if err != nil {
		return err
	}
	// The time is told: it may have passed while cage up was stopped.
	return d.remind(ctx, r, noTask, fmt.Sprintf("%s (set for %s)", r.Text, r.At.Local().Format(time.RFC3339)))
}

// remindEnded tells the operator of the reminders whose task has ended,
// however it did: they have no time, so each round looks. A failure leaves
// the reminder for the next round, and the others go on.
func (d *Dispatcher) remindEnded(ctx context.Context) error {
	rs, err := d.Store.Reminders(ctx)
	if err != nil {
		return fmt.Errorf("reminders: %w", err)
	}
	var errs []error
	for _, r := range rs {
		if r.Task == "" {
			continue
		}
		t, err := d.Store.Get(ctx, r.Task)
		if err == nil && t.State.Ended() {
			err = d.remind(ctx, r, t.Name, fmt.Sprintf("the task ended as %s: %s", t.State, r.Text))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("reminder %d: %w", r.Number, err))
		}
	}
	return errors.Join(errs...)
}

// remind writes the notice of the reminder, then deletes the reminder. The
// notice has a key, so that a reminder that could not be deleted is not told
// again at the next round.
func (d *Dispatcher) remind(ctx context.Context, r state.Reminder, task, msg string) error {
	if d.DryRun {
		d.Log.Info("would tell the operator of the reminder", "reminder", r.Number, "task", task, "msg", msg)
		return nil
	}
	// The operator may have dropped it since the round read it: what else
	// was due (a usage probe) can take a while.
	if kept, err := d.Store.HasReminder(ctx, r.Number); err != nil || !kept {
		return err
	}
	if err := d.Notify.Remind(ctx, task, msg, remindKey(r)); err != nil {
		return fmt.Errorf("the notice: %w", err)
	}
	if err := d.Store.DropReminder(ctx, r.Number); err != nil && !errors.Is(err, state.ErrNoReminder) {
		return err
	}
	return nil
}

// remindKey is the key of the reminder's notice.
func remindKey(r state.Reminder) string {
	return fmt.Sprintf("%s %d@%s", notice.Reminder, r.Number, r.CreatedAt.Format(time.RFC3339Nano))
}
