package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
)

// Runner watches open pull requests and reports the gate's check on each
// (cage gate).
type Runner struct {
	Gate         *Gate
	GitHub       *GitHub
	Repositories []string
	// Stops are the sources of stop signals, asked once a round.
	Stops []StopSource
	// Interval is the time between rounds.
	Interval time.Duration
	Log      *slog.Logger
	// DryRun prints the decisions to Out instead of reporting them.
	DryRun bool
	Out    io.Writer
}

// Run does rounds until ctx is done. A round that fails is logged, and the
// next one tries again: a check is only ever set from a full read.
func (r *Runner) Run(ctx context.Context) error {
	if r.Interval <= 0 {
		return errors.New("gate: the interval must be positive")
	}
	t := time.NewTicker(r.Interval)
	defer t.Stop()
	for {
		if err := r.Round(ctx); err != nil && ctx.Err() == nil {
			r.Log.Warn("a round failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Round decides on every open pull request of every repository once.
func (r *Runner) Round(ctx context.Context) error {
	stops := Stops(ctx, r.Stops...)
	for _, st := range stops {
		r.Log.Info("stopped", "source", st.Source, "reason", st.Reason)
	}
	var errs []error
	for _, repo := range r.Repositories {
		pulls, err := r.GitHub.OpenPulls(ctx, repo)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo, err))
			continue
		}
		for _, n := range pulls {
			if err := r.one(ctx, repo, n, stops); err != nil {
				errs = append(errs, fmt.Errorf("%s#%d: %w", repo, n, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (r *Runner) one(ctx context.Context, repo string, n int, stops []Stop) error {
	pr, err := r.GitHub.PullRequest(ctx, repo, n)
	if errors.Is(err, errMoved) {
		return nil // read again next round
	}
	if err != nil {
		return err
	}
	d, err := r.Gate.Decide(ctx, pr, stops)
	if err != nil {
		return err
	}
	if r.DryRun {
		state := "waiting"
		if d.Pass {
			state = "pass"
		}
		fmt.Fprintf(r.Out, "%s#%d %s %s", repo, n, short(pr.HeadSHA), state)
		if len(d.Missing) > 0 {
			fmt.Fprintf(r.Out, ": %s", strings.Join(d.Missing, "; "))
		}
		fmt.Fprintln(r.Out)
		return nil
	}
	changed, err := r.GitHub.Report(ctx, repo, pr.HeadSHA, d)
	if err != nil {
		return err
	}
	if changed {
		r.Log.Info("reported", "repo", repo, "pr", n, "head", short(pr.HeadSHA), "pass", d.Pass, "missing", d.Missing)
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
