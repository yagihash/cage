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
	// Tasks reads the cage task of a pull request of repo, from its head
	// repository and branch: nil when the branch is not a task's. Nil Tasks
	// reads none.
	Tasks func(ctx context.Context, repo, headRepo, branch string) (*TaskState, error)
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
	// A pass reported before this start may no longer hold (the gate may
	// have stopped mid-round): withdraw every one before deciding again.
	if err := r.Withdraw(ctx); err != nil {
		return fmt.Errorf("gate: withdraw the passes reported before: %w", err)
	}
	t := time.NewTicker(r.Interval)
	defer t.Stop()
	for {
		err := r.Round(ctx)
		if err != nil && ctx.Err() == nil {
			r.Log.Warn("a round failed", "err", err)
		}
		var limit *RateLimitError
		if errors.As(err, &limit) {
			// Wait for the limit to reset rather than fail round after round.
			r.Log.Warn("waiting for GitHub's rate limit", "until", limit.Reset)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Until(limit.Reset)):
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// restarted is why a pass is withdrawn at start.
const restarted = "cage gate started again, and decides afresh"

// Withdraw sets every open pull request's passing gate check back to
// waiting, once, when the gate starts.
func (r *Runner) Withdraw(ctx context.Context) error {
	if r.DryRun {
		return nil
	}
	var errs []error
	for _, repo := range r.Repositories {
		pulls, err := r.GitHub.OpenPulls(ctx, repo)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo, err))
			continue
		}
		for _, n := range pulls {
			head, err := r.GitHub.Head(ctx, repo, n)
			if err == nil {
				var passed bool
				if passed, err = r.GitHub.Passed(ctx, repo, head); err == nil && passed {
					_, err = r.GitHub.Report(ctx, repo, head, Decision{Missing: []string{restarted}})
				}
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s#%d: %w", repo, n, err))
			}
		}
	}
	return errors.Join(errs...)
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
	if err == nil && r.Tasks != nil {
		// A task that cannot be read is not decided on: it does not pass.
		pr.Task, err = r.Tasks(ctx, repo, pr.HeadRepo, pr.HeadRef)
	}
	var d Decision
	if err == nil {
		d, err = r.Gate.Decide(ctx, pr, stops)
	}
	if err != nil {
		var limit *RateLimitError
		if errors.As(err, &limit) {
			return err
		}
		// What cannot be decided does not pass: a pass reported before
		// must not stand.
		return errors.Join(err, r.cannotDecide(ctx, repo, n, err))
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

// cannotDecide sets the head commit's check back to waiting.
func (r *Runner) cannotDecide(ctx context.Context, repo string, n int, why error) error {
	if r.DryRun {
		fmt.Fprintf(r.Out, "%s#%d cannot decide: %v\n", repo, n, why)
		return nil
	}
	head, err := r.GitHub.Head(ctx, repo, n)
	if err != nil || head == "" {
		return err
	}
	_, err = r.GitHub.Report(ctx, repo, head, Decision{Missing: []string{"cage gate could not decide: " + oneLine(why.Error())}})
	return err
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 200 {
		s = clip(s, 200)
	}
	return s
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
