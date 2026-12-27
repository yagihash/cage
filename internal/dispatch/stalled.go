package dispatch

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// How long a task may stay as it is before the operator is told, once. Constants, not settings, as MaxWakes: the
// notice stops nothing, and asks for a look.
const (
	// LongRun is for a developer that runs: one that goes round in circles
	// looks the same from outside as one at work.
	LongRun = 2 * time.Hour
	// LongWait is for a task with no developer at work, whose turn has been
	// the same one's.
	LongWait = 6 * time.Hour
)

// turn is what a task is at, as the rounds see it: a run of its developer,
// or whose turn it is.
type turn struct {
	of    string // the run, or whose turn and on which heads
	since time.Time
	last  time.Time // the round that last saw it
	// lasted is how long it was so, round by round: without the time cage
	// held it, and, as the clock between two rounds is monotonic, without
	// the time the Mac slept.
	lasted time.Duration
}

// turns are what the tasks are at, from round to round, in memory: a
// restart of cage counts anew, since the store does not say when a turn
// began. A task that a round does not find so again is dropped.
type turns struct {
	at   map[string]*turn // by task
	seen map[string]bool  // by this round
}

func (ts *turns) begin() { ts.seen = map[string]bool{} }

// keep keeps what is known of the task, which this round could not read.
func (ts *turns) keep(task string) { ts.seen[task] = true }

func (ts *turns) end() {
	maps.DeleteFunc(ts.at, func(task string, _ *turn) bool { return !ts.seen[task] })
}

// see counts the task as of now, and returns its turn. With held, the time
// since the last round is not counted.
func (ts *turns) see(task, of string, now time.Time, held bool) turn {
	ts.seen[task] = true
	t, ok := ts.at[task]
	if !ok || t.of != of {
		if ts.at == nil {
			ts.at = map[string]*turn{}
		}
		t = &turn{of: of, since: now, last: now}
		ts.at[task] = t
	}
	if !held {
		t.lasted += now.Sub(t.last)
	}
	t.last = now
	return *t
}

// tellLongRun tells the operator of a developer that has run for LongRun.
func (d *Dispatcher) tellLongRun(ctx context.Context, t state.Task) {
	run := d.turns.see(t.Name, fmt.Sprintf("run %d", t.Starts), d.now(), false)
	if run.lasted < LongRun {
		return
	}
	d.tellOnce(ctx, t, notice.TaskStalled, run.of,
		fmt.Sprintf("its developer has run for %s (since %s) without an end: read its latest stream (state/sessions/%s-*.jsonl) to see whether it goes on or goes round in circles; this is told once for the run",
			roughly(run.lasted), run.since.Format(time.RFC3339), t.Name))
}

// tellLongTurn tells the operator of a task that has been m's turn, on the
// same heads, for LongWait, with nobody at work on it. While cage itself
// holds it (held), the time does not count.
//
// It tells whoever's turn it is, because what cage takes for one's turn may
// be stuck elsewhere (a merge that the gate holds, a review under the
// user's old change request). Only a head that the operator was told waits
// for the user (user_review), and still does, is left out. The developer's
// turn comes here only when no developer was free, or it did not start.
func (d *Dispatcher) tellLongTurn(ctx context.Context, t state.Task, s TaskSnapshot, m Mover, why string, held bool) {
	tn := d.turns.see(t.Name, string(m)+" "+s.Heads(), d.now(), held)
	if held || tn.lasted < LongWait {
		return
	}
	if m == Merge || m == User {
		passed, err := d.gatePassed(ctx, s)
		switch {
		case err != nil:
			d.Log.Warn("cannot read what the gate passed", "task", t.Name, "err", err)
		case !passed && d.toldTheUser(s):
			return
		case !passed:
			why += "; the gate has not let it pass: its cage/gate check says what is missing"
		}
	}
	d.tellOnce(ctx, t, notice.TaskStalled, fmt.Sprintf("turn %d", tn.since.UnixNano()),
		fmt.Sprintf("it has been the turn of %s for %s (since %s), and nothing moved: %s; this is told once for the turn",
			m, roughly(tn.lasted), tn.since.Format(time.RFC3339), why))
}

// toldTheUser reports whether a user_review notice was written of the head
// of an open pull request in s.
func (d *Dispatcher) toldTheUser(s TaskSnapshot) bool {
	if d.Notices == "" {
		return false
	}
	ns, err := notice.Read(d.Notices, time.Time{})
	if err != nil {
		d.Log.Warn("cannot read the notices", "path", d.Notices, "err", err)
		return false
	}
	return slices.ContainsFunc(ns, func(n notice.Notice) bool {
		return n.Kind == notice.UserReview && slices.ContainsFunc(s.Pulls, func(p Snapshot) bool {
			return strings.HasSuffix(n.Key, notice.HeadKey(d.Repo, p.Pull.Number, p.Pull.Head))
		})
	})
}

// gatePassed reports whether the gate passed the head of an open pull
// request in s. Of a stack, it passes only the one that merges next.
func (d *Dispatcher) gatePassed(ctx context.Context, s TaskSnapshot) (bool, error) {
	passes, err := d.Store.GatePasses(ctx, d.Repo)
	return slices.ContainsFunc(s.Pulls, func(p Snapshot) bool {
		return slices.Contains(passes[p.Pull.Number], p.Pull.Head)
	}), err
}

// tellOnce tells the operator of what key names about the task, once: the
// notices file keeps the key, so that a restart does not tell it again.
func (d *Dispatcher) tellOnce(ctx context.Context, t state.Task, kind notice.Kind, key, msg string) {
	key = fmt.Sprintf("%s %s %s", kind, t.Name, key)
	if d.DryRun || d.told[key] {
		return
	}
	if d.told == nil {
		d.told = map[string]bool{}
	}
	d.told[key] = d.Notify.NotifyOnce(ctx, t, kind, key, msg)
}

// roughly is d to the minute, without its seconds.
func roughly(d time.Duration) string {
	d = d.Round(time.Minute)
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}
