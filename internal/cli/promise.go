package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/state"
)

const promiseUsage = "usage: cage promise add (TEXT | --body FILE) --kind policy|later [--goal GOAL]... [--decided DATE] (policy is how things are done, later is work put off until something else is done) | cage promise list [--all] [--json] (the open ones; with --all, the closed ones too) | cage promise show NUMBER | cage promise move NUMBER GOAL...|none (the goals it goes to now, in place of those it had) | cage promise link NUMBER TASK... | cage promise unlink NUMBER TASK... | cage promise close NUMBER --reason TEXT --user TEXT (both are needed; it is kept as a record)   (a goal may be one that is not made yet, but not one that has ended; each takes --config agent.yaml; in a project directory, the project's promises without it)"

// runPromise is cage promise: what the user decided that must outlive the
// goal it was said in, kept in the project's store. Like the goals, it is
// the operator's: an agent's sandbox does not reach the store, and nothing an
// agent is given tells of it.
func runPromise(ctx context.Context, env Env, args []string) error {
	sub, rest := subcommand(args)
	switch sub {
	case "add", "list", "show", "move", "link", "unlink", "close":
	default:
		// Without a subcommand, only the help is answered.
		if err := parseAll(newFlagSet(env, "promise", "cage promise", promiseUsage), args); err != nil {
			return err
		}
		return errors.New(promiseUsage)
	}
	fs := newFlagSet(env, "promise", "cage promise "+sub, promiseUsage)
	configPath := fs.String("config", "agent.yaml", "the agent configuration file (its data_dir is where the promises are kept); in a project directory, without it, the project's promises")
	var goals stringList
	body, kind, decided, reason, user := new(string), new(string), new(string), new(string), new(string)
	all, asJSON := new(bool), new(bool)
	switch sub {
	case "add":
		body = fs.String("body", "", "a file with what was decided, in place of TEXT")
		kind = fs.String("kind", "", "policy or later")
		decided = fs.String("decided", "", "the day the user decided it (2006-01-02), when it was not today")
		fs.Var(&goals, "goal", "a goal it goes to, made or not; may be given again")
	case "list":
		all = fs.Bool("all", false, "the closed ones too")
		asJSON = fs.Bool("json", false, "print JSON")
	case "close":
		reason = fs.String("reason", "", "why it ends")
		user = fs.String("user", "", "what the user said that ends it, in their words; cage writes it down as given, and cannot tell whether the user said it")
	}
	pos, err := parseMixed(fs, rest)
	if err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	least, most := 1, 1
	switch sub {
	case "add":
		least = 0
	case "list":
		least, most = 0, 0
	case "move", "link", "unlink":
		least, most = 2, len(pos)
	}
	if len(pos) < least || len(pos) > most {
		return errors.New(promiseUsage)
	}
	var number int64
	var text string
	switch sub {
	case "add":
		if (len(pos) == 1) == given["body"] {
			return errors.New("cage promise add needs what was decided: TEXT or --body FILE, one of them")
		}
		if given["body"] {
			if text, err = readBody(*body); err != nil {
				return err
			}
		} else {
			text = pos[0]
		}
		if !given["kind"] {
			return errors.New("cage promise add needs --kind policy or --kind later")
		}
		if given["decided"] && *decided == "" {
			return errors.New("--decided is empty: give a day (2006-01-02)")
		}
	case "list":
	default:
		if number, err = strconv.ParseInt(pos[0], 10, 64); err != nil {
			return fmt.Errorf("%q is not the number of a promise (cage promise list shows them)", pos[0])
		}
		if sub == "move" {
			goals = pos[1:]
		}
		if sub == "close" && (strings.TrimSpace(*reason) == "" || strings.TrimSpace(*user) == "") {
			return errors.New("cage promise close needs --reason (why it ends) and --user (what the user said)")
		}
	}
	// "none" alone is no goal, as cage goal assign and cage task add have it.
	if slices.Equal(goals, []string{state.GoalNone}) {
		goals = nil
	}
	open := openTaskStore
	if sub == "list" || sub == "show" {
		open = openTaskStoreToRead
	}
	s, err := open(env, *configPath, given["config"])
	if errors.Is(err, state.ErrNoStore) { // only list and show read: no store is no promises
		if sub == "show" {
			return fmt.Errorf("%d: %w", number, state.ErrNoPromise)
		}
		if *asJSON {
			return printJSON(env.Stdout, []state.Promise{})
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	var p state.Promise
	switch sub {
	case "list":
		ps, err := s.Promises(ctx, *all)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(env.Stdout, ps)
		}
		for _, p := range ps {
			printPromise(env.Stdout, p)
		}
		return nil
	case "show":
		if p, err = s.Promise(ctx, number); err != nil {
			return err
		}
		showPromise(env.Stdout, p)
		return nil
	case "add":
		p, err = s.AddPromise(ctx, state.PromiseKind(*kind), text, *decided, goals)
	case "move":
		p, err = s.MovePromise(ctx, number, goals)
	case "link":
		p, err = s.LinkPromise(ctx, number, pos[1:]...)
	case "unlink":
		p, err = s.UnlinkPromise(ctx, number, pos[1:]...)
	case "close":
		p, err = s.ClosePromise(ctx, number, *reason, *user)
	}
	if err != nil {
		return err
	}
	switch sub {
	case "link", "unlink":
		fmt.Fprintf(env.Stdout, "%d\t%d tasks linked\n", p.Number, len(p.Tasks))
		return nil
	case "close":
		fmt.Fprintf(env.Stdout, "%d\tclosed\n", p.Number)
		return nil
	}
	printPromise(env.Stdout, p)
	var notMade []string
	for _, g := range p.Goals {
		if g.State == state.GoalNotMade {
			notMade = append(notMade, g.Name)
		}
	}
	if len(notMade) > 0 {
		fmt.Fprintf(env.Stderr, "not made yet: %s. Check the spelling (cage goal list); cage goal add makes a goal when its turn comes\n", strings.Join(notMade, ", "))
	}
	return nil
}

// printPromise writes the promise on a line: its number, kind and day, where
// it goes, and the start of its text.
func printPromise(w io.Writer, p state.Promise) {
	var goals []string
	for _, g := range p.Goals {
		goals = append(goals, g.Name+" ("+goalState(g)+")")
	}
	to := "no goal"
	if len(goals) > 0 {
		to = strings.Join(goals, ", ")
	}
	closed := ""
	if p.Closed != nil {
		closed = "\tclosed " + p.Closed.At.Local().Format(time.DateOnly)
	}
	fmt.Fprintf(w, "%d\t%s\t%s\t%s%s\t%s\n", p.Number, p.Kind, p.DecidedOn, to, closed, promiseHead(p))
}

// goalState says how a goal of a promise stands. One not made has the day
// the promise was given it: an old one may be a name that changed.
func goalState(g state.PromiseGoal) string {
	if g.State == state.GoalNotMade {
		return "not made, given on " + g.At.Local().Format(time.DateOnly)
	}
	return string(g.State)
}

// promiseHead is the start of the promise's text: its first line, cut short.
func promiseHead(p state.Promise) string {
	const most = 80
	head, _, more := strings.Cut(p.Text, "\n")
	r := []rune(strings.TrimSpace(head))
	if len(r) > most {
		r, more = r[:most], true
	}
	head = strings.ReplaceAll(printable(string(r)), "\t", " ")
	if more {
		head += "..."
	}
	return head
}

// showPromise writes all there is of the promise.
func showPromise(w io.Writer, p state.Promise) {
	fmt.Fprintf(w, "number: %d\nkind: %s\ndecided: %s\n", p.Number, p.Kind, p.DecidedOn)
	if len(p.Goals) == 0 {
		fmt.Fprintln(w, "goals: none")
	} else {
		fmt.Fprintln(w, "goals:")
	}
	for _, g := range p.Goals {
		fmt.Fprintf(w, "  %s\t%s\n", g.Name, goalState(g))
	}
	if len(p.Tasks) > 0 {
		fmt.Fprintln(w, "tasks:")
	}
	for _, t := range p.Tasks {
		fmt.Fprintf(w, "  %s\t%s\t%s\n", t.Name, t.State, printable(t.Title))
	}
	if p.Closed != nil {
		fmt.Fprintf(w, "closed: %s\nreason:\n%s\nthe user's words, as given to cage:\n%s\n", p.Closed.At.Local().Format(time.DateTime), indent(printable(p.Closed.Reason)), indent(printable(p.Closed.User)))
	}
	fmt.Fprintf(w, "text:\n%s\n", indent(printable(p.Text)))
}

// heldGoal is the error of cage goal end for a goal that open promises go
// to: which they are, and what to do about each. There is no flag to end the
// goal all the same: that is how a promise was lost.
func heldGoal(e *state.GoalHeldError) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%v. For each, give the goals that take it now, without %s (cage promise move NUMBER GOAL...|none), or close it with what the user said (cage promise close NUMBER --reason TEXT --user TEXT); then end the goal:", e, e.Goal)
	for _, p := range e.Promises {
		b.WriteString("\n  ")
		var line strings.Builder
		printPromise(&line, p)
		b.WriteString(strings.TrimSuffix(line.String(), "\n"))
	}
	return errors.New(b.String())
}
