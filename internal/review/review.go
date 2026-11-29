// Package review starts the reviewer agent on pull requests that wait for
// its review (ADR-029). It decides nothing about merging: the gate does.
package review

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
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
	// Previous is the reviewer's latest verdict, if any: the next review
	// looks at what changed since it (ADR-031).
	Previous    Previous
	HasPrevious bool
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
	// started says whether the reviewer itself ran: a failure before it
	// (a fetch) is tried again next round without counting.
	Launch func(ctx context.Context, t Target) (started bool, err error)
	// Attempts is how many times the reviewer is started on one head
	// commit that it leaves without a review. 0 means 2.
	Attempts int
	// User is the user's login.
	User string
	// StopAfter is the safety catch (ADR-031): after the reviewer has
	// requested changes on that many head commits in a row, it is not
	// started again, and the pull request is handed to the user until the
	// user comments or reviews. 0 means 3.
	StopAfter int
	// HandOver posts, on t's head, a review starting with AskUserMarker
	// and asks the user for a review.
	HandOver func(ctx context.Context, t Target) error
	Interval time.Duration
	Log      *slog.Logger
	// DryRun prints what would be reviewed and starts nothing.
	DryRun bool
	Out    io.Writer

	tried map[Target]int
	// handed counts the hand-overs tried on each head: a stale read of the
	// timeline may not show the comment yet, so one that succeeded is not
	// repeated, and a failing one is tried Attempts times, as Launch is. A
	// new head is handed over anew.
	handed map[Target]int
}

// Run does a round every Interval until ctx ends.
func (w *Watcher) Run(ctx context.Context) error {
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	for {
		err := w.Round(ctx)
		if err != nil && ctx.Err() == nil {
			w.Log.Warn("a round failed", "err", err)
		}
		var limit *gate.RateLimitError
		if errors.As(err, &limit) {
			w.Log.Warn("waiting for GitHub's rate limit", "until", limit.Reset)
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

// Round starts the reviewer on every pull request that waits for it, one
// after another.
func (w *Watcher) Round(ctx context.Context) error {
	if w.tried == nil {
		w.tried = map[Target]int{}
	}
	if w.handed == nil {
		w.handed = map[Target]int{}
	}
	max := w.Attempts
	if max == 0 {
		max = 2
	}
	current := map[Target]bool{}
	unread := map[string]bool{} // repo#n whose pull request could not be read: keep its tries
	var errs []error
	for _, repo := range w.Repositories {
		pulls, err := w.GitHub.OpenPulls(ctx, repo)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo, err))
			continue
		}
		for _, n := range pulls {
			if ctx.Err() != nil {
				return nil
			}
			pr, err := w.GitHub.PullRequest(ctx, repo, n)
			var limit *gate.RateLimitError
			if errors.As(err, &limit) {
				return err
			}
			if err != nil {
				unread[fmt.Sprintf("%s#%d", repo, n)] = true
				w.Log.Warn("cannot read", "repo", repo, "pr", n, "err", err)
				continue
			}
			key := Target{Repo: repo, N: n, Head: pr.HeadSHA}
			current[key] = true
			t := key
			if !Waits(pr, w.Reviewer) {
				continue
			}
			progress := ProgressOf(pr, w.Reviewer, w.User)
			if progress.WaitsForUser {
				continue // the user's word starts the reviewer again
			}
			stopAfter := w.StopAfter
			if stopAfter == 0 {
				stopAfter = 3
			}
			if progress.Rounds >= stopAfter {
				if w.DryRun {
					fmt.Fprintf(w.Out, "%s goes to the user after %d rounds\n", t, progress.Rounds)
					continue
				}
				if w.HandOver == nil {
					continue
				}
				if w.handed[key] >= max {
					continue // done, or failed as often as it may: wait for a new push
				}
				w.handed[key]++
				w.Log.Warn("the review goes back and forth; handing it to the user", "pr", t.String(), "rounds", progress.Rounds)
				// A failed HandOver is tried again, so a second ask-user comment
				// can appear when Comment succeeded on GitHub but returned an
				// error (a 502 after the create). That is accepted and not
				// checked for: the hand-over reads the same either way, and
				// ProgressOf needs only one marker.
				if err := w.HandOver(ctx, t); err != nil {
					w.Log.Warn("cannot hand the pull request to the user", "pr", t.String(), "attempt", w.handed[key], "err", err)
				} else {
					w.handed[key] = max // handed over: never again on this head
				}
				continue
			}
			if w.DryRun {
				fmt.Fprintf(w.Out, "%s waits for the reviewer\n", t)
				continue
			}
			if w.tried[key] >= max {
				continue // left without a review: wait for a new push
			}
			t.Previous, t.HasPrevious = PreviousOf(pr, w.Reviewer)
			w.Log.Info("reviewing", "pr", t.String(), "attempt", w.tried[key]+1)
			started, err := w.Launch(ctx, t)
			if started {
				w.tried[key]++
			}
			if err != nil {
				w.Log.Warn("the review failed", "pr", t.String(), "started", started, "err", err)
			}
		}
	}
	// Forget the heads that are no longer any open pull request's.
	if len(errs) == 0 {
		for t := range w.tried {
			if !current[t] && !unread[fmt.Sprintf("%s#%d", t.Repo, t.N)] {
				delete(w.tried, t)
			}
		}
		for t := range w.handed {
			if !current[t] && !unread[fmt.Sprintf("%s#%d", t.Repo, t.N)] {
				delete(w.handed, t)
			}
		}
	}
	return errors.Join(errs...)
}

// Waits reports whether pr waits for the reviewer: open (a merged or
// closed pull request is not reviewed, and an unread state is not open),
// not a draft, CI passed
// on its head, and no verdict of the reviewer's (Approve or Request
// changes) on its head. A comment alone, or a review that was dismissed,
// is no verdict.
func Waits(pr gate.PullRequest, reviewer string) bool {
	if pr.State != gate.StateOpen || pr.Draft || !pr.CIOK || pr.HeadSHA == "" {
		return false
	}
	for _, r := range pr.Reviews {
		if strings.EqualFold(r.Login, reviewer) && r.CommitID == pr.HeadSHA && (r.State == "APPROVED" || r.State == "CHANGES_REQUESTED") {
			return false
		}
	}
	return true
}
