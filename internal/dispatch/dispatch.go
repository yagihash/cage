// Package dispatch is the dispatcher (Phase 5-3, ADR-037): it starts
// developers on the tasks that wait, and wakes a developer when its pull
// request needs it. It is a loop over the task store, with the context and
// the logger from the caller, so that cage up can run it with the others.
//
// This is the frame. What acts (Actor) only logs, and the one reason
// (Noop) never holds; the parts that start a developer, the reasons to
// wake it and the hook for dependencies plug in later.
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

// MaxWakes is how many times in a row a developer is woken for one reason.
// A reason that still holds after that is not mended by waking: the task
// waits for a design decision (ADR-037). A constant, not a setting.
const MaxWakes = 5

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
	// Ready is the hook for dependencies: a task that waits is started only
	// if it says so. Nil means every task is ready. why says what it waits
	// for, for the log.
	Ready func(ctx context.Context, t task.Task) (ok bool, why string, err error)
	// GitHub is given to the reasons.
	GitHub *github.Client
	// Repo is the repository the tasks are for, owner/name.
	Repo string
	Log  *slog.Logger
	// DryRun changes nothing in the store: the log says what would be done.
	DryRun bool

	last   *Config   // the last config that was read well
	first  [3]string // what the first one fixed (Config.fixed)
	warned [3]string // what a change was last warned of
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
// and interval take effect without a restart.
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
	} else if f := cfg.fixed(); f != d.first && f != d.warned {
		d.warned = f
		d.Log.Warn("the config changed what is fixed at start (agent, prompt, repository); restart to apply it")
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
	for _, t := range tasks {
		if t.State != task.Waiting {
			continue
		}
		if d.Ready != nil {
			ok, why, err := d.Ready(ctx, t)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", t.Name, err))
				continue
			}
			if !ok {
				d.Log.Debug("not ready to start", "task", t.Name, "why", why)
				continue
			}
		}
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
	for _, r := range d.Reasons {
		f, err := r.Check(ctx, in)
		if err != nil {
			// A reason that cannot be told leaves the task as it is: the
			// counts are not reset on a guess.
			return false, fmt.Errorf("reason %s: %w", r.Name(), err)
		}
		if f == nil {
			continue
		}
		f.Reason = r.Name()
		if f.Kind == Waiting {
			d.Log.Debug("waiting for someone else", "task", t.Name, "reason", f.Reason, "message", f.Message)
			continue // nobody is woken for it
		}
		fix = append(fix, *f)
	}
	causes := make([]string, len(fix))
	for i, f := range fix {
		causes[i] = f.Reason
	}
	if !d.DryRun {
		// What no longer holds is mended: its count starts again.
		if err := d.Store.KeepWakes(ctx, t.Name, causes); err != nil {
			return false, err
		}
	}
	if len(fix) == 0 {
		return false, nil
	}
	counts, err := d.Store.Wakes(ctx, t.Name)
	if err != nil {
		return false, err
	}
	var stuck []string
	for _, c := range causes {
		if counts[c] >= MaxWakes {
			stuck = append(stuck, c)
		}
	}
	if len(stuck) > 0 {
		return false, d.escalate(ctx, t, stuck)
	}
	if !free {
		d.Log.Debug("no free developer", "task", t.Name, "reasons", causes)
		return false, nil
	}
	if err := d.Actor.Wake(ctx, Wake{Task: t, Findings: fix}); err != nil {
		return false, fmt.Errorf("wake: %w", err)
	}
	if d.DryRun {
		return true, nil
	}
	return true, d.Store.RecordWake(ctx, t.Name, causes)
}

// escalate stops the waking of a task whose reasons are not mended by it:
// the task waits for a design decision, and the user is told.
func (d *Dispatcher) escalate(ctx context.Context, t task.Task, stuck []string) error {
	if d.DryRun {
		d.Log.Info("would stop waking and ask for a design decision", "task", t.Name, "reasons", stuck)
		return nil
	}
	if err := d.Store.AskDesign(ctx, t.Name); err != nil {
		return err
	}
	d.Notify.Notify(ctx, t, fmt.Sprintf("the developer was woken %d times for %v, and it still holds; waking stops, and the task waits for a design decision", MaxWakes, stuck))
	return nil
}
