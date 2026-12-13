package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/notice"
)

// noticePoll is how often cage notices --follow looks at the file.
var noticePoll = 500 * time.Millisecond

// runNotices is cage notices: what cage dispatch told the operator (a
// design question, a review that gave up, the planner's stop or its "goals
// reached"), one line each. With --follow it goes on, and prints each new
// one as it is written; started by the operator's Monitor, that is how a
// design question reaches the operator at once, not at its next look.
func runNotices(ctx context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "notices", "cage notices", "usage: cage notices [--follow] [--since DURATION]")
	follow := fs.Bool("follow", false, "keep running and print each new notice as it comes; without --since, only those that come after the start")
	since := fs.Duration("since", 0, "only the notices of the last DURATION (such as 2h); without --follow, the default is all that are kept")
	if err := parseAll(fs, args); err != nil {
		return err
	}
	if *since < 0 {
		return fmt.Errorf("--since must not be negative")
	}
	dir, err := env.Getwd()
	if err != nil {
		return err
	}
	w, err := config.Load(dir)
	if err != nil {
		return err
	}
	if err := layout.CheckRoot(); err != nil {
		return err
	}
	l, err := layout.For(w.Project.Name)
	if err != nil {
		return err
	}
	path := l.Notices()
	// Before the file is read, so that a notice written in between is
	// printed twice at worst, not lost.
	var f *notice.Follower
	if *follow {
		f = notice.Follow(path, false)
	}
	if !*follow || *since > 0 {
		var from time.Time
		if *since > 0 {
			from = time.Now().Add(-*since)
		}
		old, err := notice.Read(path, from)
		if err != nil {
			return err
		}
		for _, n := range old {
			fmt.Fprintln(env.Stdout, n.Line())
		}
	}
	if !*follow {
		return nil
	}
	tick := time.NewTicker(noticePoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil // stopped by a signal, as asked
		case <-tick.C:
		}
		got, err := f.Next()
		if err != nil {
			return err
		}
		for _, n := range got {
			fmt.Fprintln(env.Stdout, n.Line())
		}
	}
}
