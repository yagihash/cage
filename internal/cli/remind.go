package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/state"
)

const remindUsage = "usage: cage remind add TEXT (--when-ended TASK | --at TIME) | cage remind list [--json] | cage remind drop NUMBER   (each takes --config agent.yaml; in a project directory, the project's reminders without it)"

// runRemind is cage remind: what the operator wants to be told later, kept
// in the project's store until cage dispatch tells it (a reminder notice).
func runRemind(ctx context.Context, env Env, args []string) error {
	sub, rest := subcommand(args)
	switch sub {
	case "add", "list", "drop":
	default:
		// Without a subcommand, only the help is answered.
		if err := parseAll(newFlagSet(env, "remind", "cage remind", remindUsage), args); err != nil {
			return err
		}
		return errors.New(remindUsage)
	}
	fs := newFlagSet(env, "remind", "cage remind "+sub, remindUsage)
	configPath := fs.String("config", "agent.yaml", "the agent configuration file (its data_dir is where the reminders are kept); in a project directory, without it, the project's reminders")
	var whenEnded, at *string
	var asJSON *bool
	want := 1
	switch sub {
	case "add":
		whenEnded = fs.String("when-ended", "", "tell it when this task has ended, whether merged, closed or cancelled")
		at = fs.String("at", "", "tell it at this time: a time (RFC 3339), a date (2006-01-02, its start in local time), or how long from now (3h, 2d)")
	case "list":
		asJSON = fs.Bool("json", false, "print JSON")
		want = 0
	}
	pos, err := parseMixed(fs, rest)
	if err != nil {
		return err
	}
	if len(pos) != want {
		return errors.New(remindUsage)
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	open := openTaskStore
	var due time.Time
	var number int64
	switch sub {
	case "add":
		if given["when-ended"] == given["at"] {
			return errors.New("cage remind add needs one of --when-ended and --at")
		}
		if given["at"] {
			if due, err = parseAt(*at, time.Now()); err != nil {
				return err
			}
		} else if *whenEnded == "" {
			return errors.New("--when-ended is empty: give a task's name")
		}
	case "drop":
		if number, err = strconv.ParseInt(pos[0], 10, 64); err != nil {
			return fmt.Errorf("%q is not the number of a reminder (cage remind list shows them)", pos[0])
		}
	case "list":
		open = openTaskStoreToRead
	}
	s, err := open(env, *configPath, given["config"])
	if sub == "list" && errors.Is(err, state.ErrNoStore) {
		// No store is no reminders: nothing was added yet.
		if *asJSON {
			return printJSON(env.Stdout, []state.Reminder{})
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	switch sub {
	case "add":
		r, err := s.AddReminder(ctx, pos[0], *whenEnded, due)
		if err != nil {
			return notATask(ctx, s, *whenEnded, err)
		}
		printReminder(env.Stdout, r)
	case "list":
		rs, err := s.Reminders(ctx)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(env.Stdout, rs)
		}
		for _, r := range rs {
			printReminder(env.Stdout, r)
		}
	case "drop":
		if err := s.DropReminder(ctx, number); err != nil {
			if errors.Is(err, state.ErrNoReminder) {
				return fmt.Errorf("%w (it was told or dropped already, or never made; cage remind list shows those kept)", err)
			}
			return err
		}
		fmt.Fprintf(env.Stdout, "%d\tdropped\n", number)
	}
	return nil
}

// printReminder writes the reminder on a line: its number, when it is told,
// and its text.
func printReminder(w io.Writer, r state.Reminder) {
	when := "when " + r.Task + " has ended"
	if r.Task == "" {
		when = r.At.Local().Format(time.RFC3339)
	}
	fmt.Fprintf(w, "%d\t%s\t%s\n", r.Number, when, printable(r.Text))
}

// parseAt reads --at: a time (RFC 3339), a date (2006-01-02, its start in
// local time), or how long from now (3h, or 2d for days). It is after now.
func parseAt(v string, now time.Time) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		t, err = time.ParseInLocation(time.DateOnly, v, time.Local)
	}
	if err != nil {
		if n, ok := strings.CutSuffix(v, "d"); ok {
			var d int
			if d, err = strconv.Atoi(n); err == nil && d <= 100000 {
				t = now.AddDate(0, 0, d)
			}
		} else {
			var d time.Duration
			if d, err = time.ParseDuration(v); err == nil {
				t = now.Add(d)
			}
		}
	}
	if err != nil || t.IsZero() {
		return time.Time{}, fmt.Errorf("--at %q: give a time (RFC 3339), a date (2006-01-02), or how long from now (3h, 2d)", v)
	}
	if !t.After(now) {
		return time.Time{}, fmt.Errorf("--at %q is not after now (%s)", v, now.Local().Format(time.RFC3339))
	}
	return t, nil
}
