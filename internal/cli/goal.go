package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"time"

	"github.com/yagihash/cage/internal/state"
)

const goalUsage = "usage: cage goal add NAME (or open an ended one again) | cage goal list [--json] | cage goal planned NAME [--count N] (how many tasks the goal was planned with: N, or as many as it has now, the merged ones too and the cancelled not) | cage goal assign NAME|none TASK... [--from ORIGIN[:REF]] (tasks that are there already) | cage goal end NAME   (each takes --config agent.yaml; in a project directory, the project's goals without it)"

// goalCount is a goal, and how many of its tasks have not ended.
type goalCount struct {
	state.Goal
	Open int `json:"open"`
}

// runGoal is cage goal: the names of the project's goals, and which tasks
// are for each. What each goal is stays in goals.md.
func runGoal(ctx context.Context, env Env, args []string) error {
	sub, rest := subcommand(args)
	switch sub {
	case "add", "list", "planned", "assign", "end":
	default:
		if err := parseAll(newFlagSet(env, "goal", "cage goal", goalUsage), args); err != nil {
			return err
		}
		return errors.New(goalUsage)
	}
	fs := newFlagSet(env, "goal", "cage goal "+sub, goalUsage)
	configPath := fs.String("config", "agent.yaml", "the agent configuration file (its data_dir is where the goals are kept); in a project directory, without it, the project's goals")
	asJSON, from, count := new(bool), new(string), new(int)
	switch sub {
	case "list":
		asJSON = fs.Bool("json", false, "print JSON")
	case "planned":
		count = fs.Int("count", 0, "the number of tasks, when it is not how many the goal has now (the merged ones too, the cancelled not)")
	case "assign":
		from = fs.String("from", "", "where the tasks came from, as in cage task add; without it, what is known stays")
	}
	pos, err := parseMixed(fs, rest)
	if err != nil {
		return err
	}
	switch {
	case sub == "list" && len(pos) != 0, sub == "assign" && len(pos) < 2, sub != "list" && sub != "assign" && len(pos) != 1:
		return errors.New(goalUsage)
	}
	explicit, counted := false, false
	fs.Visit(func(f *flag.Flag) {
		explicit = explicit || f.Name == "config"
		counted = counted || f.Name == "count"
	})
	label := state.Label{}
	if sub == "assign" {
		label.Goal = pos[0]
		if *from != "" {
			if label.Origin, label.OriginRef, err = state.ParseOrigin(*from); err != nil {
				return err
			}
		}
	}
	open := openTaskStore
	if sub == "list" {
		open = openTaskStoreToRead
	}
	s, err := open(env, *configPath, explicit)
	if errors.Is(err, state.ErrNoStore) { // only list reads: no store is no goals
		if *asJSON {
			return printJSON(env.Stdout, []goalCount{})
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	switch sub {
	case "add":
		if err := s.AddGoal(ctx, pos[0]); err != nil {
			return err
		}
		fmt.Fprintf(env.Stdout, "%s\topen: every new task now needs --goal and --from\n", pos[0])
	case "end":
		if err := s.EndGoal(ctx, pos[0]); err != nil {
			return err
		}
		fmt.Fprintf(env.Stdout, "%s\tended\n", pos[0])
	case "planned":
		n := *count
		if !counted {
			ts, err := s.List(ctx)
			if err != nil {
				return err
			}
			for _, t := range ts {
				if t.Goal == pos[0] && t.State != state.Cancelled && t.State != state.Closed {
					n++
				}
			}
		}
		if err := s.PlanGoal(ctx, pos[0], n); err != nil {
			return err
		}
		fmt.Fprintf(env.Stdout, "%s\tplanned with %d\n", pos[0], n)
	case "assign":
		if err := s.LabelTasks(ctx, label, pos[1:]...); err != nil {
			return err
		}
		fmt.Fprintf(env.Stdout, "%s\t%d assigned\n", pos[0], len(pos)-1)
	case "list":
		return listGoals(ctx, env, s, *asJSON)
	}
	return nil
}

// openTasks counts the tasks that have not ended, by goal.
func openTasks(ts []state.Task) map[string]int {
	n := map[string]int{}
	for _, t := range ts {
		if !t.State.Ended() {
			n[t.Goal]++
		}
	}
	return n
}

// listGoals prints the goals, one a line: the name, how many of its tasks
// have not ended, and how many it was planned with. On stderr, it says how
// many tasks that have not ended no goal is known of: the counts leave them
// out.
func listGoals(ctx context.Context, env Env, s *state.Store, asJSON bool) error {
	gs, err := s.Goals(ctx)
	if err != nil {
		return err
	}
	ts, err := s.List(ctx)
	if err != nil {
		return err
	}
	open := openTasks(ts)
	out := []goalCount{}
	for _, g := range gs {
		out = append(out, goalCount{g, open[g.Name]})
	}
	if asJSON {
		return printJSON(env.Stdout, out)
	}
	for _, g := range out {
		planned := "not counted"
		if !g.PlannedAt.IsZero() {
			planned = strconv.Itoa(g.Planned) + " on " + g.PlannedAt.Local().Format(time.DateOnly)
		}
		ended := ""
		if !g.EndedAt.IsZero() {
			ended = "\tended"
		}
		fmt.Fprintf(env.Stdout, "%s\topen %d\tplanned %s%s\n", g.Name, g.Open, planned, ended)
	}
	if n := open[""]; n > 0 && len(gs) > 0 {
		fmt.Fprintf(env.Stderr, "%d tasks that have not ended say no goal, and are in no count (cage goal assign)\n", n)
	}
	return nil
}
