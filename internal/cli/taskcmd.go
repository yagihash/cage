package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/task"
)

const taskUsage = "usage: cage task add TITLE [--body FILE] | cage task list [--json] | cage task show NAME [--json] | cage task cancel NAME   (each takes --config agent.yaml)"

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

// openStore opens the task store of the project c is for (ADR-036).
func openStore(c agent.Config) (*task.Store, error) {
	return task.Open(c.StateDir(), c.TaskClaims())
}

// parseMixed parses flags and positional arguments in any order, as
// "cage task add TITLE --body FILE" has them.
func parseMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// runTask is cage task: the user's way to read and write the tasks. It
// works while nothing else runs (ADR-033, ADR-036).
func runTask(ctx context.Context, env Env, args []string) error {
	sub, rest := subcommand(args)
	switch sub {
	case "add", "list", "show", "cancel":
	default:
		// Without a subcommand, only the help is answered.
		if err := parseAll(newFlagSet(env, "task", "cage task", taskUsage), args); err != nil {
			return err
		}
		return errors.New(taskUsage)
	}
	fs := newFlagSet(env, "task", "cage task "+sub, taskUsage)
	configPath := fs.String("config", "agent.yaml", "the agent configuration file (its data_dir is where the tasks are kept)")
	var body *string
	var asJSON *bool
	if sub == "add" {
		body = fs.String("body", "", "a file with the task's text")
	}
	if sub == "list" || sub == "show" {
		asJSON = fs.Bool("json", false, "print JSON")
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
	c, err := loadAgentConfig(env, *configPath)
	if err != nil {
		return err
	}
	var text string
	if sub == "add" && *body != "" {
		if text, err = readBody(*body); err != nil {
			return err
		}
	}
	s, err := openStore(c)
	if err != nil {
		return err
	}
	defer s.Close()
	switch sub {
	case "add":
		t, err := s.Add(ctx, pos[0], text)
		if err != nil {
			return err
		}
		fmt.Fprintln(env.Stdout, t.Name)
	case "list":
		return listTasks(ctx, env, s, *asJSON)
	case "show":
		t, err := s.Get(ctx, pos[0])
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(env.Stdout, t)
		}
		fmt.Fprintf(env.Stdout, "name: %s\nstate: %s\ntitle: %s\ncreated: %s\nupdated: %s\n", t.Name, t.State, printable(t.Title),
			t.CreatedAt.Format("2006-01-02 15:04:05Z"), t.UpdatedAt.Format("2006-01-02 15:04:05Z"))
		if t.Body != "" {
			fmt.Fprintf(env.Stdout, "\n%s\n", strings.TrimRight(printable(t.Body), "\n"))
		}
	case "cancel":
		if err := s.Cancel(ctx, pos[0]); err != nil {
			return err
		}
		fmt.Fprintf(env.Stdout, "%s\tcancelled\n", pos[0])
	}
	return nil
}

func listTasks(ctx context.Context, env Env, s *task.Store, asJSON bool) error {
	ts, err := s.List(ctx)
	if err != nil {
		return err
	}
	if asJSON {
		if ts == nil {
			ts = []task.Task{}
		}
		return printJSON(env.Stdout, ts)
	}
	for _, t := range ts {
		fmt.Fprintf(env.Stdout, "%s\t%s\t%s\n", t.Name, t.State, strings.ReplaceAll(printable(t.Title), "\t", " "))
	}
	return nil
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
	b, err := io.ReadAll(io.LimitReader(f, task.MaxBody+1))
	if err != nil {
		return "", err
	}
	return string(b), nil
}
