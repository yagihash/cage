package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/layout"
	"github.com/yagihash/cage/internal/notice"
)

// noticePoll is how often cage notices --follow looks at the file.
var noticePoll = 500 * time.Millisecond

// noticeSettle is how long cage notices --next waits after the first notice
// it sees, to print the ones that follow it in the same call.
var noticeSettle = 300 * time.Millisecond

// runNotices is cage notices: what cage told the operator (from dispatch:
// a design question, a review that gave up, the planner's stop or its
// "goals reached", a reminder of cage remind, a promise that nothing carries on; from the gate and cage review: a pull request that waits
// for the user's review), one line each. With --follow it goes on, and prints each new
// one as it is written; --next waits for one notice and exits, which is
// how the operator's background command wakes its session when a design
// question comes, at once and not at its next look.
func runNotices(ctx context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "notices", "cage notices", "usage: cage notices [--follow | --next [--after CURSOR]] [--since DURATION]")
	follow := fs.Bool("follow", false, "keep running and print each new notice as it comes; without --since, only those that come after the start")
	next := fs.Bool("next", false, "wait for the next notice, print it (with those that come at once after it) and exit; each line starts with its cursor in brackets. Started with Bash's run_in_background, it wakes the session when a notice comes")
	after := fs.String("after", "", "with --next: the cursor of the last notice you saw; the notices after it are printed at once if there are any, and none is lost or printed twice. Without it, only a notice written after the start counts")
	since := fs.Duration("since", 0, "only the notices of the last DURATION (such as 2h); without --follow, the default is all that are kept")
	if err := parseAll(fs, args); err != nil {
		return err
	}
	if *since < 0 {
		return fmt.Errorf("--since must not be negative")
	}
	if *next && (*follow || *since > 0) {
		return fmt.Errorf("--next does not go with --follow or --since")
	}
	// An empty value is a mistake, not "no cursor": with none, the notices
	// that came while the operator was busy would be skipped without a word.
	var haveAfter bool
	fs.Visit(func(f *flag.Flag) { haveAfter = haveAfter || f.Name == "after" })
	if haveAfter && !*next {
		return fmt.Errorf("--after needs --next")
	}
	var cur notice.Cursor
	if haveAfter {
		c, err := notice.ParseCursor(*after)
		if err != nil {
			return err
		}
		cur = c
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
	if *next {
		return waitNext(ctx, env, path, haveAfter, cur)
	}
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

// waitNext is cage notices --next: it prints the notices after cur and
// returns; when there are none, it waits for the first, then a moment more
// for those written with it. Without --after, cur is the newest notice at
// the start. It waits whether or not cage up runs, and stops quietly on a
// signal. Each line has its cursor, so that the next call can take up where
// this one ended.
func waitNext(ctx context.Context, env Env, path string, haveCursor bool, cur notice.Cursor) error {
	if !haveCursor {
		c, err := notice.Last(path)
		if err != nil {
			return err
		}
		cur = c
	}
	tick := time.NewTicker(noticePoll)
	defer tick.Stop()
	var seen string
	for {
		// The files are read only when they changed: the command may wait
		// for days.
		if sig := fileSig(path) + fileSig(path+".1"); sig != seen {
			seen = sig
		} else {
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
			}
			continue
		}
		ns, err := notice.Read(path, time.Time{})
		if err != nil {
			return err
		}
		if got := notice.After(notice.Stamp(ns), cur); len(got) > 0 {
			// The first of a burst is not alone: a moment later, the rest.
			select {
			case <-ctx.Done():
			case <-time.After(noticeSettle):
				// If the second read fails, those already found are printed.
				if ns, err := notice.Read(path, time.Time{}); err == nil {
					got = notice.After(notice.Stamp(ns), cur)
				}
			}
			for _, s := range got {
				fmt.Fprintf(env.Stdout, "[%s] %s\n", s.Cursor, s.Line())
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// fileSig is a word that changes when the file at path is written, rotated
// or removed.
func fileSig(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return "-"
	}
	return fmt.Sprintf("%d/%d/%v", fi.Size(), fi.ModTime().UnixNano(), fi.Sys())
}
