package state

import (
	"errors"
	"strings"
	"testing"
)

func TestTheNote(t *testing.T) {
	s, _, _ := open(t)
	add := func(started bool) string {
		t.Helper()
		tk, err := s.Add(ctx, "a task", "")
		if err != nil {
			t.Fatal(err)
		}
		if started {
			must(t, s.Start(ctx, tk.Name))
		}
		return tk.Name
	}
	holds := func(name, want string) {
		t.Helper()
		got, err := s.NoteOf(ctx, name)
		if err != nil || got != want {
			t.Errorf("%s: note %q %v, want %q", name, got, err, want)
		}
		if tk, err := s.Get(ctx, name); err != nil || tk.Note != want {
			t.Errorf("%s: the task's note %q %v, want %q", name, tk.Note, err, want)
		}
	}
	refused := func(err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("got %v, want %v", err, want)
		}
	}
	a, b, waits := add(true), add(true), add(false)
	refused(s.SetNote(ctx, "nothing", "x"), ErrNotFound)
	refused(s.SetNote(ctx, waits, "x"), ErrNotUnderWay)
	take := func(name string) error { _, err := s.TakeNote(ctx, name); return err }
	refused(take("nothing"), ErrNotFound)
	refused(take(a), ErrNoNote)
	for _, bad := range []string{"", " \n", "a\x00b", "\xff", strings.Repeat("x", MaxBody+1)} {
		if err := s.SetNote(ctx, a, bad); err == nil {
			t.Errorf("took %.10q", bad)
		}
	}
	holds(a, "")

	// One a task; another replaces it. One put back does not replace one
	// left since.
	must(t, s.SetNote(ctx, a, "one"))
	must(t, s.SetNote(ctx, b, "b's"))
	must(t, s.SetNote(ctx, a, "two"))
	if got, err := s.TakeNote(ctx, a); err != nil || got != "two" {
		t.Errorf("took %q %v", got, err)
	}
	holds(a, "")
	must(t, s.PutBackNote(ctx, a, ""))
	holds(a, "")
	must(t, s.PutBackNote(ctx, a, "two"))
	holds(a, "two")
	must(t, s.PutBackNote(ctx, a, "one"))
	holds(a, "two")
	must(t, take(a))
	holds(b, "b's")
	must(t, take(b))
	holds(b, "")

	// The user's retry drops the task's timers, not the note.
	must(t, s.PROpened(ctx, a))
	must(t, s.SetReadyHeads(ctx, a, []Pull{{Number: 7, Branch: "x", Head: "h"}}, 1))
	must(t, s.StuckOnReview(ctx, a))
	must(t, s.SetNote(ctx, a, "stuck"))
	if _, _, err := s.Retry(ctx, a); err != nil {
		t.Fatal(err)
	}
	holds(a, "stuck")

	// A design question keeps it, for the operator to read; the answer
	// drops it.
	must(t, s.AskDesign(ctx, a, "which?"))
	holds(a, "stuck")
	refused(s.SetNote(ctx, a, "x"), ErrNotUnderWay)
	body := "the answer"
	must(t, s.Revise(ctx, a, nil, &body, Place{}))
	holds(a, "")
}

// Whatever ends the task drops the note's row.
func TestTheNoteEndsWithTheTask(t *testing.T) {
	s, _, _ := open(t)
	for what, end := range map[string]func(name string) error{
		"merged":       func(n string) error { return s.End(ctx, n, Merged) },
		"closed":       func(n string) error { return s.End(ctx, n, Closed) },
		"force cancel": func(n string) error { _, err := s.ForceCancel(ctx, n); return err },
		"cancel": func(n string) error {
			if err := s.AskDesign(ctx, n, "q"); err != nil {
				return err
			}
			return s.Cancel(ctx, n)
		},
	} {
		tk, err := s.Add(ctx, "a task", "")
		if err != nil {
			t.Fatal(err)
		}
		must(t, s.Start(ctx, tk.Name))
		must(t, s.SetNote(ctx, tk.Name, "x"))
		must(t, end(tk.Name))
		if got, err := s.NoteOf(ctx, tk.Name); err != nil || got != "" {
			t.Errorf("%s: note %q %v", what, got, err)
		}
		must(t, s.PutBackNote(ctx, tk.Name, "x"))
		if got, err := s.NoteOf(ctx, tk.Name); err != nil || got != "" {
			t.Errorf("%s: put back %q %v", what, got, err)
		}
		if err := s.SetNote(ctx, tk.Name, "x"); !errors.Is(err, ErrNotUnderWay) {
			t.Errorf("%s: a note on the ended task: %v", what, err)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
