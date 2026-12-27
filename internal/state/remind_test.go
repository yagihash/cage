package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReminders(t *testing.T) {
	s, _, _ := open(t)
	tk, err := s.Add(ctx, "a task", "")
	if err != nil {
		t.Fatal(err)
	}
	due := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	first, err := s.AddReminder(ctx, " look again ", "", due)
	if err != nil || first.Text != "look again" || !first.At.Equal(due) || first.Task != "" {
		t.Fatalf("with a time: %+v, %v", first, err)
	}
	second, err := s.AddReminder(ctx, "put the limit back", tk.Name, time.Time{})
	if err != nil || second.Task != tk.Name || !second.At.IsZero() {
		t.Fatalf("for a task: %+v, %v", second, err)
	}
	numbers := func() (out []int64) {
		t.Helper()
		rs, err := s.Reminders(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			out = append(out, r.Number)
		}
		return out
	}
	if got := numbers(); !slices.Equal(got, []int64{first.Number, second.Number}) {
		t.Errorf("kept: %v", got)
	}
	// What drops the task's timers leaves its reminder.
	if err := s.DropTimers(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ForceCancel(ctx, tk.Name); err != nil {
		t.Fatal(err)
	}
	if got := numbers(); len(got) != 2 {
		t.Errorf("after the task's end: %v", got)
	}
	// The number of a dropped one is not given again, the last one's too.
	if err := s.DropReminder(ctx, second.Number); err != nil {
		t.Fatal(err)
	}
	if err := s.DropReminder(ctx, second.Number); !errors.Is(err, ErrNoReminder) {
		t.Errorf("dropped again: %v", err)
	}
	third, err := s.AddReminder(ctx, "another", "", due)
	if err != nil || third.Number <= second.Number {
		t.Errorf("after a drop: number %d, %v; the dropped one had %d", third.Number, err, second.Number)
	}
	// Another kind's timer is not a reminder to drop.
	other, err := s.SetTimer(ctx, Timer{Kind: "x", Due: due})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DropReminder(ctx, other.ID); !errors.Is(err, ErrNoReminder) {
		t.Errorf("another timer was dropped: %v", err)
	}

	for name, c := range map[string]struct {
		text, task string
		at         time.Time
		want       string
	}{
		"no text":          {" ", "", due, "no text"},
		"long":             {strings.Repeat("é", MaxReminder+1), "", due, "the most is"},
		"two lines":        {"a\nb", "", due, "one line"},
		"nothing to await": {"x", "", time.Time{}, "one of them"},
		"both":             {"x", tk.Name, due, "one of them"},
		"no such task":     {"x", "nope", time.Time{}, ErrNotFound.Error()},
		"an ended task":    {"x", tk.Name, time.Time{}, "ended already: it is cancelled"},
		"past year 9999":   {"x", "", time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("", -7200)), "too far"},
	} {
		if _, err := s.AddReminder(ctx, c.text, c.task, c.at); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if _, err := s.AddReminder(ctx, strings.Repeat("é", MaxReminder), "", due); err != nil {
		t.Errorf("the longest text: %v", err)
	}
}
