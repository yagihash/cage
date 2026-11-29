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

// Target is one review to make: pull request N of Repo at Head. Audit
// says the auditor is to decide instead (ADR-031).
type Target struct {
	Repo  string
	N     int
	Head  string
	Audit bool
	// Author is the pull request's author.
	Author string
}

func (t Target) String() string {
	s := fmt.Sprintf("%s#%d@%.12s", t.Repo, t.N, t.Head)
	if t.Audit {
		s += " (audit)"
	}
	return s
}

// Watcher finds pull requests that wait for the reviewer and starts it on
// them, one at a time.
type Watcher struct {
	GitHub       Reader
	Repositories []string
	// Reviewer is the reviewer App's login.
	Reviewer string
	// Mark posts the audit marker on t's head before the auditor starts
	// (ADR-031). If it fails, the auditor does not start.
	Mark func(ctx context.Context, t Target) error
	// Ask asks the user for a review of t, after the marker. Its failure
	// stops nothing: the marker already makes the user decide.
	Ask func(ctx context.Context, t Target) error
	// User is the user's login: a pull request of the user's own is not
	// asked about (GitHub refuses a review request to the author).
	User string
	// Launch runs the reviewer on t and returns when it has finished.
	// started says whether the reviewer itself ran: a failure before it
	// (a fetch) is tried again next round without counting.
	Launch func(ctx context.Context, t Target) (started bool, err error)
	// Attempts is how many times the reviewer is started on one head
	// commit that it leaves without a review. 0 means 2.
	Attempts int
	// AuditAfter is how many head commits in a row the reviewer may
	// request changes on, since the last audit, before the auditor is
	// started instead (ADR-031). 0 means 3.
	AuditAfter int
	Interval   time.Duration
	Log        *slog.Logger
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
			if gate.Audited(pr.Reviews, w.Reviewer) {
				// The user decides from here (ADR-031): neither the reviewer
				// nor the auditor is started again.
				current[Target{Repo: repo, N: n, Head: pr.HeadSHA}] = true
				continue
			}
			if !Waits(pr, w.Reviewer) {
				current[Target{Repo: repo, N: n, Head: pr.HeadSHA}] = true
				continue
			}
			after := w.AuditAfter
			if after == 0 {
				after = 3
			}
			t := Target{Repo: repo, N: n, Head: pr.HeadSHA, Audit: Rounds(pr, w.Reviewer) >= after, Author: pr.Author}
			current[t] = true
			if t.Audit {
				// The marker first: from here the user decides, whatever the
				// auditor posts, and the auditor runs once (ADR-031).
				if w.DryRun {
					fmt.Fprintf(w.Out, "%s goes to the auditor\n", t)
					continue
				}
				if err := w.Mark(ctx, t); err != nil {
					w.Log.Warn("cannot mark the pull request as audited", "pr", t.String(), "err", err)
					continue
				}
				if w.Ask != nil && !strings.EqualFold(t.Author, w.User) {
					if err := w.Ask(ctx, t); err != nil {
						w.Log.Warn("cannot ask the user for a review; the auditor still runs", "pr", t.String(), "err", err)
					}
				}
				w.Log.Info("auditing", "pr", t.String())
				if _, err := w.Launch(ctx, t); err != nil {
					w.Log.Warn("the audit failed; the user decides", "pr", t.String(), "err", err)
				}
				continue
			}
			if w.DryRun {
				fmt.Fprintf(w.Out, "%s waits for the reviewer\n", t)
				continue
			}
			if w.tried[t] >= max {
				continue // left without a review: wait for a new push
			}
			w.Log.Info("reviewing", "pr", t.String(), "attempt", w.tried[t]+1)
			started, err := w.Launch(ctx, t)
			if started {
				w.tried[t]++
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
	}
	return errors.Join(errs...)
}

// Rounds counts the head commits the reviewer requested changes on in a
// row: since its last Approve, or since a marked review (ADR-031). A
// dismissed review neither counts nor resets: GitHub keeps no trace of
// whether it was an Approve (dismissed as stale on a push) or a change
// request.
func Rounds(pr gate.PullRequest, reviewer string) int {
	heads := map[string]bool{}
	for _, r := range pr.Reviews {
		if !strings.EqualFold(r.Login, reviewer) {
			continue
		}
		switch {
		case r.Audit, r.State == "APPROVED":
			heads = map[string]bool{}
		case r.State == "CHANGES_REQUESTED":
			heads[r.CommitID] = true
		}
	}
	return len(heads)
}

// Waits reports whether pr waits for the reviewer: not a draft, CI passed
// on its head, and no verdict of the reviewer's (Approve or Request
// changes) on its head. A comment alone, or a review that was dismissed,
// is no verdict.
func Waits(pr gate.PullRequest, reviewer string) bool {
	if pr.Draft || !pr.CIOK || pr.HeadSHA == "" {
		return false
	}
	for _, r := range pr.Reviews {
		if strings.EqualFold(r.Login, reviewer) && r.CommitID == pr.HeadSHA && (r.State == "APPROVED" || r.State == "CHANGES_REQUESTED") {
			return false
		}
	}
	return true
}
