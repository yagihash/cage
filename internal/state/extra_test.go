package state

import (
	"errors"
	"testing"
	"time"
)

func TestTheExtraPlace(t *testing.T) {
	s, _, _ := open(t)
	var n []string
	for range 3 {
		tk, err := s.Add(ctx, "a task", "")
		if err != nil {
			t.Fatal(err)
		}
		n = append(n, tk.Name)
	}
	a, b, blocked := n[0], n[1], n[2]
	if err := s.Depend(ctx, blocked, []string{b}, nil); err != nil {
		t.Fatal(err)
	}
	holds := func(want string) {
		t.Helper()
		ts, err := s.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, tk := range ts {
			got, err := s.Get(ctx, tk.Name)
			if err != nil {
				t.Fatal(err)
			}
			if tk.Extra != (tk.Name == want) || got.Extra != tk.Extra {
				t.Errorf("%s: extra is %v in the list and %v alone; %q was to hold it", tk.Name, tk.Extra, got.Extra, want)
			}
		}
	}
	refused := func(err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("got %v, want %v", err, want)
		}
	}
	holds("")
	refused(s.GiveExtra(ctx, "nothing", ""), ErrNotFound)
	refused(s.GiveExtra(ctx, blocked, ""), ErrBlocked)
	refused(s.TakeExtra(ctx, a), ErrNotExtra)
	holds("")

	for range 2 { // again is no error
		if err := s.GiveExtra(ctx, a, ""); err != nil {
			t.Fatal(err)
		}
	}
	holds(a)
	refused(s.GiveExtra(ctx, b, ""), ErrExtraTaken)
	refused(s.TakeExtra(ctx, b), ErrNotExtra)
	holds(a)

	// A design question drops the task's timers, not its place.
	if err := s.Start(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.AskDesign(ctx, a, "which?"); err != nil {
		t.Fatal(err)
	}
	holds(a)

	// The end of the task frees it.
	if err := s.Cancel(ctx, a); err != nil {
		t.Fatal(err)
	}
	holds("")
	refused(s.GiveExtra(ctx, a, ""), ErrMove)
	if err := s.GiveExtra(ctx, b, ""); err != nil {
		t.Fatal(err)
	}
	holds(b)
	if err := s.TakeExtra(ctx, b); err != nil {
		t.Fatal(err)
	}
	holds("")
}

// The model given with the extra place is the holder's alone: it goes with
// the place, and with the next command that names none.
func TestTheModelOfTheExtraPlace(t *testing.T) {
	s, _, _ := open(t)
	var n []string
	for range 2 {
		tk, err := s.Add(ctx, "a task", "")
		if err != nil {
			t.Fatal(err)
		}
		n = append(n, tk.Name)
	}
	a, b := n[0], n[1]
	give := func(name, model string) {
		t.Helper()
		if err := s.GiveExtra(ctx, name, model); err != nil {
			t.Fatal(err)
		}
	}
	models := func(wantA, wantB string) {
		t.Helper()
		ts, err := s.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, tk := range ts {
			want := map[string]string{a: wantA, b: wantB}[tk.Name]
			got, err := s.Get(ctx, tk.Name)
			if err != nil {
				t.Fatal(err)
			}
			if tk.ExtraModel != want || got.ExtraModel != want {
				t.Errorf("%s: the model is %q in the list and %q alone, want %q", tk.Name, tk.ExtraModel, got.ExtraModel, want)
			}
		}
	}
	give(a, "fable")
	models("fable", "")
	give(a, "claude-opus-5-6[1m]")
	models("claude-opus-5-6[1m]", "")
	if err := s.GiveExtra(ctx, b, "sonnet"); !errors.Is(err, ErrExtraTaken) {
		t.Errorf("a second task: %v", err)
	}
	models("claude-opus-5-6[1m]", "")
	give(a, "")
	models("", "")

	// Taken back, and given again to the same task.
	give(a, "fable")
	if err := s.TakeExtra(ctx, a); err != nil {
		t.Fatal(err)
	}
	models("", "")
	give(a, "")
	models("", "")

	// It is no timer that comes due, and a design question leaves it.
	give(a, "fable")
	if _, ok, err := s.NextDue(ctx, time.Time{}); ok || err != nil {
		t.Errorf("a timer is due: %v %v", ok, err)
	}
	if err := s.Start(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.AskDesign(ctx, a, "which?"); err != nil {
		t.Fatal(err)
	}
	models("fable", "")

	// The end of the task frees the place, and the next task has no model.
	if err := s.Cancel(ctx, a); err != nil {
		t.Fatal(err)
	}
	models("", "")
	give(b, "")
	models("", "")

	// An older cage moves the place and leaves the model's row.
	give(b, "fable")
	if _, err := s.db.ExecContext(ctx, "UPDATE timers SET ref = ? WHERE kind = ?", a+" fable", kindExtraModel); err != nil {
		t.Fatal(err)
	}
	models("", "")
}

func TestCheckModel(t *testing.T) {
	for _, m := range []string{"fable", "claude-fable-5-2", "sonnet[1m]", "us.anthropic.claude-opus-5-6-v1:0"} {
		if err := CheckModel(m); err != nil {
			t.Errorf("%q: %v", m, err)
		}
	}
	for _, m := range []string{"", "-p", "--settings={}", "a b", " fable", "fable\n", "a\tb", "a\x00", "a\x1b[0m", "a\u00a0b", "a\xff"} {
		if CheckModel(m) == nil {
			t.Errorf("%q is taken", m)
		}
	}
}
