package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// remindRig is a rig that writes its notices to a file, with a clock the
// test moves; told are the reminders in the file.
func remindRig(t *testing.T) (r *rig, path string, clock *time.Time, told func() []notice.Notice) {
	t.Helper()
	r = newRig(t, 0)
	path = filepath.Join(t.TempDir(), "state", notice.File)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	clock = &now
	r.d.Now = func() time.Time { return *clock }
	r.d.Notify = FileNotifier{LogNotifier: LogNotifier{Log: r.d.Log}, Path: path, Now: r.d.Now}
	return r, path, clock, func() []notice.Notice {
		t.Helper()
		ns, err := notice.Read(path, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return ns
	}
}

func (r *rig) remind(t *testing.T, text, task string, at time.Time) state.Reminder {
	t.Helper()
	rem, err := r.store.AddReminder(ctx, text, task, at)
	if err != nil {
		t.Fatal(err)
	}
	return rem
}

// A reminder with a time is told at the first round after it, once, however
// long cage up was stopped; the wait for the next round is cut to it.
func TestAReminderIsToldOnceAtItsTime(t *testing.T) {
	r, _, clock, told := remindRig(t)
	due := clock.Add(time.Minute)
	r.remind(t, "compare again", "", due)
	r.round(t)
	if got := told(); len(got) != 0 {
		t.Fatalf("told before its time: %v", got)
	}
	if got := r.d.waitFor(ctx, time.Hour); got != time.Minute {
		t.Errorf("the next round is in %s, want 1m", got)
	}
	*clock = clock.Add(72 * time.Hour)
	r.round(t)
	r.round(t)
	got := told()
	if len(got) != 1 || got[0].Kind != notice.Reminder || got[0].Task != noTask || !strings.HasPrefix(got[0].Text, "compare again") || !strings.Contains(got[0].Text, due.Local().Format(time.RFC3339)) {
		t.Errorf("told %v", got)
	}
	if left, err := r.store.Reminders(ctx); err != nil || len(left) != 0 {
		t.Errorf("left: %v, %v", left, err)
	}
}

// A reminder for a task is told once the task has ended, whichever way it
// did, and not before.
func TestAReminderIsToldWhenItsTaskHasEnded(t *testing.T) {
	for _, end := range []state.State{state.Merged, state.Closed, state.Cancelled} {
		r, _, _, told := remindRig(t)
		n := r.add(t, state.Running)
		r.remind(t, "put the limit back", n, time.Time{})
		r.round(t)
		if got := told(); len(got) != 0 {
			t.Fatalf("%s: told before the end: %v", end, got)
		}
		var err error
		if end == state.Cancelled {
			_, err = r.store.ForceCancel(ctx, n)
		} else {
			err = r.store.End(ctx, n, end)
		}
		if err != nil {
			t.Fatal(err)
		}
		r.round(t)
		r.round(t)
		if got := told(); len(got) != 1 || got[0].Task != n || got[0].Text != "the task ended as "+string(end)+": put the limit back" {
			t.Errorf("%s: told %v", end, got)
		}
	}
}

// A notice that cannot be written leaves the reminder for the next round.
func TestAReminderThatCouldNotBeWrittenIsTriedAgain(t *testing.T) {
	r, path, clock, told := remindRig(t)
	n := r.add(t, state.Waiting)
	r.remind(t, "by time", "", clock.Add(time.Minute))
	r.remind(t, "by task", n, time.Time{})
	if err := r.store.Cancel(ctx, n); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(time.Hour)
	// A file where the directory goes.
	if err := os.WriteFile(filepath.Dir(path), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Round(ctx); err == nil {
		t.Error("the round did not say that the notices could not be written")
	}
	if left, _ := r.store.Reminders(ctx); len(left) != 2 {
		t.Fatalf("left: %v", left)
	}
	if err := os.Remove(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	r.round(t)
	r.round(t)
	if got := told(); len(got) != 2 {
		t.Errorf("told %v", got)
	}
}

// A reminder whose notice was written, but which was not deleted (cage
// stopped in between), is not told again; one with the number of another
// store's, made before, is.
func TestAReminderWrittenAndNotDeletedIsNotToldAgain(t *testing.T) {
	r, path, clock, told := remindRig(t)
	rem := r.remind(t, "once", "", clock.Add(time.Minute))
	other := r.remind(t, "another", "", clock.Add(time.Minute))
	old := other
	old.CreatedAt = old.CreatedAt.Add(-time.Hour)
	for _, w := range []state.Reminder{rem, old} {
		if _, err := notice.WriteOnce(path, r.d.Now, notice.Notice{Kind: notice.Reminder, Text: "written before", Key: remindKey(w)}); err != nil {
			t.Fatal(err)
		}
	}
	*clock = clock.Add(time.Hour)
	r.round(t)
	if got := told(); len(got) != 3 || !strings.HasPrefix(got[2].Text, "another") {
		t.Errorf("told %v", got)
	}
	if left, _ := r.store.Reminders(ctx); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

// A reminder dropped after the round read it is not told.
func TestAReminderDroppedDuringTheRoundIsNotTold(t *testing.T) {
	r, _, clock, told := remindRig(t)
	rem := r.remind(t, "called off", "", clock.Add(time.Minute))
	due, err := r.store.DueTimers(ctx, clock.Add(time.Hour))
	if err != nil || len(due) != 1 {
		t.Fatal(due, err)
	}
	if err := r.store.DropReminder(ctx, rem.Number); err != nil {
		t.Fatal(err)
	}
	if err := r.d.fireReminder(ctx, due[0]); err != nil {
		t.Fatal(err)
	}
	if got := told(); len(got) != 0 {
		t.Errorf("told %v", got)
	}
}

func TestADryRunTellsNoReminder(t *testing.T) {
	r, _, clock, told := remindRig(t)
	n := r.add(t, state.Waiting)
	r.remind(t, "by time", "", clock.Add(time.Minute))
	r.remind(t, "by task", n, time.Time{})
	if err := r.store.Cancel(ctx, n); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(time.Hour)
	r.d.DryRun = true
	r.round(t)
	left, _ := r.store.Reminders(ctx)
	if got := told(); len(got) != 0 || len(left) != 2 {
		t.Errorf("told %v, left %v", got, left)
	}
	if got := r.logs.String(); strings.Count(got, "would tell the operator of the reminder") != 2 {
		t.Errorf("logs: %s", got)
	}
}
