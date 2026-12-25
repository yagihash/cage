package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/yagihash/cage/internal/config"
	"github.com/yagihash/cage/internal/layout"
	agentusage "github.com/yagihash/cage/internal/usage"
)

// keepUsage appends what the run whose output is at out used to the usage
// file of the state directory dir. The run is done either way: a failure
// is logged, and only for a run that ended well (ok), since a run that
// failed may have left no result.
func keepUsage(log *slog.Logger, dir, out string, r agentusage.Record, ok bool) {
	err := agentusage.Keep(dir, out, r, time.Now())
	if err != nil && ok && log != nil {
		log.Warn("cannot keep the run's usage", "role", r.Role, "task", r.Task, "err", err)
	}
}

const usageUsage = "usage: cage usage [--since DURATION]"

// runUsage is cage usage: the tokens and the cost of the agents' runs, as
// each run kept them when it ended, summed by role and by task.
func runUsage(_ context.Context, env Env, args []string) error {
	fs := newFlagSet(env, "usage", "cage usage", usageUsage)
	since := fs.Duration("since", 0, "only the runs that ended in the last DURATION (such as 24h); the default is all that are kept")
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
	var from time.Time
	if *since > 0 {
		from = time.Now().Add(-*since)
	}
	recs, bad, err := agentusage.Read(l.Usage(), from)
	if err != nil {
		return err
	}
	if bad > 0 {
		fmt.Fprintf(env.Stderr, "usage: %d lines of %s are not records; left out\n", bad, l.Usage())
	}
	printUsage(env.Stdout, recs)
	return nil
}

// printUsage prints the total of recs, then their sums by role and by task.
func printUsage(w io.Writer, recs []agentusage.Record) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "\tRUNS\tINPUT\tCACHE WRITE\tCACHE READ\tOUTPUT\tCOST USD\tCOMPACTIONS\t")
	row := func(s agentusage.Sum) {
		// The key comes from the file: no control character reaches the terminal.
		key := strings.ReplaceAll(printable(s.Key), "\t", " ")
		compactions := "-" // no run of it told
		if s.Counted > 0 {
			compactions = strconv.Itoa(s.Compactions)
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t%.2f\t%s\t\n", key, s.Runs,
			count(s.Input), count(s.CacheCreation), count(s.CacheRead), count(s.Output), s.CostUSD, compactions)
	}
	total := agentusage.Total(recs)
	total.Key = "total"
	row(total)
	fmt.Fprintln(tw, "by role\t\t\t\t\t\t\t\t")
	for _, s := range agentusage.By(recs, func(r agentusage.Record) string { return r.Role }) {
		row(s)
	}
	fmt.Fprintln(tw, "by task\t\t\t\t\t\t\t\t")
	for _, s := range agentusage.By(recs, func(r agentusage.Record) string { return r.Task }) {
		row(s)
	}
	tw.Flush()
}

// showCompactions prints how often the sessions of the task's developer were
// compacted, by the usage file at path; nothing when no run told.
func showCompactions(w, errw io.Writer, path, task string) {
	recs, _, err := agentusage.Read(path, time.Time{})
	if err != nil {
		fmt.Fprintf(errw, "cannot read what the task's runs used: %v\n", err)
		return
	}
	s := agentusage.Total(slices.DeleteFunc(recs, func(r agentusage.Record) bool {
		return r.Role != "developer" || r.Task != task
	}))
	if s.Counted > 0 {
		fmt.Fprintf(w, "compactions: %d in %d of the developer's runs\n", s.Compactions, s.Counted)
	}
}

// count is n (not negative: agentusage.FromOutput checks) with a thousands separator.
func count(n int64) string {
	s := strconv.FormatInt(n, 10)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}
