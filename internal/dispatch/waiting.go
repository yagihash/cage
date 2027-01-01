package dispatch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// Constants, not settings, as LongRun.
const (
	// LongQueue is how long the first task of a goal's longest line may
	// wait for a free developer before the operator is told.
	LongQueue = 2 * time.Hour
	// LostGrace is how long a task may wait on a cancelled one: whoever
	// cancels a task takes the others off it next. A promise has as long to
	// be given a goal or a task (checkPromises).
	LostGrace = 30 * time.Minute
)

// tellNotStarting tells the operator, once each, of the tasks that wait and
// do not come to start: those that wait on a cancelled task, which nothing
// else says, and the first of the longest line of a goal, which holds up
// all the others, when other tasks go before it for long.
func (d *Dispatcher) tellNotStarting(ctx context.Context, tasks []state.Task) error {
	by := map[string]state.Task{}
	for _, t := range tasks {
		by[t.Name] = t
	}
	for _, t := range tasks {
		if t.State != state.Waiting {
			continue
		}
		for _, dep := range t.DependsOn {
			// One that was closed is told of as it ends (tellBlocked).
			if dep.State != state.Cancelled || d.now().Sub(by[dep.Name].UpdatedAt) < LostGrace {
				continue
			}
			d.tellOnce(ctx, t, notice.TaskBlocked, dep.Name, fmt.Sprintf("the task waits on %s, which was cancelled: it does not start. Take the dependency away (cage task depend %s --remove %s), make it wait on another task, or cancel it", dep.Name, t.Name, dep.Name))
		}
	}
	goals, err := d.Store.Goals(ctx)
	if err != nil {
		return err
	}
	told := map[string]bool{} // two goals may have one first task
	for _, g := range goals {
		if !g.EndedAt.IsZero() {
			continue
		}
		chain := longestChain(g.Name, tasks)
		// A line of one holds up no other.
		if len(chain) < 2 || told[chain[0].Name] || chain[0].State != state.Waiting || chain[0].Blocked() {
			continue
		}
		first := chain[0]
		told[first.Name] = true
		_, held := d.modelHold(first)
		held = held || d.paused
		tn := d.turns.see(first.Name, "the queue", d.now(), held)
		if held || tn.lasted < LongQueue {
			continue
		}
		names := make([]string, len(chain))
		for i, t := range chain {
			names[i] = t.Name
		}
		d.tellOnce(ctx, first, notice.TaskStalled, fmt.Sprintf("queue %d", tn.since.UnixNano()),
			fmt.Sprintf("it can start, and has waited %s for a free developer (since %s, at place %d of the queue), while %d tasks to the end of the goal %s wait behind it (%s): put it first (cage task move %s --top), or ask the user whether it may run in the extra place (cage task extra)",
				roughly(tn.lasted), tn.since.Format(time.RFC3339), first.Position, len(chain)-1, g.Name, strings.Join(names, " → "), first.Name))
	}
	return nil
}
