package dispatch

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// A developer that runs for LongRun is told of once for the run, and again
// when a later run is as long.
func TestALongRunIsToldOnce(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.Running)
	r.busy[n] = true
	now := time.Now()
	r.d.Now = func() time.Time { return now }
	r.round(t)
	now = now.Add(LongRun - time.Minute)
	r.round(t)
	if len(r.notify.told) != 0 {
		t.Fatalf("told early: %v", r.notify.what)
	}
	now = now.Add(2 * time.Minute)
	r.round(t)
	r.d.told = nil // cage up was restarted
	r.round(t)
	if len(r.notify.told) != 1 || !strings.Contains(r.notify.what[0], "2h01m") {
		t.Fatalf("told %v", r.notify.what)
	}
	if err := r.store.Start(ctx, n); err != nil { // the next run
		t.Fatal(err)
	}
	r.round(t)
	now = now.Add(LongRun)
	r.round(t)
	if len(r.notify.told) != 2 {
		t.Errorf("the next run: told %v", r.notify.what)
	}
}

// A turn that lasts for LongWait is told of once, whoever's it is, but one
// whose head the operator was told waits for the user, one that waits for a
// time its developer asked for, and one that cage holds.
func TestALongTurnIsToldOnce(t *testing.T) {
	for name, c := range map[string]struct {
		m                      Mover
		developers             int
		told, passed, wait     bool
		busy, extra, usageHeld bool
		want                   string // in the notice; "" for none
	}{
		"reviewer":                     {m: Reviewer, developers: 1, want: "turn of reviewer"},
		"reviewer, developers paused":  {m: Reviewer, want: "turn of reviewer"},
		"reviewer, held for the usage": {m: Reviewer, developers: 1, usageHeld: true},
		"CI":                           {m: CI, developers: 1, want: "turn of ci"},
		"user, told":                   {m: User, developers: 1, told: true},
		"user, not told":               {m: User, developers: 1, want: "turn of"},
		"merge, not passed":            {m: Merge, developers: 1, want: "the gate has not let it pass"},
		"merge, passed":                {m: Merge, developers: 1, passed: true, want: "nothing moved: merge; this"},
		"merge, told and then passed":  {m: Merge, developers: 1, told: true, passed: true, want: "turn of merge"},
		"reviewer, the user told":      {m: Reviewer, developers: 1, told: true, want: "turn of reviewer"},
		"merge, the user told":         {m: Merge, developers: 1, told: true},
		"no free developer":            {m: Developer, developers: 1, busy: true, want: "turn of developer"},
		"a wait it asked for":          {m: Developer, developers: 1, wait: true},
		"developers paused":            {m: Developer},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, c.developers)
			n := r.add(t, state.PROpen)
			if c.busy {
				r.busy[r.add(t, state.Running)] = true
			}
			m, h := c.m, "h1"
			r.d.Look = lookAs(&m, &h)
			now := time.Now()
			r.d.Now = func() time.Time { return now }
			s, _, _, _ := r.d.Look(ctx, state.Task{Name: n})
			if c.usageHeld {
				r.d.PullsDir, r.d.Sessions = t.TempDir(), t.TempDir()
				stream(t, r.d.Sessions, "0.99", now.Add(48*time.Hour))
			}
			if c.told {
				r.d.Notices = filepath.Join(t.TempDir(), notice.File)
				if _, err := notice.WriteOnce(r.d.Notices, time.Now, notice.Notice{Task: n, Kind: notice.UserReview, Text: "x", Key: "user_review approval" + notice.HeadKey("O/r", 7, h)}); err != nil {
					t.Fatal(err)
				}
			}
			if c.passed {
				if err := r.store.GatePassed(ctx, "o/r", s.Pulls[0].Pull.Number, h, true); err != nil {
					t.Fatal(err)
				}
			}
			if c.wait {
				ref := waitRef{Seen: true, Reason: "a release", Heads: s.Heads()}
				if _, err := r.store.SetTimer(ctx, state.Timer{Kind: KindWake, Task: n, Due: now.Add(24 * time.Hour), Ref: ref.String()}); err != nil {
					t.Fatal(err)
				}
			}
			look := func() (out []string) {
				t.Helper()
				r.round(t)
				for i, who := range r.notify.told {
					if who == n {
						out = append(out, r.notify.what[i])
					}
				}
				return out
			}
			look()
			now = now.Add(LongWait - time.Minute)
			if got := look(); len(got) != 0 {
				t.Fatalf("told early: %v", got)
			}
			now = now.Add(2 * time.Minute)
			look()
			got := look()
			if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
				t.Errorf("told %v, want %q once", got, c.want)
			}
		})
	}
}

// A turn that passes to another, or that a run of the developer or a
// review that gave up came between, is counted anew; a round that cannot
// read the task does not break the count.
func TestATurnIsCountedFromItsStart(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.PROpen)
	m, h := Reviewer, "h1"
	look := lookAs(&m, &h)
	r.d.Look = look
	now := time.Now()
	r.d.Now = func() time.Time { return now }
	const half = LongWait/2 + time.Minute
	round := func(want int, when string) {
		t.Helper()
		_ = r.d.Round(ctx) // one round below fails to read the task
		now = now.Add(half)
		turns := 0 // the long run is told of too
		for _, what := range r.notify.what {
			if strings.Contains(what, "turn of") {
				turns++
			}
		}
		if turns != want {
			t.Fatalf("%s: told %v, want %d", when, r.notify.what, want)
		}
	}
	round(0, "reviewer")
	m = CI
	round(0, "CI")
	m = Reviewer
	round(0, "reviewer again")
	r.busy[n] = true
	round(0, "its developer runs")
	r.busy[n] = false
	round(0, "it ended")
	r.d.Look = func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{}, "", "", errors.New("a 502")
	}
	round(0, "GitHub fails")
	r.d.Look = look
	round(1, "a whole turn")
	m = CI
	round(1, "CI again")
	m = Reviewer
	round(1, "the same heads again")
	round(1, "half of it")
	round(2, "a second whole turn")

	// The time cage holds it does not count, and does not break the count.
	m = CI
	round(2, "CI")
	m = Reviewer
	round(2, "the third turn")
	r.d.PullsDir, r.d.Sessions = t.TempDir(), t.TempDir()
	stream(t, r.d.Sessions, "0.99", now.Add(2*half))
	round(2, "held")
	round(2, "held for long")
	round(2, "the hold is over")
	round(3, "a third whole turn")
}

func TestFileNotifierTellsAKeyOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), notice.File)
	n := FileNotifier{LogNotifier: LogNotifier{slog.New(slog.NewTextHandler(io.Discard, nil))}, Path: path}
	for _, key := range []string{"a", "a", "b"} {
		if !n.NotifyOnce(ctx, state.Task{Name: "t"}, notice.TaskStalled, key, "x") {
			t.Error("not told")
		}
	}
	if ns, err := notice.Read(path, time.Time{}); err != nil || len(ns) != 2 {
		t.Errorf("%d notices, %v", len(ns), err)
	}
	n.Path = filepath.Join(path, "x", "y")
	if n.NotifyOnce(ctx, state.Task{Name: "t"}, notice.TaskStalled, "c", "x") {
		t.Error("one that could not be written counts as told")
	}
}
