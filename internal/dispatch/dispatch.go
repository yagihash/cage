// Package dispatch is the dispatcher (Phase 5-3, ADR-037): it starts
// developers on the tasks that wait, and wakes a developer when its pull
// request needs it. It is a loop over the task store, with the context and
// the logger from the caller, so that cage up can run it with the others.
//
// What acts is the Actor: it starts developers on tasks that wait, and
// wakes the developer of a task whose pull request needs it. cage dispatch
// gives it the real one; the LogActor only logs.
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/task"
)

// MaxWakes is how many times a task's developer is woken over the task's
// life, without the user, until the task goes to a design question
// (ADR-20261201T004307Z-c7a5e86a: per task, not per reason). A task that is
// still the developer's after that is not mended by waking. A constant, not
// a setting (ADR-037).
const MaxWakes = 10

// ErrNotStarted is a wake whose developer ended before it took the task.
var ErrNotStarted = errors.New("the developer ended before it held the lock")

// Dispatcher runs rounds over the tasks of one store.
type Dispatcher struct {
	Store *task.Store
	// Config reads dispatch.yaml. It is called at the start of each round.
	Config func() (Config, error)
	// Reasons are asked, in this order, about each task that has started.
	Reasons []Reason
	Actor   Actor
	Notify  Notifier
	// Busy reports whether a developer runs in the task now.
	Busy func(name string) (bool, error)
	// Pulls and Cleaner keep the states of the tasks in step with GitHub at
	// the start of each round. With no Pulls, the round does not.
	Pulls   PullReader
	Cleaner Cleaner
	// GitHub is given to the reasons.
	GitHub *github.Client
	// Repo is the repository the tasks are for, owner/name.
	Repo string
	Log  *slog.Logger
	// DryRun changes nothing in the store: the log says what would be done.
	DryRun bool

	last   *Config   // the last config that was read well
	first  [5]string // what the first one fixed (Config.fixed)
	warned [5]string // what a change was last warned of
}

// Run does a round every interval until ctx is done. A round that fails is
// logged and tried again; GitHub's rate limit makes the loop wait for the
// limit to reset. It fails only if the config cannot be read at the start.
func (d *Dispatcher) Run(ctx context.Context) error {
	for {
		err := d.Round(ctx)
		if d.last == nil {
			return err // the first config could not be read: nothing to go on with
		}
		if err != nil && ctx.Err() == nil {
			d.Log.Warn("a round failed", "err", err)
		}
		wait := d.last.IntervalDuration()
		var limit *gate.RateLimitError
		if errors.As(err, &limit) {
			d.Log.Warn("waiting for GitHub's rate limit", "until", limit.Reset)
			wait = time.Until(limit.Reset)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// config reads the config of this round. Of what it says, only developers
// and interval take effect without a restart: the reasons are made with the
// reviewer and the user at start.
func (d *Dispatcher) config() (Config, error) {
	cfg, err := d.Config()
	if err != nil {
		if d.last == nil {
			return Config{}, err
		}
		// The file is half-written or broken: go on with the last good one.
		d.Log.Warn("cannot read the config; using the last one", "err", err)
		return *d.last, nil
	}
	if d.last == nil {
		d.first, d.warned = cfg.fixed(), cfg.fixed()
	} else if f := cfg.fixed(); f == d.first {
		d.warned = f // back to the start values: a new change is warned of again
	} else if f != d.warned {
		d.warned = f
		d.Log.Warn("the config changed what is fixed at start (agent, prompt, repository, reviewer, user); restart to apply it")
	}
	d.last = &cfg
	return cfg, nil
}

// Round is one round: read the config, read the tasks, ask the reasons,
// count the developers that run, decide, and act.
func (d *Dispatcher) Round(ctx context.Context) error {
	cfg, err := d.config()
	if err != nil {
		return err
	}
	if err := d.sync(ctx); err != nil {
		return err // GitHub's rate limit: nothing more can be read
	}
	tasks, err := d.Store.List(ctx)
	if err != nil {
		return err
	}
	// Developers that run now: the lock of the task says so. A task that
	// waits for a review or for the user has none, and counts for nothing.
	running := 0
	idle := map[string]bool{}
	for _, t := range tasks {
		if t.State != task.Running && t.State != task.PROpen {
			continue
		}
		busy, err := d.Busy(t.Name)
		if err != nil {
			d.Log.Warn("cannot tell whether a developer runs", "task", t.Name, "err", err)
			running++ // as if it runs: no more are started on a guess
			continue
		}
		if busy {
			running++
		} else {
			idle[t.Name] = true
		}
	}
	slots := cfg.MaxDevelopers() - running
	d.Log.Debug("round", "tasks", len(tasks), "developers_running", running, "developers_max", cfg.MaxDevelopers())

	var errs []error
	// The tasks that have started come first: they are nearer the end.
	for _, t := range tasks {
		if !idle[t.Name] {
			continue
		}
		woke, err := d.one(ctx, t, slots > 0)
		if err != nil {
			var limit *gate.RateLimitError
			if errors.As(err, &limit) {
				return err
			}
			errs = append(errs, fmt.Errorf("%s: %w", t.Name, err))
		}
		if woke {
			slots--
		}
	}
	// The tasks that wait and may start (ADR-039), in the order of the queue.
	startable, err := d.Store.Startable(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, t := range startable {
		if slots <= 0 {
			d.Log.Debug("no free developer", "task", t.Name)
			continue
		}
		if err := d.Actor.Start(ctx, t); err != nil {
			errs = append(errs, fmt.Errorf("%s: start: %w", t.Name, err))
			continue
		}
		slots--
	}
	return errors.Join(errs...)
}

// one asks the reasons about a task that has started and has no developer
// running, and wakes the developer if one holds that it can mend. It
// reports whether a developer was woken.
func (d *Dispatcher) one(ctx context.Context, t task.Task, free bool) (bool, error) {
	in := Input{Task: t, Repo: d.Repo, Branch: agent.TaskBranch(t.Name), GitHub: d.GitHub}
	var fix []Finding
	var away []string // gone, or waiting for someone else
	for _, r := range d.Reasons {
		f, err := r.Check(ctx, in)
		if err != nil {
			// A reason that cannot be told leaves the task as it is: nothing
			// in the store changes on a guess.
			return false, fmt.Errorf("reason %s: %w", r.Name(), err)
		}
		if f == nil {
			away = append(away, r.Name())
			continue
		}
		f.Reason = r.Name()
		if f.Kind == Waiting {
			away = append(away, f.Reason)
			d.Log.Debug("waiting for someone else", "task", t.Name, "reason", f.Reason, "message", f.Message)
			continue // nobody is woken for it
		}
		fix = append(fix, *f)
	}
	causes := make([]string, len(fix))
	head := ""
	for i, f := range fix {
		causes[i] = f.Reason
		if head == "" {
			head = f.Head
		}
	}
	// The count of wakes is the task's, and is never forgotten here
	// (ADR-049): MaxWakes wakes over the task's life means the developer and
	// the reviewer cannot settle it alone; it starts again only when someone
	// answers its design question and revises it. The head of the last wake
	// is forgotten, though, when nothing is for the developer: the task is
	// someone else's turn, and coming back on the same head is a new event,
	// not a developer that ended without a push.
	if len(fix) == 0 {
		if !d.DryRun && len(away) > 0 {
			return false, d.Store.ForgetWakeHead(ctx, t.Name)
		}
		return false, nil
	}
	w, err := d.Store.Wakes(ctx, t.Name)
	if err != nil {
		return false, err
	}
	// Waking does not mend the task when it was woken for the most times,
	// or when the head has not moved since a wake in which the developer
	// ran: it ended without a push, and would do the same again.
	stuck := w.N >= MaxWakes
	unmoved := w.N > 0 && head != "" && w.Head == head
	if stuck || unmoved {
		return false, d.escalate(ctx, t, causes, stuck)
	}
	if !free {
		d.Log.Debug("no free developer", "task", t.Name, "reasons", causes)
		return false, nil
	}
	// The developer works again: nothing of the task is ready until it ends
	// as ready again (ADR-20261201T004307Z-c7a5e86a).
	if !d.DryRun && t.ReadyHead != "" {
		if err := d.Store.ForgetReadyHead(ctx, t.Name); err != nil {
			return false, err
		}
	}
	if err := d.Actor.Wake(ctx, Wake{Task: t, Findings: fix}); err != nil {
		// A developer that ended before it took the task (claude not found)
		// is counted: it would fail the same way every round, and the count
		// sends the task to the user. It does not touch the head, because
		// the developer could not have pushed; one failure alone does not
		// stop the waking. Any other failure (a lock wait that timed out: it
		// may have started late) is not counted
		// (ADR-20261201T004307Z-c7a5e86a).
		if errors.Is(err, ErrNotStarted) && !d.DryRun {
			d.Log.Warn("the developer did not start; the wake is counted", "task", t.Name, "err", err)
			if rerr := d.Store.RecordWakeNotStarted(ctx, t.Name); rerr != nil {
				return false, errors.Join(fmt.Errorf("wake: %w", err), rerr)
			}
		}
		return false, fmt.Errorf("wake: %w", err)
	}
	if d.DryRun {
		return true, nil
	}
	return true, d.Store.RecordWake(ctx, t.Name, head)
}

// escalate stops the waking of a task that waking does not mend: the task
// waits for a design decision, and the user is told. stuck says it was
// woken MaxWakes times; otherwise the developer ended without a push on the
// head it was woken at, and it is still its turn.
func (d *Dispatcher) escalate(ctx context.Context, t task.Task, reasons []string, stuck bool) error {
	if d.DryRun {
		d.Log.Info("would stop waking and ask for a design decision", "task", t.Name, "reasons", reasons, "stuck", stuck)
		return nil
	}
	why := fmt.Sprintf("the developer ended without a push (the head commit is the same) after it was woken, and %v still holds", reasons)
	if stuck {
		why = fmt.Sprintf("the developer was woken %d times (a wake in which it did not start counts too: see the log), and %v still holds", MaxWakes, reasons)
	}
	if err := d.Store.AskDesign(ctx, t.Name, "cage stopped waking the developer: "+why+"."); err != nil {
		return err
	}
	d.Notify.Notify(ctx, t, why+"; waking stops, and the task waits for a design decision")
	return nil
}

// sync keeps the states of the tasks that have started in step with their
// pull requests, before the round decides what to start (ADR-042): a task
// whose pull request has merged or closed ends, and is cleaned as cage agent
// clean does, so that what depends on it can start; a running task with an
// open pull request becomes pr_open. A task in which a developer runs is left
// alone. A read that fails (a 502) leaves its task as it is, is logged, and
// the others go on; only the rate limit stops it, and is returned.
func (d *Dispatcher) sync(ctx context.Context) error {
	if d.Pulls == nil {
		return nil
	}
	tasks, err := d.Store.List(ctx)
	if err != nil {
		d.Log.Warn("cannot read the tasks to keep them in step with GitHub", "err", err)
		return nil
	}
	for _, t := range tasks {
		if t.State != task.Running && t.State != task.PROpen {
			continue
		}
		busy, err := d.Busy(t.Name)
		if err != nil || busy {
			if err != nil {
				d.Log.Warn("cannot tell whether a developer runs", "task", t.Name, "err", err)
			}
			continue
		}
		st, err := d.Pulls.PullsOfBranch(ctx, d.Repo, agent.TaskBranch(t.Name))
		if err != nil {
			var limit *gate.RateLimitError
			if errors.As(err, &limit) {
				return err
			}
			d.Log.Warn("cannot read the pull requests of the task; it stays as it is", "task", t.Name, "err", err)
			continue
		}
		switch {
		case st.Open > 0:
			if t.State == task.Running {
				d.move(ctx, t, task.PROpen)
			}
		case st.Merged > 0:
			d.move(ctx, t, task.Merged)
		case st.Closed > 0:
			d.move(ctx, t, task.Closed)
		}
	}
	return nil
}

// move moves a task to the state its pull request says. A failure is
// logged, and the next round tries again.
func (d *Dispatcher) move(ctx context.Context, t task.Task, to task.State) {
	if d.DryRun {
		d.Log.Info("would move the task", "task", t.Name, "from", t.State, "to", to)
		return
	}
	var err error
	if to == task.PROpen {
		err = d.Store.PROpened(ctx, t.Name)
	} else {
		var done bool
		if done, err = d.Cleaner.Clean(ctx, t, to); err == nil && !done {
			return // a developer runs after all
		}
	}
	if err != nil {
		d.Log.Warn("cannot move the task", "task", t.Name, "to", to, "err", err)
		return
	}
	d.Log.Info("moved the task", "task", t.Name, "from", t.State, "to", to)
}
