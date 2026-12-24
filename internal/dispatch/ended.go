package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// The ways a developer's run ends, as it says in its structured output.
const (
	// StatusReady: the pull request is ready for review. cage does not take
	// its word for it: it reads the pull request.
	StatusReady = "ready"
	// StatusQuestion: the developer cannot go on without the user, and says
	// why in the question.
	StatusQuestion = "question"
	// StatusCI: the developer pushed, and ended while CI runs; cage wakes it
	// on CI's result.
	StatusCI = "ci"
	// StatusWait: the developer waits for something outside the task (a
	// release, a change in another repository, a slow external job), and
	// asks to be woken at a time.
	StatusWait = "wait"
)

// Outcome is how a developer's run ended, as its structured output says.
// Every field is empty when it said nothing that could be read (a crash, a
// kill).
type Outcome struct {
	Status   string
	Question string
	// Report is what the developer did. A question with no text in
	// Question is read from it: a developer may write its question there.
	Report string
	// With StatusWait: what it waits for, and when to wake it: a time in
	// RFC 3339 or minutes from now.
	WaitReason  string
	WakeAt      string
	WaitMinutes int
}

// Ended checks how the developer's run on the task ended, once it has:
//
//   - a question, whatever the pull request is, sends the task to the user;
//   - ready, with every open pull request of the task ready for review,
//     makes their heads the task's ready heads, which are what the gate may
//     pass. Both must hold: a run that
//     said nothing (killed, crashed) may have left a half-done push on a
//     pull request that was ready;
//   - ci, with a pull request open, makes the heads of the open pull
//     requests those it waits for CI on, from now;
//   - wait keeps a wake timer, whatever the pull requests are (see
//     endWait);
//   - anything else changes nothing: the next round finds it is still the
//     developer's turn, and the count of wakes goes on.
//
// It is called from the actor, outside the rounds. It never wakes anyone.
func (d *Dispatcher) Ended(ctx context.Context, name string, o Outcome) error {
	t, err := d.Store.Get(ctx, name)
	if err != nil {
		return err
	}
	if t.State != state.Running && t.State != state.PROpen {
		return nil // ended, cancelled or asked in the meantime
	}
	var branches map[string]string
	if o.Status == StatusQuestion {
		q := state.Question(o.Question)
		if q == "" {
			q = state.Question(o.Report)
		}
		if q == "" {
			q = "(the developer asked a question with no text: see its session)"
		}
		note := ""
		if open, err := d.openPulls(ctx, name, &branches); err != nil {
			d.Log.Warn("cannot read the task's pull requests", "task", name, "err", err)
		} else if ready := readyOnes(open); len(ready) > 0 {
			// The dispatcher does not write to GitHub: the user
			// is told, to put them back to draft if they must wait.
			note = fmt.Sprintf(" Pull requests %s were left ready for review: put them back to draft (gh pr ready --undo) if they must not be reviewed or merged before the answer.", strings.Join(ready, ", "))
		}
		if err := d.Store.AskDesign(ctx, name, q); err != nil {
			return err
		}
		d.Notify.Notify(ctx, t, notice.DesignQuestion, "the developer asked a design question:"+note+"\n\n"+q)
		return nil
	}
	open, err := d.openPulls(ctx, name, &branches)
	if err != nil {
		return err
	}
	if o.Status == StatusWait {
		s := TaskSnapshot{Branches: branches}
		for _, p := range open {
			s.Pulls = append(s.Pulls, Snapshot{Pull: p.OpenPull, Branch: p.Branch})
		}
		return d.endWait(ctx, name, o, s)
	}
	if o.Status == StatusCI && len(open) > 0 {
		pulls := make([]state.Pull, len(open))
		for i, p := range open {
			pulls[i] = state.Pull{Number: p.Number, Branch: p.Branch, Head: p.Head}
		}
		if err := d.Store.SetCIHeads(ctx, name, pulls, t.Starts, time.Now()); err != nil {
			if errors.Is(err, state.ErrStale) {
				d.Log.Info("a developer started again; its end decides", "task", name)
				return nil
			}
			return err
		}
		d.Log.Info("the developer ended to wait for CI", "task", name, "pulls", pulls)
		return nil
	}
	// Ready is every open pull request of the task ready for review: one
	// left a draft is not done.
	if o.Status != StatusReady || len(open) == 0 || len(readyOnes(open)) < len(open) {
		d.Log.Info("the developer ended, and the task is not ready", "task", name, "status", o.Status, "pulls", len(open), "ready", len(readyOnes(open)))
		return nil
	}
	pulls := make([]state.Pull, len(open))
	for i, p := range open {
		pulls[i] = state.Pull{Number: p.Number, Branch: p.Branch, Head: p.Head}
	}
	if err := d.Store.SetReadyHeads(ctx, name, pulls, t.Starts); err != nil {
		if errors.Is(err, state.ErrStale) {
			d.Log.Info("a developer started again; its end decides", "task", name)
			return nil
		}
		return err
	}
	d.Log.Info("the developer ended as ready", "task", name, "status", o.Status, "pulls", pulls)
	return nil
}

// readyOnes is the numbers of the pull requests of open that are not
// drafts, as #7.
func readyOnes(open []github.TaskPull) []string {
	var out []string
	for _, p := range open {
		if !p.Draft {
			out = append(out, "#"+strconv.Itoa(p.Number))
		}
	}
	return out
}
