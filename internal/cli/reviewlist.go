package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/yagihash/cage/internal/state"
)

const reviewListUsage = "cage review list [--all] [--json] [--config agent.yaml] (in a project directory, the project's reviews without --config)"

// runReviewList is cage review list: the review queue, where the reviews are seen now that they are not
// tasks. The open reviews by default, with the head cage review gave up on.
func runReviewList(ctx context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "review", "cage review list", "usage: "+reviewListUsage)
	configPath := fs.String("config", "agent.yaml", "the agent configuration file (its data_dir holds the state store); in a project directory, without it, the project's")
	all := fs.Bool("all", false, "the ended reviews too")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := parseAll(fs, args); err != nil {
		return err
	}
	explicit := false
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "config" })
	s, err := openTaskStoreToRead(env, *configPath, explicit)
	if errors.Is(err, state.ErrNoStore) {
		// No store is no reviews: none was asked for yet.
		if *asJSON {
			return printJSON(env.Stdout, []state.PullReview{})
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	rows, err := s.Reviews().List(ctx, !*all)
	if err != nil {
		return err
	}
	if *asJSON {
		if rows == nil {
			rows = []state.PullReview{}
		}
		return printJSON(env.Stdout, rows)
	}
	for _, r := range rows {
		line := fmt.Sprintf("%s\t%s\t%s", printable(r.String()), r.Name, r.State)
		if r.GaveUpHead != "" {
			line += fmt.Sprintf("\tgave up on %.12s (cage review retry %s)", r.GaveUpHead, printable(r.String()))
		}
		fmt.Fprintln(env.Stdout, line)
	}
	return nil
}
