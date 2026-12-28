package cli

import (
	"bytes"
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
	"unicode"
	"unicode/utf16"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/dispatch"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/state"
	agentusage "github.com/yagihash/cage/internal/usage"
)

const taskUsage = "usage: cage task add TITLE [--body FILE] [--before NAME | --after NAME | --top] [--depends-on NAME]... [--goal GOAL|none --from ORIGIN[:REF]] (both are needed once the project has a goal: see cage goal; ORIGIN is follow-up, answer, split or other, REF the task or pull request it came from) | cage task list [--ended] [--since WHEN] [--grep TEXT] [--json] | cage task show NAME [--json] | cage task cancel NAME [--force] (a task that waits, or waits for a design decision; with --force, any task that has not ended: its developer is stopped and its pull requests are closed) | cage task move NAME (--before NAME | --after NAME | --top | --bottom) | cage task depend NAME (--on NAME | --remove NAME)... | cage task revise NAME [--title TITLE] [--body FILE] [--before NAME | --after NAME | --top] | cage task retry NAME (a task in review_stuck: the reviewer is started again on the heads cage review gave up on) | cage task extra NAME [--model MODEL | --off] (the task's developer runs beyond developer.parallel, until the task ends or --off; one task at a time; with --model, on that model instead of developer.model, from its next run) | cage task note NAME (TEXT | --body FILE | --drop) (what the developer of a task that has started is told when it is next woken, in place of a note not given yet; no developer is woken for it, so a task that merges first never gives it; --drop takes it back)   (each takes --config agent.yaml; in a project directory, the project's tasks without it)"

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

// openTaskStore opens the state store taskStoreConfig says, making it and
// upgrading its form as needed.
func openTaskStore(env Env, configPath string, explicit bool) (*state.Store, error) {
	c, err := taskStoreConfig(env, configPath, explicit)
	if err != nil {
		return nil, err
	}
	return openStore(c)
}

// openTaskStoreToRead opens the same store as openTaskStore to read it only:
// it makes nothing and upgrades nothing, as a cage up of an older cage may
// run on it, and the shell's completion reads it at a TAB. A project with
// no store yet is state.ErrNoStore.
func openTaskStoreToRead(env Env, configPath string, explicit bool) (*state.Store, error) {
	c, err := taskStoreConfig(env, configPath, explicit)
	if err != nil {
		return nil, err
	}
	return state.OpenReadOnly(c.StateDir())
}

// taskStoreConfig says which state store cage task is for. With --config, it is
// that agent.yaml's project's. Without, in a project directory, it is the
// project's, where cage up keeps it (its runtime data): the same
// store as the data_dir of the agent configuration cage up writes. Anywhere
// else, it is agent.yaml's in the current directory, as before.
func taskStoreConfig(env Env, configPath string, explicit bool) (agent.Config, error) {
	if !explicit {
		wd, err := env.Getwd()
		if err != nil {
			return agent.Config{}, err
		}
		_, err = os.Lstat(filepath.Join(wd, config.ProjectFile))
		switch {
		case err == nil:
			// Both here: which store is meant cannot be told, and a task put
			// in the other one would never be started.
			if _, err := os.Lstat(filepath.Join(wd, configPath)); err == nil {
				return agent.Config{}, fmt.Errorf("%s and %s are both here: give --config %s for its tasks, or move it away for the project's", config.ProjectFile, configPath, configPath)
			}
			w, err := config.Load(wd)
			if err != nil {
				return agent.Config{}, err
			}
			if err := layout.CheckRoot(); err != nil {
				return agent.Config{}, err
			}
			l, err := layout.For(w.Project.Name)
			if err != nil {
				return agent.Config{}, err
			}
			// Before the store is made in them; it makes state/ itself. One
			// that is not there yet is made with the store.
			for _, d := range []string{filepath.Dir(l.Base), l.Base} {
				if err := layout.CheckPrivateDir(d); err != nil && !errors.Is(err, os.ErrNotExist) {
					return agent.Config{}, err
				}
			}
			return agent.Config{DataDir: config.AgentDataDir(l)}, nil
		case !errors.Is(err, os.ErrNotExist):
			return agent.Config{}, err
		}
	}
	return loadAgentConfig(env, configPath)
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
	case "add", "list", "show", "cancel", "move", "depend", "revise", "retry", "extra", "note":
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
	drop := new(bool)
	if sub == "note" {
		body = fs.String("body", "", "a file with the note, in place of TEXT")
		drop = fs.Bool("drop", false, "take back the note that was not given yet")
	}
	goal, from := new(string), new(string)
	if sub == "add" {
		goal = fs.String("goal", "", "the goal the task is for (cage goal list), or \"none\"")
		from = fs.String("from", "", "where the task came from: follow-up, answer, split or other, and :REF, the task or the pull request it came from (split:00012-brave-otter, follow-up:#34)")
		fs.Var(&dependsOn, "depends-on", "a task this one waits for until it is merged (may be given again)")
	}
	if sub == "depend" {
		fs.Var(&on, "on", "a task to depend on (may be given again)")
		fs.Var(&remove, "remove", "a task to stop depending on (may be given again)")
	}
	if sub == "list" || sub == "show" {
		asJSON = fs.Bool("json", false, "print JSON")
	}
	var ended *bool
	var since, grep *string
	if sub == "list" {
		ended = fs.Bool("ended", false, "only the tasks that ended, the latest first")
		since = fs.String("since", "", "only the tasks updated since then: a date (2006-01-02), a time (RFC 3339), or how long ago (72h, 3d)")
		grep = fs.String("grep", "", "only the tasks whose title or body holds this text, in any case")
	}
	force := new(bool)
	if sub == "cancel" {
		force = fs.Bool("force", false, "cancel a task in any state that has not ended: stop its developer, close its open pull requests (its branches stay) and remove its worktree")
	}
	off, model := new(bool), new(string)
	if sub == "extra" {
		model = fs.String("model", "", "the model the task's developer runs on while the task holds the extra place, as claude's --model takes it, from its next run on (without it: developer.model of cage.yaml, also for a task that was given another)")
		off = fs.Bool("off", false, "take the extra place back from the task: it counts among developer.parallel again")
	}
	pos, err := parseMixed(fs, rest)
	if err != nil {
		return err
	}
	want := 1
	if sub == "list" {
		want = 0
	}
	if sub == "note" && *body == "" && !*drop {
		want = 2 // the note is an argument
	}
	if len(pos) != want {
		return errors.New(taskUsage)
	}
	if sub == "note" && *body != "" && *drop {
		return errors.New("cage task note takes one of TEXT, --body and --drop")
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "model" {
			return
		}
		if *off {
			err = errors.New("cage task extra takes one of --model and --off")
		} else if merr := state.CheckModel(*model); merr != nil {
			err = fmt.Errorf("--model: %w", merr)
		}
	})
	if err != nil {
		return err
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
	label := state.Label{Goal: *goal}
	if *from != "" {
		if label.Origin, label.OriginRef, err = state.ParseOrigin(*from); err != nil {
			return err
		}
	}
	explicit := false
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "config" })
	var filter taskFilter
	if sub == "list" {
		filter.Ended, filter.Grep = *ended, *grep
		if len(filter.Grep) > maxGrep {
			return fmt.Errorf("--grep is longer than %d bytes", maxGrep)
		}
		if *since != "" {
			if filter.Since, err = parseSince(*since, time.Now()); err != nil {
				return err
			}
		}
	}
	// In the planner's sandbox, the store is out of reach: its proxy
	// answers show and list, and nothing else is done there.
	if u := os.Getenv(agent.TaskProxyEnv); u != "" && !explicit {
		if sub != "list" && sub != "show" {
			return fmt.Errorf("in the planner's sandbox, cage task %s is not run: cage task show and cage task list read the tasks", sub)
		}
		name := ""
		if sub == "show" {
			name = pos[0]
		}
		return remoteTasks(ctx, env.Stdout, u, name, *asJSON, filter)
	}
	var text string
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "body" && *body == "" {
			err = errors.New("--body is empty: give a file (an empty file for an empty body)")
		}
	})
	if err != nil {
		return err
	}
	if body != nil && *body != "" {
		if text, err = readBody(*body); err != nil {
			return err
		}
	}
	open := openTaskStore
	if sub == "list" || sub == "show" {
		open = openTaskStoreToRead
	}
	s, err := open(env, *configPath, explicit)
	if errors.Is(err, state.ErrNoStore) {
		// No store is no tasks: nothing was added yet.
		switch {
		case sub == "show":
			return fmt.Errorf("%s: %w", pos[0], state.ErrNotFound)
		case *asJSON:
			return printJSON(env.Stdout, []state.Task{})
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	switch sub {
	case "add":
		t, err := s.AddFor(ctx, pos[0], text, place, dependsOn, label)
		if errors.Is(err, state.ErrLabel) {
			gs, _ := s.Goals(ctx)
			return fmt.Errorf("%w: give --goal (%s or %s) and --from (follow-up, answer, split or other)", err, strings.Join(state.OpenGoals(gs), ", "), state.GoalNone)
		}
		if err != nil {
			return err
		}
		fmt.Fprintln(env.Stdout, t.Name)
	case "list":
		return listTasks(ctx, env.Stdout, env.Stderr, s, *asJSON, filter, true)
	case "show":
		return showTask(ctx, env.Stdout, env.Stderr, s, pos[0], *asJSON, agentusage.Path(s.Dir()))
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
	case "extra":
		// The dispatcher reads it at its next round.
		if *off {
			if err := s.TakeExtra(ctx, pos[0]); err != nil {
				return notATask(ctx, s, pos[0], err)
			}
			fmt.Fprintf(env.Stdout, "%s\tno longer in the extra place\n", pos[0])
			break
		}
		if err := s.GiveExtra(ctx, pos[0], *model); err != nil {
			if errors.Is(err, state.ErrExtraTaken) {
				return fmt.Errorf("%w (one task at a time; cage task extra NAME --off takes it back)", err)
			}
			return notATask(ctx, s, pos[0], err)
		}
		on := ""
		if *model != "" {
			on = ", on the model " + *model + " from its developer's next run"
		}
		fmt.Fprintf(env.Stdout, "%s\tin the extra place until it ends%s\n", pos[0], on)
	case "note":
		if *drop {
			if _, err := s.TakeNote(ctx, pos[0]); err != nil {
				return notATask(ctx, s, pos[0], err)
			}
			fmt.Fprintf(env.Stdout, "%s\tthe note is taken back\n", pos[0])
			break
		}
		if len(pos) == 2 {
			text = pos[1]
		}
		if err := s.SetNote(ctx, pos[0], text); err != nil {
			if t, gerr := s.Get(ctx, pos[0]); errors.Is(err, state.ErrNotUnderWay) && gerr == nil && !t.State.Ended() {
				return fmt.Errorf("%w (its text can still be rewritten: cage task revise %s --body FILE)", err, pos[0])
			}
			return notATask(ctx, s, pos[0], err)
		}
		fmt.Fprintf(env.Stdout, "%s\tthe developer is given the note when it is next woken\n", pos[0])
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

// showTask writes what cage task show says of the task name: as the
// operator sees it, and as the planner does through its proxy. usagePath is
// the usage file the compactions are read from; "" leaves them out.
func showTask(ctx context.Context, w, errw io.Writer, s *state.Store, name string, asJSON bool, usagePath string) error {
	t, err := s.Get(ctx, name)
	if err != nil {
		return notATask(ctx, s, name, err)
	}
	if asJSON {
		return printJSON(w, t)
	}
	fmt.Fprintf(w, "name: %s\nstate: %s\n", t.Name, t.State)
	fmt.Fprintf(w, "title: %s\n", printable(t.Title))
	if t.Position > 0 {
		fmt.Fprintf(w, "position: %d\n", t.Position)
	}
	fmt.Fprintf(w, "created: %s\nupdated: %s\n",
		t.CreatedAt.Format("2006-01-02 15:04:05Z"), t.UpdatedAt.Format("2006-01-02 15:04:05Z"))
	if usagePath != "" {
		showCompactions(w, errw, usagePath, t.Name)
	}
	if t.Goal != "" {
		fmt.Fprintf(w, "goal: %s\n", t.Goal)
	}
	if t.Origin != "" {
		ref := ""
		if t.OriginRef != "" {
			ref = " (" + printable(t.OriginRef) + ")"
		}
		fmt.Fprintf(w, "from: %s%s\n", t.Origin, ref)
	}
	if t.Extra {
		fmt.Fprintf(w, "extra: its developer runs beyond developer.parallel until the task ends (cage task extra %s --off takes the place back)\n", t.Name)
		if t.ExtraModel != "" {
			fmt.Fprintf(w, "model: %s, for the developer's runs that start while the task is in the extra place\n", printable(t.ExtraModel))
		}
		// The operator's to know and to end, as in the list: not the
		// planner's, which has no usagePath.
		if usagePath != "" {
			if q, err := quota.Read(s.Dir()); err != nil {
				fmt.Fprintf(errw, "usage: cannot read whether the task is held: %v\n", err)
			} else if h, held := q.HeldModel(t.ExtraModel, time.Now()); held {
				fmt.Fprintf(w, "usage: %s\n", printable(h.Line(t.Name)))
			}
		}
	}
	showDeps(w, t)
	for _, n := range slices.Sorted(maps.Keys(t.CIHeads)) {
		if t.State != state.Running && t.State != state.PROpen {
			break // the heads stay after a task ends
		}
		fmt.Fprintf(w, "waits for CI on #%d: %s (since %s)\n", n, t.CIHeads[n], t.CISince.Format("2006-01-02 15:04:05Z"))
	}
	if t.State == state.ReviewStuck {
		for _, b := range slices.Sorted(maps.Keys(t.ReadyHeads)) {
			fmt.Fprintf(w, "ready head of #%d: %s\n", b, t.ReadyHeads[b])
		}
		fmt.Fprintf(w, "cage review gave up on one of them (cage task retry %s starts the reviewer on it again)\n", t.Name)
	}
	if timers, err := s.TaskTimers(ctx, t.Name); err != nil {
		fmt.Fprintf(errw, "cannot read the timers of the task: %v\n", err)
	} else {
		for _, tm := range timers {
			if tm.Kind == dispatch.KindWake && t.State != state.Running && t.State != state.PROpen {
				continue // the task has ended: the timer goes at its time
			}
			if tm.Kind == dispatch.KindWake {
				// The developer ended to wait: it holds no developer place.
				fmt.Fprintf(w, "waits until %s, then the developer is woken (or earlier by a push or a request for changes): %s\n", tm.Due.Format("2006-01-02 15:04:05Z"), printable(dispatch.WaitReason(tm)))
				continue
			}
			fmt.Fprintf(w, "next %s: %s", tm.Kind, tm.Due.Format("2006-01-02 15:04:05Z"))
			if tm.N > 0 {
				fmt.Fprintf(w, " (fired %d times)", tm.N)
			}
			fmt.Fprintln(w)
		}
	}
	if t.State == state.DesignQuestion && t.Question != "" {
		fmt.Fprintf(w, "question:\n%s\n", indent(printable(t.Question)))
	}
	// The planner is shown it too: it reads the body here, and must not
	// plan on what the note corrects.
	if t.Note != "" {
		when := "given when it is next woken, and it is not woken for this"
		if t.State == state.DesignQuestion {
			when = "cage task revise drops it: put what still holds in the new body"
		}
		fmt.Fprintf(w, "note for the developer, not given yet (%s):\n%s\n", when, indent(printable(t.Note)))
	}
	if t.Body != "" {
		fmt.Fprintf(w, "\n%s\n", strings.TrimRight(printable(t.Body), "\n"))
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

// taskFilter picks the tasks cage task list shows. The zero filter picks
// all of them, in the order of the queue.
type taskFilter struct {
	// Ended picks the tasks that ended, the latest first (by when they
	// were last updated, which for an ended task is when it ended).
	Ended bool
	// Since picks the tasks updated at or after it, when it is set.
	Since time.Time
	// Grep picks the tasks whose title or body holds it, in any case.
	Grep string
}

// maxGrep bounds --grep: it is a few words, not a text.
const maxGrep = 200

func (f taskFilter) pick(ts []state.Task) []state.Task {
	grep := strings.ToLower(f.Grep)
	out := []state.Task{}
	for _, t := range ts {
		if f.Ended && !t.State.Ended() {
			continue
		}
		if !f.Since.IsZero() && t.UpdatedAt.Before(f.Since) {
			continue
		}
		if grep != "" && !strings.Contains(strings.ToLower(t.Title), grep) && !strings.Contains(strings.ToLower(t.Body), grep) {
			continue
		}
		out = append(out, t)
	}
	if f.Ended {
		slices.SortFunc(out, latestFirst)
	}
	return out
}

// latestFirst orders tasks by when they were last updated, the latest
// first; of two updated in the same second, the later added first.
func latestFirst(a, b state.Task) int {
	if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
		return c
	}
	return b.Number - a.Number
}

// parseSince reads --since: a date (2006-01-02, UTC), a time (RFC 3339),
// or how long ago (72h, or 3d for days).
func parseSince(v string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	if n, ok := strings.CutSuffix(v, "d"); ok {
		if d, err := strconv.Atoi(n); err == nil && d >= 0 && d <= 100000 {
			return now.AddDate(0, 0, -d), nil
		}
	}
	if d, err := time.ParseDuration(v); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("--since %q: give a date (2006-01-02), a time (RFC 3339), or how long ago (72h, 3d)", v)
}

// listTasks writes what cage task list says of the tasks f picks, one
// a line or as JSON. With extras, it says on errw how the planner, the
// agents' hold and the gate's stop commands stand, as the operator sees
// it; the planner, which reads the list through its proxy, is not told.
func listTasks(ctx context.Context, w, errw io.Writer, s *state.Store, asJSON bool, f taskFilter, extras bool) error {
	ts, err := s.List(ctx)
	if err != nil {
		return err
	}
	all := ts
	ts = f.pick(ts)
	if asJSON {
		return printJSON(w, ts)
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
		if t.ExtraModel != "" {
			state += " (extra: " + printable(t.ExtraModel) + ")"
		} else if t.Extra {
			state += " (extra)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", pos, t.Name, state, strings.ReplaceAll(printable(t.Title), "\t", " "))
	}
	if !extras {
		return nil
	}
	// The planner's state, where the user looks:
	// on stderr, so that the list stays one task a line.
	p, err := s.PlannerState(ctx)
	if err != nil {
		return err
	}
	if line := plannerLine(p); line != "" {
		fmt.Fprintln(errw, line)
	}
	// The hold of every agent for the Claude account's usage, as the dispatcher last decided it.
	if q, err := quota.Read(s.Dir()); err != nil {
		fmt.Fprintf(errw, "usage: cannot read whether the agents are held: %v\n", err)
	} else {
		if line := q.Line(time.Now()); line != "" {
			fmt.Fprintln(errw, line)
		}
		// And of the task in the extra place, for its model's own limit.
		for _, t := range all {
			if h, held := q.HeldModel(t.ExtraModel, time.Now()); held {
				fmt.Fprintf(errw, "usage: %s\n", printable(h.Line(t.Name)))
			}
		}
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
			fmt.Fprintf(errw, "gate: stop command %s stops every pull request: %s (%s%s)\n", printable(r.Name), printable(r.Reason), on, r.At.Local().Format(time.DateTime))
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

// printJSON writes v as JSON, with nothing in it that drives a terminal:
// encoding/json escapes the control characters below U+0020 only, and the
// strings hold what agents and GitHub users wrote. The value a reader of the
// JSON gets is the same.
func printJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	var out strings.Builder
	for _, r := range buf.String() {
		if r == '\n' || !unicode.In(r, unicode.Cc, unicode.Cf) {
			out.WriteRune(r)
			continue
		}
		for _, u := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&out, `\u%04x`, u)
		}
	}
	_, err := io.WriteString(w, out.String())
	return err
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
