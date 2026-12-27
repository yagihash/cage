// Package review starts the reviewer agent on pull requests that wait for
// its review. It decides nothing about merging: the gate does.
package review

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/yagihash/cage/internal/events"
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
	// HeadRepo and Branch are where Head is (the pull request's head
	// repository and branch), to tell a cage task's pull request.
	HeadRepo, Branch string
	// Reread is, when the developer asked the reviewer to read Head again
	// (Progress.Rereview), the number of the reviewer's change requests on
	// Head so far; else 0. Each reading of a head is a target of its own, with
	// its own tries.
	Reread int
	// Reviews is how many reviews of the reviewer's the pull request had. A
	// target that got one is another target if it waits again (the user
	// answered, or the review was dismissed): Watcher.Attempts counts the
	// runs that leave none.
	Reviews int
	// BaseChanges is how many times the pull request's base was changed
	// (gate.PullRequest): a head whose base changed is a target of its
	// own, with its own tries, since what it would merge is another diff.
	BaseChanges int
	// HeadRewrites is how many times the head was force-pushed when the
	// review started (gate.PullRequest). It is not part of what makes a
	// target its own: a head that comes back gets no fresh tries.
	HeadRewrites int
	// Previous is the reviewer's latest verdict, if any: the next review
	// looks at what changed since it. Its commit is empty when it was
	// made before the base was last changed.
	Previous    Previous
	HasPrevious bool
	// Base is the branch the pull request goes into.
	Base string
	// SameBase says that Head and Previous's commit have the same merge
	// base with Base: only then does the diff between the two commits
	// show all that changed in what the pull request merges. Unset when
	// it differs or was not told (Since then says what to read).
	SameBase bool
	// Since is, without SameBase, what the pull request changes otherwise
	// than on Previous's commit. Nil when it was not told: the later review
	// then reads all of the pull request again.
	Since *Since
	// Replies is, with Reread, the developer's comments that ask for it
	// (Progress.Replies), oldest first, each starting with RereviewMarker,
	// split by a line of three dashes, and bounded (joinReplies).
	Replies string
}

func (t Target) String() string { return fmt.Sprintf("%s#%d@%.12s", t.Repo, t.N, t.Head) }

// maxUnstarted is how many launches of one head may fail in a row before
// the reviewer ran (Watcher.Launch). A round is a minute or so: a network
// that is down for less is waited out.
const maxUnstarted = 10

// Watcher finds pull requests that wait for the reviewer and starts it on
// them: up to Parallel at once, and never two on one pull request.
type Watcher struct {
	GitHub       Reader
	Repositories []string
	// Reviewer is the reviewer App's login.
	Reviewer string
	// Developer is the developer App's login: its comments that start with
	// RereviewMarker ask the reviewer to read a head again. Empty reads none.
	Developer string
	// Launch runs the reviewer on t and returns when it has finished.
	// started says whether the reviewer itself ran: a failure before it
	// (a fetch) is tried again next round without counting as a try. One
	// head that fails so maxUnstarted times in a row is not one that mends
	// itself: it then counts as left without a review, so that cage
	// review gives up on it where the user reads it, and does not go on
	// failing in the log alone.
	Launch func(ctx context.Context, t Target) (started bool, err error)
	// Attempts is how many times the reviewer is started on one head
	// commit that it leaves without a review. 0 means 2. Then cage review
	// gives up on the head (GiveUp).
	Attempts int
	// GaveUp reports whether cage review gave up on t's head; the reviewer
	// is not started on it. GiveUp records that it gives up on t's head,
	// where the user and the dispatcher read it. It is kept in the state store, not in
	// the watcher: a restart does not forget it, and the user forgets it
	// there (cage task retry). With GiveUp nil, the head waits for a new
	// push.
	GaveUp func(ctx context.Context, t Target) (bool, error)
	GiveUp func(ctx context.Context, t Target) error
	// User is the user's login.
	User string
	// StopAfter is the safety catch: after the reviewer has
	// requested changes that many times in a row (Progress.Rounds: on
	// new head commits, or again on a head the developer asked it to read
	// again), it is not started again, and the pull request is handed to the user until the
	// user comments or reviews. 0 means 3.
	StopAfter int
	// HandOver posts, on t's head, a review starting with AskUserMarker
	// and asks the user for a review.
	HandOver func(ctx context.Context, t Target) error
	// AskUser asks the user for a review again, on a head the reviewer
	// approved while the user's change request stands on an older commit.
	// Nil asks nothing.
	AskUser  func(ctx context.Context, t Target) error
	Interval time.Duration
	// Events, when set, runs a round as soon as GitHub tells that a pull
	// request changed, besides the interval's. It is another part's to say
	// which pull requests are watched.
	Events *events.Part
	// Parallel says how many reviewers may run at once. It is asked at the
	// start of every round, so a change takes effect without a restart. Nil,
	// or less than 1, means 1.
	Parallel func() int
	// Held reports whether every agent is held for the Claude account's
	// usage, and why: no reviewer is
	// started then. A reviewer that runs goes on to its end. Nil holds
	// nothing.
	Held func() (string, bool)
	// Cleanup is called once for each repository whose open pull requests
	// were read, to remove what a pull request that is no longer open left
	// (its worktree). keep says which pull requests it must leave:
	// those that are open, and those a reviewer is running on.
	Cleanup func(ctx context.Context, repo string, keep func(n int) bool)
	Log     *slog.Logger
	// DryRun prints what would be reviewed and starts nothing.
	DryRun bool
	Out    io.Writer

	mu sync.Mutex // guards tried, handed and running
	wg sync.WaitGroup
	// running is the pull requests (repo#n) a reviewer is running on.
	running map[string]bool
	// freed tells the round that a reviewer has finished.
	freed chan struct{}
	tried map[Target]int
	// unstarted counts the launches of each head that failed before the
	// reviewer ran, in a row.
	unstarted map[Target]int
	// handed counts the hand-overs tried on each head: a stale read of the
	// timeline may not show the comment yet, so one that succeeded is not
	// repeated, and a failing one is tried Attempts times, as Launch is. A
	// new head is handed over anew.
	handed map[Target]int
	// asked counts the asks of the user on each head, as handed does: one
	// that succeeded is not repeated, and a failing one is tried Attempts
	// times.
	asked map[Target]int
	// heldSaid is the hold last logged, to log each one once.
	heldSaid string
}

// held asks Held, and logs a hold when it starts and ends.
func (w *Watcher) held() bool {
	if w.Held == nil {
		return false
	}
	why, held := w.Held()
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case held && why != w.heldSaid:
		w.Log.Warn("holding the reviewer: the Claude account's usage is past its limit", "hold", why)
	case !held && w.heldSaid != "":
		w.Log.Info("the reviewer is no longer held for the usage", "was", w.heldSaid)
	}
	if !held {
		why = ""
	}
	w.heldSaid = why
	return held
}

// Run does a round every Interval until ctx ends, and then waits for the
// reviewers it started (ctx has told them to stop).
func (w *Watcher) Run(ctx context.Context) error {
	defer w.Wait()
	if w.Events != nil {
		defer w.Events.Close()
	}
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	interval := true
	for {
		err := w.round(ctx, interval)
		if err != nil && ctx.Err() == nil {
			w.Log.Warn("a round failed", "err", err)
		}
		var limit *gate.RateLimitError
		if errors.As(err, &limit) {
			w.Log.Warn("waiting for GitHub's rate limit", "until", limit.Reset)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(limit.Wait(time.Now())):
			}
			interval = true
			continue
		}
		var ok bool
		if interval, ok = events.Next(ctx, t.C, w.Events); !ok {
			return nil
		}
	}
}

// Wait returns when every reviewer the watcher started has finished.
func (w *Watcher) Wait() { w.wg.Wait() }

// Round is one round, and returns when the reviewers it started have
// finished (cage review --once).
func (w *Watcher) Round(ctx context.Context) error {
	err := w.round(ctx, true)
	w.Wait()
	return err
}

// round starts the reviewer on the pull requests that wait for it, as many
// as there is room for, and returns without waiting for them: the next
// round goes on while they run. What was tried on a head already is tried
// again only by a round of the interval: the limits of the tries are of
// rounds a minute or so apart, and events may bring many in a few seconds.
func (w *Watcher) round(ctx context.Context, interval bool) error {
	w.mu.Lock()
	if w.running == nil {
		w.running = map[string]bool{}
		w.freed = make(chan struct{}, 1)
	}
	if w.unstarted == nil {
		w.unstarted = map[Target]int{}
	}
	if w.tried == nil {
		w.tried = map[Target]int{}
	}
	if w.handed == nil {
		w.handed = map[Target]int{}
	}
	if w.asked == nil {
		w.asked = map[Target]int{}
	}
	w.mu.Unlock()
	max := w.Attempts
	if max == 0 {
		max = 2
	}
	parallel := 1
	if w.Parallel != nil {
		parallel = max2(w.Parallel(), 1)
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
		open := map[int]bool{}
		for _, n := range pulls {
			open[n] = true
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
			key := Target{Repo: repo, N: n, Head: pr.HeadSHA, HeadRepo: pr.HeadRepo, Branch: pr.HeadRef, BaseChanges: pr.BaseChanges}
			current[key] = true
			t := key
			if gate.IsRelease(pr) {
				if w.DryRun {
					fmt.Fprintf(w.Out, "%s is tagpr's release pull request: not reviewed\n", t)
				}
				continue // the gate asks for no review of it
			}
			// A pull request from another repository is reviewed only
			// on a head the user approved (or when the user opened it):
			// a review runs what the head holds, with the reviewer's
			// token within reach, and anyone may open such a pull
			// request. The gate asks the user for it in any case.
			if gate.IsOutside(pr) && !strings.EqualFold(pr.Author, w.User) && !gate.ApprovedOn(pr.Reviews, w.User, pr.HeadSHA) {
				if w.DryRun {
					fmt.Fprintf(w.Out, "%s comes from another repository (%s): not reviewed before the user approves its head\n", t, pr.HeadRepo)
				}
				continue
			}
			if !Waits(pr, w.Reviewer, w.Developer) {
				w.askUser(ctx, pr, t, interval)
				continue
			}
			progress := ProgressOf(pr, w.Reviewer, w.Developer, w.User)
			if progress.WaitsForUser {
				continue // the user's word starts the reviewer again
			}
			if progress.Rereview {
				key.Reread = changesOn(pr, w.Reviewer)
			}
			key.Reviews = reviewsOf(pr, w.Reviewer)
			current[key] = true
			t = key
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
				w.mu.Lock()
				done := w.handed[key] >= max || !interval && w.handed[key] > 0
				if !done {
					w.handed[key]++
				}
				attempt := w.handed[key]
				w.mu.Unlock()
				if done {
					continue // done, or failed as often as it may: wait for a new push
				}
				w.Log.Warn("the review goes back and forth; handing it to the user", "pr", t.String(), "rounds", progress.Rounds)
				// A failed HandOver is tried again, so a second ask-user comment
				// can appear when Comment succeeded on GitHub but returned an
				// error (a 502 after the create). That is accepted and not
				// checked for: the hand-over reads the same either way, and
				// ProgressOf needs only one marker.
				if err := w.HandOver(ctx, t); err != nil {
					w.Log.Warn("cannot hand the pull request to the user", "pr", t.String(), "attempt", attempt, "err", err)
				} else {
					w.mu.Lock()
					w.handed[key] = max // handed over: never again on this head
					w.mu.Unlock()
				}
				continue
			}
			if w.GaveUp != nil {
				gave, err := w.GaveUp(ctx, t)
				if err != nil {
					w.Log.Warn("cannot read whether cage review gave up", "pr", t.String(), "err", err)
					continue
				}
				if gave {
					if w.DryRun {
						fmt.Fprintf(w.Out, "%s was given up on: it waits for cage task retry\n", t)
					}
					continue // the user's word, or a new push, starts it again
				}
			}
			if w.DryRun {
				fmt.Fprintf(w.Out, "%s waits for the reviewer\n", t)
				continue
			}
			pull := fmt.Sprintf("%s#%d", repo, n)
			w.mu.Lock()
			skip := w.tried[key] >= max // left without a review
			busy := w.running[pull]     // one reviewer to a pull request
			later := !interval && w.tried[key]+w.unstarted[key] > 0
			w.mu.Unlock()
			if skip && w.GiveUp != nil {
				if err := w.GiveUp(ctx, t); err != nil {
					w.Log.Warn("cannot give up on the head", "pr", t.String(), "err", err)
					continue // tried again next round
				}
				w.Log.Warn("the reviewer ended without a review as often as it may; gave up on the head", "pr", t.String(), "tries", max)
				// The store keeps it now. Once the user forgets it, the
				// reviewer has its tries again.
				w.mu.Lock()
				delete(w.tried, key)
				w.mu.Unlock()
				continue
			}
			if skip || busy || later {
				continue
			}
			// The round waits for a free reviewer, as it waited for the one
			// before: what is read of the next pull requests is then as
			// old as it was.
			// Asked before the wait for a free reviewer, so that a held round
			// does not wait for one only to start nothing, and again after
			// it: the hold may have started while it waited.
			if w.held() {
				continue // the pull request still waits, and is reviewed once the hold ends
			}
			if !w.waitForRoom(ctx, parallel) {
				return nil
			}
			if w.held() {
				continue
			}
			t.Previous, t.HasPrevious = previousFor(pr, w.Reviewer, w.User)
			t.Base, t.HeadRewrites = pr.Base, pr.HeadRewrites
			if progress.Rereview {
				t.Replies = joinReplies(progress.Replies)
			}
			w.mu.Lock()
			w.running[pull] = true
			attempt := w.tried[key] + 1
			w.mu.Unlock()
			w.Log.Info("reviewing", "pr", t.String(), "attempt", attempt)
			w.wg.Add(1)
			go func() {
				defer w.wg.Done()
				started, err := w.Launch(ctx, t)
				w.mu.Lock()
				delete(w.running, pull)
				stuck := false
				switch {
				case started:
					w.tried[key]++
					delete(w.unstarted, key)
				case err != nil && ctx.Err() == nil:
					if w.unstarted[key]++; w.unstarted[key] >= maxUnstarted {
						stuck = true
						w.tried[key] = max
						delete(w.unstarted, key)
					}
				}
				w.mu.Unlock()
				if stuck {
					w.Log.Warn("the reviewer could not be started on the head, many times in a row: it counts as left without a review", "pr", t.String(), "tries", maxUnstarted, "err", err)
				}
				select {
				case w.freed <- struct{}{}:
				default:
				}
				if err != nil {
					w.Log.Warn("the review failed", "pr", t.String(), "started", started, "err", err)
				}
			}()
		}
		if w.Cleanup != nil && !w.DryRun {
			w.Cleanup(ctx, repo, func(n int) bool {
				w.mu.Lock()
				defer w.mu.Unlock()
				return open[n] || w.running[fmt.Sprintf("%s#%d", repo, n)]
			})
		}
	}
	// Forget the heads that are no longer any open pull request's.
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(errs) == 0 {
		for t := range w.tried {
			if !current[t] && !unread[fmt.Sprintf("%s#%d", t.Repo, t.N)] {
				delete(w.tried, t)
			}
		}
		for t := range w.unstarted {
			if !current[t] && !unread[fmt.Sprintf("%s#%d", t.Repo, t.N)] {
				delete(w.unstarted, t)
			}
		}
		for t := range w.handed {
			if !current[t] && !unread[fmt.Sprintf("%s#%d", t.Repo, t.N)] {
				delete(w.handed, t)
			}
		}
		for t := range w.asked {
			if !current[t] && !unread[fmt.Sprintf("%s#%d", t.Repo, t.N)] {
				delete(w.asked, t)
			}
		}
	}
	return errors.Join(errs...)
}

// askUser asks the user for a review again when the reviewer approved the
// head and the user's change request stands on an older commit: on GitHub
// the pull request would otherwise stay at the user's request changes with
// nothing to tell the user. A reviewer that requested changes is the
// developer's move, so the user is not asked then. The ask is made once per
// head; a failed one is tried again next round.
func (w *Watcher) askUser(ctx context.Context, pr gate.PullRequest, t Target, interval bool) {
	if w.AskUser == nil || w.DryRun || pr.State != gate.StateOpen || pr.Draft || !pr.CIOK || pr.HeadSHA == "" {
		return
	}
	if !gate.ApprovedOn(pr.Reviews, w.Reviewer, pr.HeadSHA) {
		return
	}
	// The user's change request must still stand, as the gate reads it
	// (a dismissed one is no hold), and be on an older commit.
	if !gate.UserHolds(pr.Reviews, pr.Dismissals, w.User) {
		return
	}
	commit := ""
	for _, r := range pr.Reviews {
		if strings.EqualFold(r.Login, w.User) && r.State != "COMMENTED" {
			commit = r.CommitID
		}
	}
	if commit == pr.HeadSHA {
		return
	}
	max := w.Attempts
	if max == 0 {
		max = 2
	}
	w.mu.Lock()
	done := w.asked[t] >= max || !interval && w.asked[t] > 0
	if !done {
		w.asked[t]++
	}
	attempt := w.asked[t]
	w.mu.Unlock()
	if done {
		return // asked, or failed as often as it may: wait for a new push
	}
	if err := w.AskUser(ctx, t); err != nil {
		w.Log.Warn("cannot ask the user for a review again", "pr", t.String(), "attempt", attempt, "err", err)
		return
	}
	w.mu.Lock()
	w.asked[t] = max
	w.mu.Unlock()
	w.Log.Info("asked the user for a review again", "pr", t.String())
}

// Waits reports whether pr waits for the reviewer: open (a merged or
// closed pull request is not reviewed, and an unread state is not open),
// not a draft, CI passed
// on its head, and no verdict of the reviewer's (Approve or Request
// changes) on its head since the base was last changed (an older one is
// on no commit: gate.Review), unless the developer (its App's login) has asked
// since a change request on it that the reviewer read it again
// (Progress.Rereview). A comment alone, or a review that was dismissed,
// is no verdict.
func Waits(pr gate.PullRequest, reviewer, developer string) bool {
	if pr.State != gate.StateOpen || pr.Draft || !pr.CIOK || pr.HeadSHA == "" {
		return false
	}
	for _, r := range pr.Reviews {
		if strings.EqualFold(r.Login, reviewer) && r.CommitID == pr.HeadSHA && (r.State == "APPROVED" || r.State == "CHANGES_REQUESTED") {
			// The user's word does not change whether the developer asked.
			return ProgressOf(pr, reviewer, developer, "").Rereview
		}
	}
	return true
}

// changesOn is the number of the reviewer's change requests on pr's head.
func changesOn(pr gate.PullRequest, reviewer string) int {
	n := 0
	for _, t := range pr.Talk {
		if strings.EqualFold(t.Login, reviewer) && t.State == "CHANGES_REQUESTED" && t.CommitID == pr.HeadSHA {
			n++
		}
	}
	return n
}

// reviewsOf is the number of the reviewer's reviews in pr's timeline, in any
// state.
func reviewsOf(pr gate.PullRequest, reviewer string) int {
	n := 0
	for _, t := range pr.Talk {
		if strings.EqualFold(t.Login, reviewer) && t.State != "" {
			n++
		}
	}
	return n
}

// maxQuoted is how many bytes of others' text one task takes at most:
// the developer writes as many comments as it likes, and a task that
// outgrows what the reviewer can read would keep it from starting.
const maxQuoted = 200000

// joinReplies joins the developer's comments, oldest first. Past maxQuoted
// the oldest are left out, and the text says so.
func joinReplies(replies []string) string {
	const sep = "\n\n---\n\n"
	from, size := len(replies), 0
	for from > 0 && size+len(sep)+len(replies[from-1]) <= maxQuoted {
		from--
		size += len(sep) + len(replies[from])
	}
	if from == 0 {
		return strings.Join(replies, sep)
	}
	kept := replies[from:]
	if len(kept) == 0 { // the last one alone is too long
		from--
		kept = []string{strings.ToValidUTF8(replies[from][:maxQuoted], "") + "\n(cut here: too long)"}
	}
	return strings.Join(append([]string{fmt.Sprintf("(%d earlier comments left out: too long)", from)}, kept...), sep)
}

// waitForRoom returns when fewer than parallel reviewers run, or false when
// ctx ends first.
func (w *Watcher) waitForRoom(ctx context.Context, parallel int) bool {
	for {
		w.mu.Lock()
		room := len(w.running) < parallel
		w.mu.Unlock()
		if room {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-w.freed:
		}
	}
}

func max2(a, b int) int {
	if a > b {
		return a
	}
	return b
}
