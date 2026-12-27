package state

import (
	"errors"
	"testing"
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
	refused(s.GiveExtra(ctx, "nothing"), ErrNotFound)
	refused(s.GiveExtra(ctx, blocked), ErrBlocked)
	refused(s.TakeExtra(ctx, a), ErrNotExtra)
	holds("")

	for range 2 { // again is no error
		if err := s.GiveExtra(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	holds(a)
	refused(s.GiveExtra(ctx, b), ErrExtraTaken)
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
	refused(s.GiveExtra(ctx, a), ErrMove)
	if err := s.GiveExtra(ctx, b); err != nil {
		t.Fatal(err)
	}
	holds(b)
	if err := s.TakeExtra(ctx, b); err != nil {
		t.Fatal(err)
	}
	holds("")
}
