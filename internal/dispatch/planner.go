package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/task"
)

// PlanBelow is how many tasks a project may have under way, startable or
// started, before the planner is started to stack more
// (ADR-20261201T141137Z-d5d381f0). A constant: it keeps the planner from
// planning far ahead, where main will have moved.
const PlanBelow = 3

// ErrPlannerRuns means another planner of the project runs: the run is not
// the planner's failure.
var ErrPlannerRuns = errors.New("a planner runs already")

// Planner runs the project's planner once on goals and the tasks, and
// returns its answer (task.PlanStack, PlanWait or PlanReached), what to
// write, and its report. An error is a run that gave no answer.
type Planner interface {
	Plan(ctx context.Context, goals string, tasks []task.Task) (answer string, plan task.Plan, report string, err error)
}

// planner is the dispatcher's planner: what starts it, and the run.
type planner struct {
	Planner Planner
	// Goals is the goals.md the planner plans for.
	Goals   string
	running chan struct{} // holds one token while a planner runs
	wg      sync.WaitGroup
}

// maybePlan starts the planner in the background when the tasks under
// way are fewer than PlanBelow, and what it read last time has changed
// since its last answer (ADR-20261201T141137Z-d5d381f0). It returns at
// once; the run writes its answer when it ends.
func (d *Dispatcher) maybePlan(ctx context.Context, tasks []task.Task) error {
	p := d.Plan
	if p == nil || p.Planner == nil {
		return nil
	}
	b, err := os.ReadFile(p.Goals)
	if errors.Is(err, os.ErrNotExist) {
		return nil // no goals: no planner
	}
	if err != nil {
		return err
	}
	goals := string(b)
	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:])
	startable, err := d.Store.Startable(ctx)
	if err != nil {
		return err
	}
	under := len(startable)
	waited := map[string]time.Time{}
	for _, t := range tasks {
		switch {
		case t.Kind != task.Dev || t.State.Ended():
		case t.State == task.Waiting:
			waited[t.Name] = t.UpdatedAt
		default:
			under++ // started, whatever it waits for
		}
	}
	if under >= PlanBelow {
		return nil
	}
	st, err := d.Store.PlannerState(ctx)
	if err != nil {
		return err
	}
	seen, err := d.Store.Seen(ctx)
	if err != nil {
		return err
	}
	switch {
	case st.Stopped(hash):
		return nil // told already; the goals' change starts it again
	case st.Answer != "" && st.Failures == 0 && st.Goals == hash && st.Seen == seen:
		return nil // nothing it read has changed since its answer
	}
	if d.DryRun {
		d.Log.Info("would start the planner", "under_way", under)
		return nil
	}
	select {
	case p.running <- struct{}{}:
	default:
		return nil // one runs
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer func() { <-p.running }()
		d.plan(ctx, goals, hash, tasks, waited)
	}()
	return nil
}

// plan runs the planner and writes its answer, or counts its failure.
func (d *Dispatcher) plan(ctx context.Context, goals, hash string, tasks []task.Task, waited map[string]time.Time) {
	d.Log.Info("starting the planner")
	answer, plan, report, err := d.Plan.Planner.Plan(ctx, goals, tasks)
	if errors.Is(err, ErrPlannerRuns) || ctx.Err() != nil {
		return
	}
	if err == nil && answer != task.PlanReached {
		_, err = d.Store.ApplyPlan(ctx, plan, waited)
		if err != nil && !errors.Is(err, task.ErrPlan) {
			d.Log.Warn("cannot write the planner's answer; it runs again", "err", err)
			return // the store's fault, not the planner's
		}
	}
	if err != nil {
		d.failedPlan(ctx, hash, err)
		return
	}
	// What the tasks are now, with the answer written: it starts again
	// when they change.
	seen, err := d.Store.Seen(ctx)
	if err == nil {
		err = d.Store.RecordPlanAnswer(ctx, answer, hash, seen, report)
	}
	if err != nil {
		d.Log.Warn("cannot keep the planner's answer", "err", err)
		return
	}
	d.Log.Info("the planner answered", "answer", answer, "tasks", len(plan.Tasks), "report", report)
	if answer == task.PlanReached {
		d.Notify.Notify(ctx, task.Task{Name: "planner"}, "the planner says the goals are reached: "+report)
	}
}

func (d *Dispatcher) failedPlan(ctx context.Context, hash string, err error) {
	seen, rerr := d.Store.Seen(ctx)
	if rerr != nil {
		d.Log.Warn("cannot count the planner's failure", "err", rerr)
		return
	}
	n, rerr := d.Store.RecordPlanFailure(ctx, hash, seen, err.Error())
	if rerr != nil {
		d.Log.Warn("cannot count the planner's failure", "err", rerr)
		return
	}
	d.Log.Warn("the planner gave no answer cage could write", "failures", n, "err", err)
	if n == task.MaxPlanFailures {
		d.Notify.Notify(ctx, task.Task{Name: "planner"}, "the planner is stopped until goals.md changes: it gave no answer cage could write, "+
			"several times in a row; the last: "+err.Error())
	}
}

// NewPlan gives the dispatcher a planner, for goals.
func NewPlan(p Planner, goals string) *planner {
	return &planner{Planner: p, Goals: goals, running: make(chan struct{}, 1)}
}

// WaitPlans waits for the planner the dispatcher started, if any.
func (d *Dispatcher) WaitPlans() {
	if d.Plan != nil {
		d.Plan.wg.Wait()
	}
}
