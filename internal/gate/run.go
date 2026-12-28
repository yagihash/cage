package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/events"
)

// Runner watches open pull requests and reports the gate's check on each
// (cage gate).
type Runner struct {
	Gate         *Gate
	GitHub       *GitHub
	Repositories []string
	// Stops are the sources of stop signals, asked once a round.
	Stops []StopSource
	// Tasks reads the cage task of pull request number of repo, from its
	// head repository and branch, with the ready head of that pull request:
	// nil when the branch is not a task's. Nil Tasks reads none.
	Tasks func(ctx context.Context, repo, headRepo, branch string, number int) (*TaskState, error)
	// Records are the gate's records in the state store, by which a user's
	// +1 is bound to a head. Nil Records
	// honors no +1.
	Records Records
	// Interval is the time between rounds.
	Interval time.Duration
	Log      *slog.Logger
	// DryRun prints the decisions to Out instead of reporting them.
	DryRun bool
	Out    io.Writer
	// Notify is told, after the check is reported, of each pull request
	// that waits for the user (Gate.WaitsForUser), at every round it does:
	// it writes the notice once per head. Nil tells nothing.
	Notify func(ctx context.Context, repo string, pr PullRequest, d Decision)
	// Released is told, once or more, of tagpr's release pull request that
	// merged. One that it returns an error for is told again next round. Nil
	// tells nothing, and so does a gate without Records: they are how it
	// knows which pull requests were open, also before it started.
	Released func(ctx context.Context, repo string, n int) error
	// Events, when set, runs a round as soon as GitHub tells that an open
	// pull request of EventsRepo changed, besides the interval's. The runner
	// asks for those of the repository itself: anyone may open one from
	// another repository, and an account may have only so many
	// subscriptions.
	Events     *events.Part
	EventsRepo string

	// passed are the commits whose check the gate set to a pass and has
	// not taken back, by pull request (repo#n): see left. With Records
	// they are kept in the store too, and read from it once (loaded), so
	// that a gate that starts again still knows them.
	passed map[string]map[string]bool
	loaded bool
	inside map[int]bool // the open pull requests of EventsRepo last read as its own
}

// Run does rounds until ctx is done. A round that fails is logged, and the
// next one tries again: a check is only ever set from a full read.
func (r *Runner) Run(ctx context.Context) error {
	if r.Interval <= 0 {
		return errors.New("gate: the interval must be positive")
	}
	if r.Events != nil {
		defer r.Events.Close()
	}
	// A pass reported before this start may no longer hold (the gate may
	// have stopped mid-round): withdraw every one before deciding again.
	if err := r.Withdraw(ctx); err != nil {
		return fmt.Errorf("gate: withdraw the passes reported before: %w", err)
	}
	t := time.NewTicker(r.Interval)
	defer t.Stop()
	interval := true
	for {
		err := r.round(ctx, interval)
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
			case <-time.After(limit.Wait(time.Now())):
			}
			// No tick of the wait is left over: the round after the next
			// would follow it at once, and bind a +1 to a head that came
			// in between (round).
			t.Reset(r.Interval)
			interval = true
			continue
		}
		var ok bool
		if interval, ok = events.Next(ctx, t.C, r.Events); !ok {
			return nil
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
			head, state, err := r.GitHub.head(ctx, repo, n)
			if err == nil && state != StateMerged { // merged since the list was read: see one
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

// Records are the gate's own records (state.Store).
type Records interface {
	// GateRound starts a round and returns its number.
	GateRound(ctx context.Context) (int64, error)
	// GateSee records a pull request's head, its base and the user's +1s
	// in round, and reports whether one of the +1s stands for the head,
	// and how many times the gate has seen the base change.
	GateSee(ctx context.Context, repo string, n int, head, base string, plusOnes []int64, round int64) (stands bool, moved int, err error)
	// GatePassed records (pass) or forgets that the gate set the check of
	// commit sha of pull request n to a pass; GatePasses returns the
	// recorded commits of repo's pull requests.
	GatePassed(ctx context.Context, repo string, n int, sha string, pass bool) error
	GatePasses(ctx context.Context, repo string) (map[int][]string, error)
	// GateLook says as GateSee whether a +1 stands and how often the base
	// changed, and records nothing: pending says that a +1 waits for a round
	// that does.
	GateLook(ctx context.Context, repo string, n int, head, base string, plusOnes []int64) (stands, pending bool, moved int, err error)
	// GateSeen are repo's pull requests that have a record of GateSee.
	GateSeen(ctx context.Context, repo string) ([]int, error)
	// GateForget drops the records of repo's pull requests not in open.
	GateForget(ctx context.Context, repo string, open []int) error
	// GateForgetRepos drops the records of the repositories not in keep.
	GateForgetRepos(ctx context.Context, keep []string) error
}

// load reads the passes the gate recorded before, once.
func (r *Runner) load(ctx context.Context) error {
	if r.loaded || r.Records == nil || r.DryRun {
		return nil
	}
	for _, repo := range r.Repositories {
		passes, err := r.Records.GatePasses(ctx, repo)
		if err != nil {
			return err
		}
		for n, shas := range passes {
			for _, sha := range shas {
				r.keep(repo, n, sha)
			}
		}
	}
	r.loaded = true
	return nil
}

// Round decides on every open pull request of every repository once.
func (r *Runner) Round(ctx context.Context) error { return r.round(ctx, true) }

// maxEvents is for how many pull requests the gate asks for events: an
// account may have 100 subscriptions, for all its projects.
const maxEvents = 30

// round is a round of the interval, or one that an event started. Only the
// interval's records the heads and the user's +1s: a +1 counts for a head
// seen in an earlier round, and the time between the two is what keeps a
// +1 the user gave to the head before from counting for a new one. A round
// that follows a push within seconds would leave none. An event's round goes
// by what was recorded, and a +1 not recorded yet waits for the interval's.
func (r *Runner) round(ctx context.Context, interval bool) error {
	if err := r.load(ctx); err != nil {
		// Without them a pass on a commit a pull request left would
		// stand: nothing is decided (as without a round, below).
		return fmt.Errorf("the gate's records: %w", err)
	}
	var round int64
	if r.Records != nil && !r.DryRun && interval { // a dry run writes nothing
		n, err := r.Records.GateRound(ctx)
		if err != nil {
			// The records are the gate's to keep: without them it decides
			// nothing.
			var errs []error
			for _, repo := range r.Repositories {
				pulls, perr := r.GitHub.OpenPulls(ctx, repo)
				if perr != nil {
					errs = append(errs, perr)
					continue
				}
				for _, n := range pulls {
					errs = append(errs, r.cannotDecide(ctx, repo, n, fmt.Errorf("the gate's records: %w", err)))
				}
			}
			return errors.Join(append(errs, fmt.Errorf("the gate's records: %w", err))...)
		}
		round = n
	}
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
			if err := r.one(ctx, repo, n, stops, round); err != nil {
				errs = append(errs, fmt.Errorf("%s#%d: %w", repo, n, err))
			}
		}
		if r.Events != nil && strings.EqualFold(repo, r.EventsRepo) {
			var own []int
			for _, n := range pulls {
				if r.inside[n] {
					own = append(own, n)
				}
			}
			// The latest ones, when they are many: the account's
			// subscriptions are for the tasks' pull requests first, which
			// dispatch asks for itself.
			slices.Sort(own)
			r.Events.Sync(ctx, own[max(0, len(own)-maxEvents):])
		}
		if err := r.closed(ctx, repo, pulls); err != nil {
			errs = append(errs, err)
		}
		if round > 0 {
			seen, err := r.Records.GateSeen(ctx, repo)
			if err != nil {
				// Which ones ended is not known: none is forgotten.
				errs = append(errs, fmt.Errorf("%s: the gate's records: %w", repo, err))
				continue
			}
			keep, err := r.released(ctx, repo, seen, pulls)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: the pull requests that ended: %w", repo, err))
			}
			if err := r.Records.GateForget(ctx, repo, append(keep, pulls...)); err != nil {
				r.Log.Warn("cannot forget the records of closed pull requests", "repo", repo, "err", err)
			}
		}
	}
	if round > 0 {
		if err := r.Records.GateForgetRepos(ctx, r.Repositories); err != nil {
			r.Log.Warn("cannot forget the records of repositories no longer watched", "err", err)
		}
	}
	return errors.Join(errs...)
}

// released tells of the release pull request among those of repo that were
// open (seen) and no longer are. It returns the ones it could not see to, whose
// records are kept so that the next round does: the notice of a release
// comes even when it merged while cage was down. One that opened and merged
// between two of the interval's rounds was never recorded, and is not told of.
func (r *Runner) released(ctx context.Context, repo string, seen, open []int) (again []int, err error) {
	if r.Released == nil {
		return nil, nil
	}
	var errs []error
	for _, n := range seen {
		if slices.Contains(open, n) {
			continue
		}
		state, release, err := r.GitHub.ended(ctx, repo, n)
		if IsNotFound(err) {
			// GitHub no longer shows it (its author's account is gone, say),
			// and will not next round either.
			r.Log.Info("a pull request is gone", "repo", repo, "pr", n)
			continue
		}
		if err == nil && state == StateMerged && release {
			err = r.Released(ctx, repo, n)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("#%d: %w", n, err))
		}
		if err != nil || state == StateOpen { // opened again since the list was read
			again = append(again, n)
		}
	}
	return again, errors.Join(errs...)
}

// one decides on pull request n and reports it. One that merged since the
// list was read keeps the check it merged on: its CI can no longer be told
// (ciJobs), and a check that waits would stay on the merged commit for good.
// The passes of the commits it had left are taken back all the same: another
// pull request may come to one. The next round forgets the rest (closed).
func (r *Runner) one(ctx context.Context, repo string, n int, stops []Stop, round int64) error {
	pr, err := r.GitHub.PullRequest(ctx, repo, n)
	pending := false // a +1 of the user's waits for the interval's round
	if errors.Is(err, errMoved) {
		// Read again next round. The head it came to may have passed
		// before, and pushes that keep coming may leave every round here:
		// no pass stands on a pull request that was not decided.
		if head, state, err := r.GitHub.head(ctx, repo, n); err == nil && state == StateMerged {
			return r.left(ctx, repo, n, head, notTheHead)
		}
		return r.left(ctx, repo, n, "", keepsMoving)
	}
	if err == nil && r.Events != nil && strings.EqualFold(repo, r.EventsRepo) {
		if r.inside == nil {
			r.inside = map[int]bool{}
		}
		r.inside[n] = !IsOutside(pr)
	}
	if err == nil && r.Records != nil && !r.DryRun {
		// The head is recorded whether or not the user +1'd: a +1 counts
		// only for a head seen in an earlier round. A pull request whose
		// record cannot be written is not decided.
		ids := pr.PlusOnes[strings.ToLower(r.Gate.who.User)]
		pr.PlusOneLooked = true
		var moved int
		if round > 0 {
			pr.PlusOne, moved, err = r.Records.GateSee(ctx, repo, n, pr.HeadSHA, pr.Base, ids, round)
		} else {
			// One that is not recorded yet may well count: the user is not
			// told to give it again, nor that the pull request waits for them.
			pr.PlusOne, pending, moved, err = r.Records.GateLook(ctx, repo, n, pr.HeadSHA, pr.Base, ids)
			pr.PlusOneLooked = !pending
		}
		if err != nil {
			err = fmt.Errorf("the gate's records: %w", err) // not decided: see below
		} else if moved > pr.BaseChanges {
			// The gate saw more changes of the base than GitHub's
			// timeline tells of: which reviews came before the last one
			// cannot be told, so none can be counted.
			err = errors.New("the base of the pull request changed, and its timeline does not say when")
		}
	}
	if err == nil && pr.State == StateMerged {
		// After the records: by them the next round tells of a release that
		// merged in the first round that saw it (released).
		return r.left(ctx, repo, n, pr.HeadSHA, notTheHead)
	}
	if err == nil && r.Tasks != nil {
		// A task that cannot be read is not decided on: it does not pass.
		pr.Task, err = r.Tasks(ctx, repo, pr.HeadRepo, pr.HeadRef, pr.Number)
	}
	if err == nil {
		// Before the head is decided on: a pass on a commit the pull
		// request has left must not outlive this round.
		if lerr := r.left(ctx, repo, n, pr.HeadSHA, notTheHead); lerr != nil {
			var limit *RateLimitError
			if errors.As(lerr, &limit) {
				return lerr
			}
			r.Log.Warn("cannot take a pass back: tried again next round", "repo", repo, "pr", n, "err", lerr)
		}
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
		if len(pr.PlusOnes[strings.ToLower(r.Gate.who.User)]) > 0 {
			fmt.Fprint(r.Out, " (the user's +1 is not looked at in a dry run)")
		}
		fmt.Fprintln(r.Out)
		return nil
	}
	if d.Pass {
		// Recorded before it is reported: a pass the gate does not know
		// of is one it never takes back.
		if err := r.remember(ctx, repo, n, pr.HeadSHA, true); err != nil {
			err = fmt.Errorf("the gate's records: %w", err)
			return errors.Join(err, r.cannotDecide(ctx, repo, n, err))
		}
	}
	changed, err := r.GitHub.Report(ctx, repo, pr.HeadSHA, d)
	if err != nil {
		return err
	}
	if !d.Pass {
		if err := r.remember(ctx, repo, n, pr.HeadSHA, false); err != nil {
			r.Log.Warn("cannot forget a pass that was taken back", "repo", repo, "pr", n, "err", err)
		}
	}
	if changed {
		r.Log.Info("reported", "repo", repo, "pr", n, "head", short(pr.HeadSHA), "pass", d.Pass, "missing", d.Missing)
	}
	if r.Notify != nil && !pending && r.Gate.WaitsForUser(pr, d) {
		r.Notify(ctx, repo, pr, d)
	}
	return nil
}

// Why a pass is taken back from a commit that is not what would merge.
const (
	notTheHead = "this commit is no longer the head of the pull request"
	wasClosed  = "the pull request was closed"
	// keepsMoving is for the head too: which commit it is was not told.
	keepsMoving = "the pull request moved while cage gate read it: it is decided on in a later round"
)

func pullKey(repo string, n int) string { return fmt.Sprintf("%s#%d", repo, n) }

// remember keeps, or drops, sha as a commit of pull request n whose check
// the gate set to a pass, in the store first.
func (r *Runner) remember(ctx context.Context, repo string, n int, sha string, pass bool) error {
	key := pullKey(repo, n)
	if pass == r.passed[key][sha] {
		return nil
	}
	if r.Records != nil {
		if err := r.Records.GatePassed(ctx, repo, n, sha, pass); err != nil {
			return err
		}
	}
	if pass {
		r.keep(repo, n, sha)
		return nil
	}
	delete(r.passed[key], sha)
	if len(r.passed[key]) == 0 {
		delete(r.passed, key)
	}
	return nil
}

func (r *Runner) keep(repo string, n int, sha string) {
	key := pullKey(repo, n)
	if r.passed == nil {
		r.passed = map[string]map[string]bool{}
	}
	if r.passed[key] == nil {
		r.passed[key] = map[string]bool{}
	}
	r.passed[key][sha] = true
}

// left takes the pass back from every commit of pull request n the gate
// passed, other than head: the check is a commit's, and GitHub would merge
// a pull request whose head came back to such a commit (a force push)
// before the gate's next round looked at it. A commit whose check cannot
// be set is tried again next round. Withdraw sees to the head at start.
func (r *Runner) left(ctx context.Context, repo string, n int, head, why string) error {
	key := pullKey(repo, n)
	var errs []error
	for sha := range r.passed[key] {
		if sha == head {
			continue
		}
		if _, err := r.GitHub.Report(ctx, repo, sha, Decision{Missing: []string{why}}); err != nil {
			var limit *RateLimitError
			if errors.As(err, &limit) {
				return err
			}
			errs = append(errs, fmt.Errorf("take the pass back from %s: %w", short(sha), err))
			continue
		}
		r.Log.Info("took the pass back", "repo", repo, "pr", n, "commit", short(sha), "why", why)
		if err := r.remember(ctx, repo, n, sha, false); err != nil {
			errs = append(errs, fmt.Errorf("forget the pass of %s: %w", short(sha), err))
		}
	}
	return errors.Join(errs...)
}

// closed takes the passes back from the pull requests of repo that are no
// longer open and did not merge: one that is opened again must be decided
// on first. A merged one is forgotten.
func (r *Runner) closed(ctx context.Context, repo string, open []int) error {
	var errs []error
	for key := range r.passed {
		name, num, ok := strings.Cut(key, "#")
		var n int
		if _, err := fmt.Sscanf(num, "%d", &n); !ok || err != nil || name != repo {
			continue
		}
		isOpen := false
		for _, o := range open {
			isOpen = isOpen || o == n
		}
		if isOpen {
			continue
		}
		state, err := r.GitHub.State(ctx, repo, n)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		case state == StateMerged:
			for sha := range r.passed[key] {
				if err := r.remember(ctx, repo, n, sha, false); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", key, err))
				}
			}
		case state == StateClosed:
			if err := r.left(ctx, repo, n, "", wasClosed); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", key, err))
			}
		}
	}
	return errors.Join(errs...)
}

// cannotDecide sets the head commit's check back to waiting, and takes the
// pass back from the commits the pull request left. One that merged keeps
// the check it merged on (one).
func (r *Runner) cannotDecide(ctx context.Context, repo string, n int, why error) error {
	if r.DryRun {
		fmt.Fprintf(r.Out, "%s#%d cannot decide: %v\n", repo, n, why)
		return nil
	}
	head, state, err := r.GitHub.head(ctx, repo, n)
	if err != nil || head == "" {
		return err
	}
	if state == StateMerged {
		return r.left(ctx, repo, n, head, notTheHead)
	}
	// The check is public, and why may hold what is the Mac's own (a path
	// of the state store, of a checkout): it goes to the log only, with
	// the round's error.
	_, err = r.GitHub.Report(ctx, repo, head, Decision{Missing: []string{couldNotDecide}})
	return errors.Join(err, r.left(ctx, repo, n, head, notTheHead))
}

// couldNotDecide is all the check says of an error of cage's own.
const couldNotDecide = "cage gate could not decide (the reason is in cage gate's log on the user's machine)"

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
