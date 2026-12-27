package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

// GoalTasks is when the operator is told that a goal has many tasks: past
// Limit that have not ended, and again each Step more. Zero means the
// default.
type GoalTasks struct {
	Limit int `yaml:"limit,omitempty"`
	Step  int `yaml:"step,omitempty"`
}

// The defaults of GoalTasks. The limit is also about how many tasks a goal
// should take from its start to its end (the cage-ops-usage skill, "Setting a
// goal").
const (
	DefaultGoalLimit = 15
	DefaultGoalStep  = 10
)

// Check checks the values as they are written.
func (g GoalTasks) Check() error {
	if g.Limit < 0 || g.Step < 0 {
		return errors.New("goal_tasks: limit and step must be 1 or more")
	}
	return nil
}

func (g GoalTasks) withDefaults() GoalTasks {
	if g.Limit == 0 {
		g.Limit = DefaultGoalLimit
	}
	if g.Step == 0 {
		g.Step = DefaultGoalStep
	}
	return g
}

// GoalReport is how the tasks of a goal stand.
type GoalReport struct {
	Goal state.Goal `json:"goal"`
	// Open is how many have not ended.
	Open int `json:"open"`
	// Added is how many were added since the plan was counted, by origin
	// ("" is of those that do not say); nil when it was not counted.
	// Merged and Dropped are how many of all the goal's tasks ended so.
	Added   map[state.Origin]int `json:"added,omitempty"`
	Merged  int                  `json:"merged"`
	Dropped int                  `json:"dropped"`
	// Done is how many of Merged did since the plan was counted.
	Done int `json:"done"`
	// Joined is how many tasks from before the plan are the goal's beyond
	// it, not dropped: they were assigned to it later, or the plan left
	// them out.
	Joined int `json:"joined,omitempty"`
	// Chain is the longest line of tasks, each waiting for the one before,
	// that ends in a task of the goal: how far the goal is from its end.
	// Tasks that are not the goal's are in it where the goal waits for them.
	Chain []state.Task `json:"-"`
}

// ReportGoal reports on goal g from all the tasks, in the queue's order.
func ReportGoal(g state.Goal, tasks []state.Task) GoalReport {
	r := GoalReport{Goal: g}
	if !g.PlannedAt.IsZero() {
		r.Added = map[state.Origin]int{}
	}
	before := 0 // the plan's own tasks, and those assigned later
	for _, t := range tasks {
		if t.Goal != g.Name {
			continue
		}
		if r.Added != nil && !t.CreatedAt.After(g.PlannedAt) && (t.State == state.Merged || !t.State.Ended()) {
			before++
		}
		switch {
		case t.State == state.Merged:
			r.Merged++
			if r.Added != nil && t.UpdatedAt.After(g.PlannedAt) {
				r.Done++
			}
		case t.State.Ended():
			r.Dropped++
		default:
			r.Open++
		}
		if r.Added != nil && t.CreatedAt.After(g.PlannedAt) {
			r.Added[t.Origin]++
		}
	}
	if r.Added != nil {
		r.Joined = max(0, before-g.Planned)
	}
	r.Chain = longestChain(g.Name, tasks)
	return r
}

// Over is how many more tasks the goal takes than it was planned with: those
// that merged or have not ended, which is what cage goal planned counts. A
// task that was dropped makes room for another. It is 0 or less while the
// goal is within its plan, and 0 when the plan was not counted.
func (r GoalReport) Over() int {
	if r.Goal.PlannedAt.IsZero() {
		return 0
	}
	return r.Merged + r.Open - r.Goal.Planned
}

// overStep is how many tasks more than planned are told of, and again each
// that many more: half the plan. Below minOver, a goal of a few tasks would
// be told of for a task cut in two.
func overStep(planned int) int { return max(minOver, (planned+1)/2) }

const minOver = 3

// longestChain is GoalReport.Chain. Of lines as long as each other, it is
// the one whose tasks come first in the queue.
func longestChain(goal string, tasks []state.Task) []state.Task {
	open := map[string]state.Task{}
	for _, t := range tasks {
		if !t.State.Ended() {
			open[t.Name] = t
		}
	}
	type step struct {
		length int
		before string
	}
	steps := map[string]step{}
	// The store refuses a cycle, so this ends.
	var walk func(name string) step
	walk = func(name string) step {
		if s, ok := steps[name]; ok {
			return s
		}
		s := step{length: 1}
		for _, d := range open[name].DependsOn {
			if _, ok := open[d.Name]; !ok {
				continue
			}
			if b := walk(d.Name); b.length+1 > s.length {
				s = step{b.length + 1, d.Name}
			}
		}
		steps[name] = s
		return s
	}
	last, most := "", 0
	for _, t := range tasks {
		if _, ok := open[t.Name]; ok && t.Goal == goal {
			if s := walk(t.Name); s.length > most {
				last, most = t.Name, s.length
			}
		}
	}
	var chain []state.Task
	for n := last; n != ""; n = steps[n].before {
		chain = append(chain, open[n])
	}
	slices.Reverse(chain)
	return chain
}

// Standing says whether a task that has not ended is worked on or waits,
// and for what, as far as the store knows. at, when not empty, is what a
// round last found a started task to be at, which the store does not know.
func Standing(t state.Task, at string) string {
	if at != "" && (t.State == state.Running || t.State == state.PROpen) {
		return at
	}
	switch t.State {
	case state.Waiting:
		for _, d := range t.DependsOn {
			if d.Lost {
				return fmt.Sprintf("it never starts: it waits for %s, which is %s", d.Name, d.State)
			}
		}
		if t.Blocked() {
			return "it waits for the tasks it depends on"
		}
		return "it can start, and waits for a free developer"
	case state.Running:
		if len(t.CIHeads) > 0 {
			return "it waits for CI"
		}
		return "it has started: its developer works on it, or waits for a free place or a time it asked for"
	case state.PROpen:
		if len(t.CIHeads) > 0 {
			return "it waits for CI"
		}
		return "its pull request is open: it waits for a review, the user, the merge, or a time its developer asked for"
	case state.DesignQuestion:
		return "it waits for an answer to its developer's question"
	case state.ReviewStuck:
		return "it waits for cage task retry: the reviewer gave up on it"
	}
	return "it is " + string(t.State)
}

// Text says the report in a few clauses, for a notice and for cage goal
// show.
func (r GoalReport) Text(at func(task string) string) string {
	var out []string
	if r.Added == nil {
		out = append(out, fmt.Sprintf("%d tasks have not ended; how many it was planned with was not recorded (cage goal planned %s)", r.Open, r.Goal.Name))
	} else {
		total := 0
		var by []string
		for _, o := range state.Origins {
			total += r.Added[o]
			by = append(by, fmt.Sprintf("%s %d", o, r.Added[o]))
		}
		if n := r.Added[""]; n > 0 {
			total += n
			by = append(by, fmt.Sprintf("not said %d", n))
		}
		out = append(out, fmt.Sprintf("planned with %d tasks on %s; since then %d merged and %d were added (%s; a split adds tasks, not work), and %d have not ended",
			r.Goal.Planned, r.Goal.PlannedAt.Local().Format(time.DateOnly), r.Done, total, strings.Join(by, ", "), r.Open))
	}
	if r.Joined > 0 {
		out = append(out, fmt.Sprintf("%d tasks from before the plan are not in it: they were assigned to the goal later, or the plan left them out", r.Joined))
	}
	out = append(out, fmt.Sprintf("of all its tasks %d merged and %d were cancelled or closed", r.Merged, r.Dropped))
	if len(r.Chain) > 0 {
		head := r.Chain[0]
		names := make([]string, len(r.Chain))
		for i, t := range r.Chain {
			names[i] = t.Name
		}
		out = append(out, fmt.Sprintf("the longest line to its end is %d tasks: %s; its first, %s (%s): %s",
			len(r.Chain), strings.Join(names, " → "), head.Name, head.Title, Standing(head, at(head.Name))))
	}
	return strings.Join(out, ". ")
}

// checkGoals tells the operator of the goals whose tasks are past the
// limit, or far more than planned: the goal was set too far or too vaguely,
// or its tasks too large. The plan is compared with counts, not over time: a
// goal of 10 tasks can be over in hours. It stops nothing: what to do is the operator's to choose
// (cage goal decide). What was told is kept in the store, so that each is
// told once.
func (d *Dispatcher) checkGoals(ctx context.Context, set GoalTasks, tasks []state.Task) error {
	if d.DryRun {
		return nil
	}
	goals, err := d.Store.Goals(ctx)
	if err != nil {
		return err
	}
	set = set.withDefaults()
	now := d.now()
	at := func(task string) string { return d.lastTurn[task] }
	const choose = ". Choose one, and record it: cage goal decide %s split|postpone|continue --reason TEXT"
	for _, g := range goals {
		if !g.EndedAt.IsZero() {
			continue
		}
		r := ReportGoal(g, tasks)
		// The key is of what was told before, so that a notice whose
		// record could not be kept is not written again.
		tell := func(key, what string) bool {
			return d.Notify.NotifyOnce(ctx, state.Task{Name: g.Name, Title: "goal " + g.Name}, notice.GoalTasks,
				fmt.Sprintf("%s %s %s after %d of %d", notice.GoalTasks, g.Name, key, g.Told.Open, g.Told.At.Unix()),
				what+": "+r.Text(at)+fmt.Sprintf(choose, g.Name))
		}
		told := g.Told
		switch {
		case r.Open > set.Limit && (g.Told.Open == 0 || r.Open >= g.Told.Open+set.Step):
			if tell("size", fmt.Sprintf("the goal has %d tasks that have not ended, past the limit of %d", r.Open, set.Limit)) {
				told.Open, told.At = r.Open, now
			}
		case g.Told.Open > 0 && r.Open <= max(set.Limit-set.Step, set.Limit/2):
			// Well below the limit: the next time past it is a new one. At
			// the limit itself, one task more or less would tell each time.
			told.Open = 0
		}
		over, step := r.Over(), overStep(g.Planned)
		switch {
		case over >= g.Told.Over+step:
			// The size's notice of this round says it all already.
			if told.Open > g.Told.Open || tell(fmt.Sprintf("plan %d", g.Told.Over), fmt.Sprintf("the goal takes %d tasks more than the %d it was planned with, so it was set too far or too vaguely, or its tasks too large", over, g.Planned)) {
				told.Over, told.At = over, now
			}
		case g.Told.Over > 0 && over <= step/2:
			// Near the plan: the next time past it is a new one.
			told.Over = 0
		case over <= g.Told.Over-step:
			// Trimmed, but still past the plan: it is told of again from
			// there, not from where it was at most.
			told.Over = over - over%step
		}
		if told == g.Told {
			continue
		}
		if err := d.Store.GoalTold(ctx, g.Name, told); err != nil {
			return err
		}
	}
	return nil
}
