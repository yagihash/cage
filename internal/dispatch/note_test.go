package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/state"
)

func (r *rig) note(t *testing.T, name, text string) {
	t.Helper()
	if err := r.store.SetNote(ctx, name, text); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) noteOf(t *testing.T, name string) string {
	t.Helper()
	text, err := r.store.NoteOf(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// The note is in the next wake's message, and in no later one.
func TestTheNoteIsGivenOnce(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.PROpen)
	m, h := Developer, "h1"
	r.d.Look = lookAs(&m, &h)
	r.note(t, n, "Use B, not A.\nThe body is wrong.")
	r.round(t)
	if len(r.actor.wakes) != 1 || !strings.Contains(r.actor.wakes[0].Message, "A note from the operator") ||
		!strings.HasSuffix(r.actor.wakes[0].Message, "\n\nUse B, not A.\nThe body is wrong.\n") {
		t.Fatalf("wakes %+v", r.actor.wakes)
	}
	if got := r.noteOf(t, n); got != "" {
		t.Errorf("the note %q stayed after the wake", got)
	}
	h = "h2"
	r.round(t)
	if len(r.actor.wakes) != 2 || strings.Contains(r.actor.wakes[1].Message, "note from the operator") {
		t.Errorf("wakes %+v", r.actor.wakes)
	}
}

// Nobody is woken for a note alone, neither in another's turn nor while the
// developer waits for its time.
func TestANoteWakesNobody(t *testing.T) {
	for _, turn := range []Mover{CI, Reviewer, User, Merge} {
		r := newRig(t, 1)
		n := r.add(t, state.PROpen)
		m, h := turn, "h1"
		r.d.Look = lookAs(&m, &h)
		r.note(t, n, "x")
		r.round(t)
		if len(r.actor.wakes) != 0 || r.noteOf(t, n) != "x" {
			t.Errorf("%s: wakes %v, note %q", turn, r.actor.wakes, r.noteOf(t, n))
		}
	}
	r, n, _, clock := waitRig(t)
	r.note(t, n, "x")
	r.round(t)
	if len(r.actor.wakes) != 0 {
		t.Fatalf("a wait: wakes %v", r.actor.wakes)
	}
	*clock = clock.Add(time.Hour)
	r.round(t)
	if len(r.actor.wakes) != 1 || r.noteOf(t, n) != "" {
		t.Errorf("after the wait: wakes %v, note %q", r.actor.wakes, r.noteOf(t, n))
	}
}

// A developer that did not start was given nothing.
func TestAFailedWakeKeepsTheNote(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.PROpen)
	m, h := Developer, "h1"
	r.d.Look = lookAs(&m, &h)
	r.note(t, n, "x")
	for _, r.actor.err = range []error{errors.New("boom"), ErrNotStarted} {
		if err := r.d.Round(ctx); err == nil {
			t.Fatal("no error")
		}
		if got := r.noteOf(t, n); got != "x" {
			t.Errorf("%v: note %q", r.actor.err, got)
		}
	}
}

func TestADryRunKeepsTheNote(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.PROpen)
	m, h := Developer, "h1"
	r.d.Look, r.d.DryRun = lookAs(&m, &h), true
	r.note(t, n, "x")
	r.round(t)
	if len(r.actor.wakes) != 1 || r.noteOf(t, n) != "x" {
		t.Errorf("wakes %v, note %q", r.actor.wakes, r.noteOf(t, n))
	}
}

// changingActor changes the note while the developer starts.
type changingActor struct {
	*fakeActor
	change func()
}

func (a changingActor) Wake(ctx context.Context, w Wake) error {
	a.change()
	return a.fakeActor.Wake(ctx, w)
}

// The note given is the one that stands when the developer is woken, and
// one left while it starts waits for the next wake.
func TestANoteChangedDuringTheRound(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.PROpen)
	m, h := Developer, "h1"
	look := lookAs(&m, &h)
	r.note(t, n, "first")
	r.d.Look = func(ctx context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		r.note(t, n, "second")
		return look(ctx, tk)
	}
	r.d.Actor = changingActor{r.actor, func() {
		if _, err := r.store.TakeNote(ctx, n); !errors.Is(err, state.ErrNoNote) {
			t.Errorf("a note being given was taken back: %v", err)
		}
		r.note(t, n, "third")
	}}
	r.round(t)
	if len(r.actor.wakes) != 1 || !strings.Contains(r.actor.wakes[0].Message, "second") {
		t.Fatalf("wakes %+v", r.actor.wakes)
	}
	if got := r.noteOf(t, n); got != "third" {
		t.Errorf("note %q, want the one left while the developer started", got)
	}
}

// A note is no push and no new event: a developer that ended without a push
// is not woken again for it, and the wakes are counted as without it.
func TestANoteChangesNoLimit(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.PROpen)
	m, h := Developer, "h1"
	r.d.Look = lookAs(&m, &h)
	r.note(t, n, "one")
	r.round(t)
	if w, err := r.store.Wakes(ctx, n); err != nil || w.N != 1 {
		t.Errorf("wakes %+v %v", w, err)
	}
	r.note(t, n, "two")
	r.round(t)
	if len(r.actor.wakes) != 1 || r.state(t, n) != state.DesignQuestion {
		t.Errorf("woken %d times, the task is %s", len(r.actor.wakes), r.state(t, n))
	}
	if got := r.noteOf(t, n); got != "two" {
		t.Errorf("note %q", got)
	}
}
