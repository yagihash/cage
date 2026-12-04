package dispatch

import (
	"context"
	"errors"
	"fmt"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/state"
)

// The two ways a developer's run ends, as it says in its structured output
// (ADR-057).
const (
	// StatusReady: the pull request is ready for review. cage does not take
	// its word for it: it reads the pull request.
	StatusReady = "ready"
	// StatusQuestion: the developer cannot go on without the user, and says
	// why in the question.
	StatusQuestion = "question"
)

// Outcome is how a developer's run ended, as its structured output says.
// Both fields are empty when it said nothing that could be read (a crash, a
// kill).
type Outcome struct {
	Status   string
	Question string
}

// Ended checks how the developer's run on the task ended, once it has
// (ADR-057):
//
//   - a question, whatever the pull request is, sends the task to the user;
//   - ready, with an open pull request that is ready for review, makes the
//     pull request's head the task's ready head, which is what the gate may
//     pass. Both must hold: a run that said nothing (killed, crashed) may
//     have left a half-done push on a pull request that was ready;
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
	branch := agent.TaskBranch(name)
	if o.Status == StatusQuestion {
		q := state.Question(o.Question)
		if q == "" {
			q = "(the developer asked a question with no text: see its session)"
		}
		note := ""
		if p, err := d.GitHub.OpenPull(ctx, d.Repo, branch); err != nil {
			d.Log.Warn("cannot read the task's pull request", "task", name, "err", err)
		} else if p.Number != 0 && !p.Draft {
			// The dispatcher does not write to GitHub (ADR-037): the user
			// is told, to put it back to draft if it must wait.
			note = fmt.Sprintf(" Pull request #%d was left ready for review: put it back to draft (gh pr ready --undo) if it must not be reviewed or merged before the answer.", p.Number)
		}
		if err := d.Store.AskDesign(ctx, name, q); err != nil {
			return err
		}
		d.Notify.Notify(ctx, t, "the developer asked a design question:"+note+"\n\n"+q)
		return nil
	}
	p, err := d.GitHub.OpenPull(ctx, d.Repo, branch)
	if err != nil {
		return err
	}
	if o.Status != StatusReady || p.Number == 0 || p.Draft {
		d.Log.Info("the developer ended, and the task is not ready", "task", name, "status", o.Status, "pull", p.Number, "draft", p.Draft)
		return nil
	}
	if err := d.Store.SetReadyHeads(ctx, name, []state.Pull{{Number: p.Number, Branch: branch, Head: p.Head}}, t.Starts); err != nil {
		if errors.Is(err, state.ErrStale) {
			d.Log.Info("a developer started again; its end decides", "task", name)
			return nil
		}
		return err
	}
	d.Log.Info("the developer ended as ready", "task", name, "status", o.Status, "pull", p.Number, "head", p.Head)
	return nil
}
