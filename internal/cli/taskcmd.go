package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/state"
)

const taskUsage = "usage: cage task add TITLE [--body FILE] [--before NAME | --after NAME | --top] [--depends-on NAME]... | cage task list [--json] | cage task show NAME [--json] | cage task cancel NAME [--force] (a task that waits, or waits for a design decision; with --force, any task that has not ended: its developer is stopped and its pull requests are closed) | cage task move NAME (--before NAME | --after NAME | --top | --bottom) | cage task depend NAME (--on NAME | --remove NAME)... | cage task revise NAME [--title TITLE] [--body FILE] [--before NAME | --after NAME | --top] | cage task retry NAME (a task in review_stuck: the reviewer is started again on the heads cage review gave up on)   (each takes --config agent.yaml; in a project directory, the project's tasks without it)"

// stringList is a flag that may be given again and again.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// loadAgentConfig reads the agent.yaml at path, which is relative to the
// current directory.
func loadAgentConfig(env Env, path string) (agent.Config, error) {
	if !filepath.IsAbs(path) {
		wd, err := env.Getwd()
		if err != nil {
			return agent.Config{}, err
		}
		path = filepath.Join(wd, path)
	}
	return agent.LoadConfig(path)
}

// openStore opens the state store of the project c is for.
func openStore(c agent.Config) (*state.Store, error) {
	return state.Open(c.StateDir(), c.TaskClaims())
}

// openTaskStore opens the state store for cage task. With --config, it is
// that agent.yaml's project's. Without, in a project directory, it is the
// project's, where cage up keeps it (its runtime data): the same
// store as the data_dir of the agent configuration cage up writes. Anywhere
// else, it is agent.yaml's in the current directory, as before.
func openTaskStore(env Env, configPath string, explicit bool) (*state.Store, error) {
	if !explicit {
		wd, err := env.Getwd()
		if err != nil {
			return nil, err
		}
		_, err = os.Lstat(filepath.Join(wd, config.ProjectFile))
		switch {
		case err == nil:
			// Both here: which store is meant cannot be told, and a task put
			// in the other one would never be started.
			if _, err := os.Lstat(filepath.Join(wd, configPath)); err == nil {
				return nil, fmt.Errorf("%s and %s are both here: give --config %s for its tasks, or move it away for the project's", config.ProjectFile, configPath, configPath)
			}
			w, err := config.Load(wd)
			if err != nil {
				return nil, err
			}
			if err := layout.CheckRoot(); err != nil {
				return nil, err
			}
			l, err := layout.For(w.Project.Name)
			if err != nil {
				return nil, err
			}
			// Only what the store needs: the store makes state/ itself.
			for _, d := range []string{filepath.Dir(l.Base), l.Base} {
				if err := layout.EnsurePrivateDir(d); err != nil {
					return nil, err
				}
			}
			return openStore(agent.Config{DataDir: config.AgentDataDir(l)})
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		}
	}
	c, err := loadAgentConfig(env, configPath)
	if err != nil {
		return nil, err
	}
	return openStore(c)
}

// parseMixed parses flags and positional arguments in any order, as
// "cage task add TITLE --body FILE" has them.
func parseMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		// "--" ends the flags: everything after it is positional, as in
		// the flag package. Find it before parsing, because Parse eats it.
		end, rest := terminator(fs, args)
		if err := fs.Parse(args[:end]); err != nil {
			return nil, err
		}
		if rest != nil {
			return append(append(pos, fs.Args()...), rest...), nil
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// terminator finds the "--" that ends the flags of the leading run of flags
// in args. It returns where that run ends, and what follows the "--" (nil if
// there is no "--" in the run).
func terminator(fs *flag.FlagSet, args []string) (int, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return i, append([]string{}, args[i+1:]...)
		}
		if len(a) < 2 || a[0] != '-' {
			return len(args), nil
		}
		name := strings.TrimLeft(a, "-")
		if strings.Contains(name, "=") {
			continue
		}
		if f := fs.Lookup(name); f != nil {
			if b, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !b.IsBoolFlag() {
				i++ // the next argument is the value
			}
		}
	}
	return len(args), nil
}

// runTask is cage task: the user's way to read and write the tasks. It
// works while nothing else runs, and beside a running cage up, whose store
// it is in a project directory.
func runTask(ctx context.Context, env Env, args []string) error {
	sub, rest := subcommand(args)
	switch sub {
	case "add", "list", "show", "cancel", "move", "depend", "revise", "retry":
	default:
		// Without a subcommand, only the help is answered.
		if err := parseAll(newFlagSet(env, "task", "cage task", taskUsage), args); err != nil {
			return err
		}
		return errors.New(taskUsage)
	}
	fs := newFlagSet(env, "task", "cage task "+sub, taskUsage)
	configPath := fs.String("config", "agent.yaml", "the agent configuration file (its data_dir is where the tasks are kept); in a project directory, without it, the project's tasks")
	var body *string
	var asJSON *bool
	var before, after *string
	var top, bottom *bool
	var dependsOn, on, remove stringList
	if sub == "add" || sub == "move" || sub == "revise" {
		before = fs.String("before", "", "put the task just before this task (which waits)")
		after = fs.String("after", "", "put the task just after this task (which waits)")
		top = fs.Bool("top", false, "put the task at the top of the queue")
	}
	if sub == "move" {
		bottom = fs.Bool("bottom", false, "put the task at the bottom of the queue")
	}
	var title *string
	if sub == "revise" {
		title = fs.String("title", "", "the new title (the old one stays if not given)")
	}
	if sub == "add" || sub == "revise" {
		body = fs.String("body", "", "a file with the task's text")
	}
	if sub == "add" {
		fs.Var(&dependsOn, "depends-on", "a task this one waits for until it is merged (may be given again)")
	}
	if sub == "depend" {
		fs.Var(&on, "on", "a task to depend on (may be given again)")
		fs.Var(&remove, "remove", "a task to stop depending on (may be given again)")
	}
	if sub == "list" || sub == "show" {
		asJSON = fs.Bool("json", false, "print JSON")
	}
	force := new(bool)
	if sub == "cancel" {
		force = fs.Bool("force", false, "cancel a task in any state that has not ended: stop its developer, close its open pull requests (its branches stay) and remove its worktree")
	}
	pos, err := parseMixed(fs, rest)
	if err != nil {
		return err
	}
	want := 1
	if sub == "list" {
		want = 0
	}
	if len(pos) != want {
		return errors.New(taskUsage)
	}
	var place state.Place
	if before != nil {
		place = state.Place{Before: *before, After: *after, Top: *top}
		if bottom != nil {
			place.Bottom = *bottom
		}
	}
	if sub == "move" && place == (state.Place{}) {
		return errors.New("cage task move needs one of --before, --after, --top, --bottom")
	}
	if sub == "depend" && len(on)+len(remove) == 0 {
		return errors.New("cage task depend needs --on or --remove")
	}
	explicit := false
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "config" })
	var text string
	if (sub == "add" || sub == "revise") && *body != "" {
		if text, err = readBody(*body); err != nil {
			return err
		}
	}
	s, err := openTaskStore(env, *configPath, explicit)
	if err != nil {
		return err
	}
	defer s.Close()
	switch sub {
	case "add":
		t, err := s.AddAt(ctx, pos[0], text, place, dependsOn)
		if err != nil {
			return err
		}
		fmt.Fprintln(env.Stdout, t.Name)
	case "list":
		return listTasks(ctx, env, s, *asJSON)
	case "show":
		t, err := s.Get(ctx, pos[0])
		if err != nil {
			return notATask(ctx, s, pos[0], err)
		}
		if *asJSON {
			return printJSON(env.Stdout, t)
		}
		fmt.Fprintf(env.Stdout, "name: %s\nstate: %s\n", t.Name, t.State)
		fmt.Fprintf(env.Stdout, "title: %s\n", printable(t.Title))
		if t.Position > 0 {
			fmt.Fprintf(env.Stdout, "position: %d\n", t.Position)
		}
		fmt.Fprintf(env.Stdout, "created: %s\nupdated: %s\n",
			t.CreatedAt.Format("2006-01-02 15:04:05Z"), t.UpdatedAt.Format("2006-01-02 15:04:05Z"))
		showDeps(env.Stdout, t)
		for _, n := range slices.Sorted(maps.Keys(t.CIHeads)) {
			if t.State != state.Running && t.State != state.PROpen {
				break // the heads stay after a task ends
			}
			fmt.Fprintf(env.Stdout, "waits for CI on #%d: %s (since %s)\n", n, t.CIHeads[n], t.CISince.Format("2006-01-02 15:04:05Z"))
		}
		if t.State == state.ReviewStuck {
			for _, b := range slices.Sorted(maps.Keys(t.ReadyHeads)) {
				fmt.Fprintf(env.Stdout, "ready head of #%d: %s\n", b, t.ReadyHeads[b])
			}
			fmt.Fprintf(env.Stdout, "cage review gave up on one of them (cage task retry %s starts the reviewer on it again)\n", t.Name)
		}
		if timers, err := s.TaskTimers(ctx, t.Name); err != nil {
			fmt.Fprintf(env.Stderr, "cannot read the timers of the task: %v\n", err)
		} else {
			for _, tm := range timers {
				if tm.Kind == dispatch.KindWake && t.State != state.Running && t.State != state.PROpen {
					continue // the task has ended: the timer goes at its time
				}
				if tm.Kind == dispatch.KindWake {
					// The developer ended to wait: it holds no developer place.
					fmt.Fprintf(env.Stdout, "waits until %s, then the developer is woken (or earlier by a push or a request for changes): %s\n", tm.Due.Format("2006-01-02 15:04:05Z"), printable(dispatch.WaitReason(tm)))
					continue
				}
				fmt.Fprintf(env.Stdout, "next %s: %s", tm.Kind, tm.Due.Format("2006-01-02 15:04:05Z"))
				if tm.N > 0 {
					fmt.Fprintf(env.Stdout, " (fired %d times)", tm.N)
				}
				fmt.Fprintln(env.Stdout)
			}
		}
		if t.State == state.DesignQuestion && t.Question != "" {
			fmt.Fprintf(env.Stdout, "question:\n%s\n", indent(printable(t.Question)))
		}
		if t.Body != "" {
			fmt.Fprintf(env.Stdout, "\n%s\n", strings.TrimRight(printable(t.Body), "\n"))
		}
	case "move":
		if err := s.Move(ctx, pos[0], place); err != nil {
			return err
		}
		t, err := s.Get(ctx, pos[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(env.Stdout, "%s\tposition %d\n", t.Name, t.Position)
	case "depend":
		if err := s.Depend(ctx, pos[0], on, remove); err != nil {
			return err
		}
		t, err := s.Get(ctx, pos[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(env.Stdout, "%s\tdepends on %d\n", t.Name, len(t.DependsOn))
	case "revise":
		// A flag that is not given leaves that part as it is; --body with an
		// empty file empties the body.
		var newTitle, newBody *string
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "title":
				newTitle = title
			case "body":
				newBody = &text
			}
		})
		if err := s.Revise(ctx, pos[0], newTitle, newBody, place); err != nil {
			return err
		}
		t, err := s.Get(ctx, pos[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(env.Stdout, "%s\t%s\n", t.Name, t.State)
	case "cancel":
		if *force {
			c, err := taskAgentConfig(env, *configPath, explicit)
			if err != nil {
				return err
			}
			return forceCancel(ctx, env, s, c, pos[0])
		}
		if err := s.Cancel(ctx, pos[0]); err != nil {
			if t, gerr := s.Get(ctx, pos[0]); errors.Is(err, state.ErrMove) && gerr == nil && !t.State.Ended() {
				return fmt.Errorf("%w (cage task cancel --force %s stops its developer, closes its pull requests and cancels it)", err, pos[0])
			}
			return notATask(ctx, s, pos[0], err)
		}
		// A task that waited for a design decision has a worktree: it goes
		// now. Where it cannot, cage up's next round, or cage agent clean,
		// removes it.
		c, err := taskAgentConfig(env, *configPath, explicit)
		if err == nil {
			err = removeCancelled(c, pos[0])
		}
		if err != nil {
			fmt.Fprintf(env.Stderr, "cage task cancel: %s is cancelled, but its worktree may stay: %v (cage up's next round or cage agent clean removes it)\n", pos[0], err)
		}
		fmt.Fprintf(env.Stdout, "%s\tcancelled\n", pos[0])
	case "retry":
		// cage review reads it at its next round, and the dispatcher at its.
		heads, forgot, err := s.Retry(ctx, pos[0])
		if errors.Is(err, state.ErrNotGivenUp) {
			return fmt.Errorf("cage review has not given up on %s (a task in %s is retried; a pull request with no task, with cage review retry OWNER/NAME#N)", pos[0], state.ReviewStuck)
		}
		if err != nil {
			return notATask(ctx, s, pos[0], err)
		}
		if forgot == 0 {
			// The head had moved: the reviewer starts on the new one anyway.
			fmt.Fprintf(env.Stdout, "%s\tpr_open (cage review no longer holds %s as given up on)\n", pos[0], shortHeads(heads))
			break
		}
		fmt.Fprintf(env.Stdout, "%s\tthe reviewer is started on %s again\n", pos[0], shortHeads(heads))
	}
	return nil
}

// shortHeads is heads, each cut to 12 characters.
func shortHeads(heads []string) string {
	out := make([]string, len(heads))
	for i, h := range heads {
		out[i] = fmt.Sprintf("%.12s", h)
	}
	return strings.Join(out, ", ")
}

// notATask is err, with a pointer to cage review when name is a review's:
// a review task of before the review queue keeps its name
// there.
func notATask(ctx context.Context, s *state.Store, name string, err error) error {
	if !errors.Is(err, state.ErrNotFound) {
		return err
	}
	r, rerr := s.Reviews().Get(ctx, name)
	if rerr != nil {
		return err
	}
	return fmt.Errorf("%s is no task but the review of %s, which is %s: see cage review list, and cage review retry %s", name, printable(r.String()), r.State, printable(r.String()))
}

func listTasks(ctx context.Context, env Env, s *state.Store, asJSON bool) error {
	ts, err := s.List(ctx)
	if err != nil {
		return err
	}
	if asJSON {
		if ts == nil {
			ts = []state.Task{}
		}
		return printJSON(env.Stdout, ts)
	}
	for _, t := range ts {
		// The position is among the tasks that wait; the others have "-".
		pos, state := "-", string(t.State)
		if t.Position > 0 {
			pos = strconv.Itoa(t.Position)
		}
		if t.Blocked() {
			state += " (blocked)"
		}
		fmt.Fprintf(env.Stdout, "%s\t%s\t%s\t%s\n", pos, t.Name, state, strings.ReplaceAll(printable(t.Title), "\t", " "))
	}
	// The planner's state, where the user looks:
	// on stderr, so that the list stays one task a line.
	p, err := s.PlannerState(ctx)
	if err != nil {
		return err
	}
	if line := plannerLine(p); line != "" {
		fmt.Fprintln(env.Stderr, line)
	}
	// The hold of every agent for the Claude account's usage, as the dispatcher last decided it.
	if q, err := quota.Read(s.Dir()); err != nil {
		fmt.Fprintf(env.Stderr, "usage: cannot read whether the agents are held: %v\n", err)
	} else if line := q.Line(time.Now()); line != "" {
		fmt.Fprintln(env.Stderr, line)
	}
	// The gate's stop commands that stop every pull request.
	stops, err := s.GateStopResults(ctx)
	if err != nil {
		return err
	}
	for _, r := range stops {
		if !r.OK {
			on := ""
			if r.MainSHA != "" {
				on = fmt.Sprintf("main %.7s, ", r.MainSHA)
			}
			fmt.Fprintf(env.Stderr, "gate: stop command %s stops every pull request: %s (%s%s)\n", printable(r.Name), printable(r.Reason), on, r.At.Local().Format(time.DateTime))
		}
	}
	return nil
}

// plannerLine says how the planner stands, in a line; "" before any run.
func plannerLine(p state.PlannerState) string {
	report, _, _ := strings.Cut(printable(p.Report), "\n")
	if report != "" {
		report = ": " + report
	}
	at := p.At.Format("2006-01-02 15:04Z")
	switch {
	case p.Failures >= state.MaxPlanFailures:
		return fmt.Sprintf("planner: stopped after %d failed runs in a row (%s); a change of goals.md starts it again%s", p.Failures, at, report)
	case p.Failures > 0:
		return fmt.Sprintf("planner: the last run failed (%d in a row, %s)%s", p.Failures, at, report)
	case p.Answer == state.PlanReached:
		return fmt.Sprintf("planner: the goals are reached (%s); it starts again when goals.md changes, a task is added, or a task ends%s", at, report)
	case p.Answer != "":
		return fmt.Sprintf("planner: %s (%s)%s", p.Answer, at, report)
	}
	return ""
}

// indent puts two spaces before each line of s.
func indent(s string) string {
	return "  " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n  ")
}

// showDeps says what a task waits for, and which of it will never come.
func showDeps(w io.Writer, t state.Task) {
	if len(t.DependsOn) == 0 {
		return
	}
	fmt.Fprintln(w, "depends on:")
	for _, d := range t.DependsOn {
		switch {
		case d.Lost && t.State == state.Waiting:
			fmt.Fprintf(w, "  %s\t%s: ended without a merge, so this task does not start until the dependency is removed (cage task depend %s --remove %s)\n", d.Name, d.State, t.Name, d.Name)
		default:
			fmt.Fprintf(w, "  %s\t%s\n", d.Name, d.State)
		}
	}
	if t.Blocked() {
		fmt.Fprintln(w, "blocked: not every dependency is merged")
	}
}

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// readBody reads the body file of cage task add. It reads one byte more than
// the store takes, so that a long file is refused and not cut.
func readBody(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, state.MaxBody+1))
	if err != nil {
		return "", err
	}
	return string(b), nil
}
