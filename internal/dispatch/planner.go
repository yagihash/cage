package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// PlanBelow is how many tasks a project may have under way, startable or
// started, before the planner is started to stack more. A constant: it keeps the planner from
// planning far ahead, where main will have moved.
const PlanBelow = 3

// ErrPlannerRuns means another planner of the project runs: the run is not
// the planner's failure.
var ErrPlannerRuns = errors.New("a planner runs already")

// ErrNoAnswer is a planner's run that ended without an answer cage could
// read: the planner's failure, which is counted. Any other error (GitHub,
// the network, the clone) is not the planner's, is not counted, and the
// planner is started again after PlanRetry.
var ErrNoAnswer = errors.New("the planner gave no answer")

// PlanRetry is how long a planner's run that failed for something else
// than its answer waits before the next.
const PlanRetry = 10 * time.Minute

// The limits of the planner's asks. An answer may hold NewAsks of its own
// and again the ToldAsks it is shown of those told already, so that these
// never crowd out a new one; MaxAsk is how long one is, in characters. What
// is past them is cut or dropped: an answer is never refused for its asks,
// since its tasks matter more.
const (
	NewAsks  = 10
	ToldAsks = 20
	MaxAsks  = NewAsks + ToldAsks
	MaxAsk   = 1000
)

// Planner runs the project's planner once on goals and the tasks, and
// returns its answer (state.PlanStack, PlanWait or PlanReached), what to
// write, its report, and what it asks of the operator, as it wrote it. An
// error is a run that gave no answer; it may still ask.
type Planner interface {
	Plan(ctx context.Context, goals string, names []string, tasks []state.Task) (answer string, plan state.Plan, report string, asks []string, err error)
}

// PlanRunner is the dispatcher's planner: what starts it, and the run.
type PlanRunner struct {
	Planner Planner
	// Goals is the goals.md the planner plans for.
	Goals   string
	running chan struct{} // holds one token while a planner runs
	wg      sync.WaitGroup
	mu      sync.Mutex
	retry   time.Time // a run that failed, not for its answer: not before
}

// maybePlan starts the planner in the background when the tasks under
// way are fewer than PlanBelow, and what it read last time has changed
// since its last answer. It returns at
// once; the run writes its answer when it ends.
func (d *Dispatcher) maybePlan(ctx context.Context, tasks []state.Task) error {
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
	// One read of the tasks: a task that starts in between is counted once.
	under := 0
	waited := map[string]time.Time{}
	for _, t := range tasks {
		switch {
		case t.State.Ended():
		case t.State == state.Waiting:
			waited[t.Name] = t.UpdatedAt
			if !t.Blocked() {
				under++ // startable
			}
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
	p.mu.Lock()
	wait := time.Now().Before(p.retry)
	p.mu.Unlock()
	if wait {
		return nil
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
		d.plan(ctx, goals, hash, seen, tasks, waited)
	}()
	return nil
}

// plan runs the planner and writes its answer, or counts its failure.
// seen is what the tasks were when it was started.
func (d *Dispatcher) plan(ctx context.Context, goals, hash, seen string, tasks []state.Task, waited map[string]time.Time) {
	gs, err := d.Store.Goals(ctx)
	if err != nil {
		d.Log.Warn("cannot read the goals for the planner; it is started again later", "err", err)
		return
	}
	names := state.OpenGoals(gs)
	d.Log.Info("starting the planner")
	answer, plan, report, asks, err := d.Plan.Planner.Plan(ctx, goals, names, tasks)
	if errors.Is(err, ErrPlannerRuns) || ctx.Err() != nil {
		return
	}
	// Whatever becomes of the tasks: an ask does not depend on them.
	d.tellAsks(ctx, asks)
	if err != nil && !errors.Is(err, ErrNoAnswer) {
		d.Plan.mu.Lock()
		d.Plan.retry = time.Now().Add(PlanRetry)
		d.Plan.mu.Unlock()
		d.Log.Warn("the planner could not run; it is started again later, and this is not counted", "after", PlanRetry, "err", err)
		return
	}
	if err == nil && answer != state.PlanReached {
		_, err = d.Store.ApplyPlan(ctx, plan, waited)
		if err != nil && !errors.Is(err, state.ErrPlan) {
			d.Log.Warn("cannot write the planner's answer; it runs again", "err", err)
			return // the store's fault, not the planner's
		}
		if err != nil {
			if now, gerr := d.Store.Goals(ctx); gerr == nil && !slices.Equal(state.OpenGoals(now), names) {
				d.Log.Warn("the goals changed while the planner ran, and its answer does not fit them; it runs again, and this is not counted", "err", err)
				return
			}
		}
	}
	if err != nil {
		d.failedPlan(ctx, hash, seen, err)
		return
	}
	// What the tasks were when it read them, with its own added: a task
	// added or ended while it ran is a change, and starts it again.
	if err := d.Store.RecordPlanAnswer(ctx, answer, hash, state.SeenPlus(seen, len(plan.Tasks)), report); err != nil {
		d.Log.Warn("cannot keep the planner's answer", "err", err)
		return
	}
	d.Log.Info("the planner answered", "answer", answer, "tasks", len(plan.Tasks), "report", report)
	if answer == state.PlanReached {
		d.Notify.Notify(ctx, state.Task{Name: "planner"}, notice.GoalsReached, "the planner says the goals are reached: "+report)
	}
}

// tellAsks tells the operator what the planner asks, each ask once by its
// words: the planner starts afresh each time, and asks again for what is
// not done yet.
func (d *Dispatcher) tellAsks(ctx context.Context, asks []string) {
	var tell []string
	for _, a := range asks {
		a = strings.Join(strings.Fields(a), " ")
		if r := []rune(a); len(r) > MaxAsk {
			a = string(r[:MaxAsk-1]) + "…"
		}
		if a != "" && !slices.Contains(tell, a) {
			tell = append(tell, a)
		}
	}
	if len(tell) > MaxAsks {
		d.Log.Warn("the planner asks for too much at once; the last asks are dropped", "asks", len(tell), "max", MaxAsks)
		tell = tell[:MaxAsks]
	}
	for _, a := range tell {
		sum := sha256.Sum256([]byte(a))
		key := string(notice.PlannerAsk) + " " + hex.EncodeToString(sum[:])
		if !d.Notify.NotifyOnce(ctx, state.Task{Name: "planner"}, notice.PlannerAsk, key, a) {
			d.Log.Error("the operator is not told of what the planner asks", "ask", a)
		}
	}
}

func (d *Dispatcher) failedPlan(ctx context.Context, hash, seen string, err error) {
	n, rerr := d.Store.RecordPlanFailure(ctx, hash, seen, err.Error())
	if rerr != nil {
		d.Log.Warn("cannot count the planner's failure", "err", rerr)
		return
	}
	d.Log.Warn("the planner gave no answer cage could write", "failures", n, "err", err)
	if n == state.MaxPlanFailures {
		d.Notify.Notify(ctx, state.Task{Name: "planner"}, notice.PlannerStopped, "the planner is stopped until goals.md changes: it gave no answer cage could write, "+
			"several times in a row; the last: "+err.Error())
	}
}

// NewPlan gives the dispatcher a planner, for goals.
func NewPlan(p Planner, goals string) *PlanRunner {
	return &PlanRunner{Planner: p, Goals: goals, running: make(chan struct{}, 1)}
}

// WaitPlans waits for the planner the dispatcher started, if any.
func (d *Dispatcher) WaitPlans() {
	if d.Plan != nil {
		d.Plan.wg.Wait()
	}
}
