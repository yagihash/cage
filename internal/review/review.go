// Package review starts the reviewer agent on pull requests that wait for
// its review (ADR-029). It decides nothing about merging: the gate does.
package review

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/yagihash/cage/internal/gate"
)

// Reader reads pull requests (gate.GitHub).
type Reader interface {
	OpenPulls(ctx context.Context, repo string) ([]int, error)
	PullRequest(ctx context.Context, repo string, n int) (gate.PullRequest, error)
}

// Target is one review to make: pull request N of Repo at Head.
type Target struct {
	Repo string
	N    int
	Head string
}

func (t Target) String() string { return fmt.Sprintf("%s#%d@%.12s", t.Repo, t.N, t.Head) }

// Watcher finds pull requests that wait for the reviewer and starts it on
// them, one at a time.
type Watcher struct {
	GitHub       Reader
	Repositories []string
	// Reviewer is the reviewer App's login.
	Reviewer string
	// Launch runs the reviewer on t and returns when it has finished.
	Launch func(ctx context.Context, t Target) error
	// Attempts is how many times the reviewer is started on one head
	// commit that it leaves without a review. 0 means 2.
	Attempts int
	Interval time.Duration
	Log      *slog.Logger
	// DryRun prints what would be reviewed and starts nothing.
	DryRun bool
	Out    io.Writer

	tried map[Target]int
}

// Run does a round every Interval until ctx ends.
func (w *Watcher) Run(ctx context.Context) error {
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	for {
		if err := w.Round(ctx); err != nil && ctx.Err() == nil {
			w.Log.Warn("a round failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Round starts the reviewer on every pull request that waits for it, one
// after another.
func (w *Watcher) Round(ctx context.Context) error {
	if w.tried == nil {
		w.tried = map[Target]int{}
	}
	max := w.Attempts
	if max == 0 {
		max = 2
	}
	for _, repo := range w.Repositories {
		pulls, err := w.GitHub.OpenPulls(ctx, repo)
		if err != nil {
			return fmt.Errorf("%s: %w", repo, err)
		}
		for _, n := range pulls {
			if ctx.Err() != nil {
				return nil
			}
			pr, err := w.GitHub.PullRequest(ctx, repo, n)
			if err != nil {
				w.Log.Warn("cannot read", "repo", repo, "pr", n, "err", err)
				continue
			}
			t := Target{Repo: repo, N: n, Head: pr.HeadSHA}
			if !Waits(pr, w.Reviewer) {
				continue
			}
			if w.DryRun {
				fmt.Fprintf(w.Out, "%s waits for the reviewer\n", t)
				continue
			}
			if w.tried[t] >= max {
				continue // left without a review: wait for a new push
			}
			w.tried[t]++
			w.Log.Info("reviewing", "pr", t.String(), "attempt", w.tried[t])
			if err := w.Launch(ctx, t); err != nil {
				w.Log.Warn("the reviewer failed", "pr", t.String(), "err", err)
			}
		}
	}
	return nil
}

// Waits reports whether pr waits for the reviewer: not a draft, CI passed
// on its head, and no review of the reviewer's on its head.
func Waits(pr gate.PullRequest, reviewer string) bool {
	if pr.Draft || !pr.CIOK || pr.HeadSHA == "" {
		return false
	}
	for _, r := range pr.Reviews {
		if r.Login == reviewer && r.CommitID == pr.HeadSHA {
			return false
		}
	}
	return true
}
