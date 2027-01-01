// Package dispatch is the dispatcher (Phase 5-3): it starts
// developers on the tasks that wait, and wakes a developer when its task is
// the developer's turn. It is a loop over
// the state store, with the context and the logger from the caller, so that
// cage up can run it with the others.
//
// What acts is the Actor: it starts developers on tasks that wait, and
// wakes the developer of a task whose turn it is. cage dispatch gives it the
// real one; the LogActor only logs.
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/yagihash/cage/internal/events"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/quota"
	"github.com/yagihash/cage/internal/review"
	"github.com/yagihash/cage/internal/state"
)

// MaxWakes is how many times a task's developer is woken over the task's
// life, without the user, until the task goes to a design question
// (per task, not per reason). A task that is
// still the developer's after that is not mended by waking. A constant, not
// a setting.
const MaxWakes = 10

// CIWait is how long a developer that ended while CI runs waits for CI's
// result before it is woken without one: CI that does not run (GitHub is
// down, a workflow does not start) does not leave it asleep. One that ended
// as ready waits as long, from when a round first saw CI with no result
// (countCI). A constant, not a setting, as MaxWakes.
const CIWait = 10 * time.Minute

// CIRunWait is how long a developer that ended while CI runs waits for
// CI's result, counted as CIWait from when it ended, while CI was made for
// the head and has not completed (CIResult.Running): a workflow run that
// waits for a free runner (the account's limit of jobs at once) stays
// queued for half an hour or more, and waking the developer each CIWait
// for it uses up its wakes (MaxWakes). Past it, CI that is still queued or
// running wakes the developer, so that a run that never starts or never
// ends does not leave it asleep. A constant, not a setting, as CIWait.
const CIRunWait = 2 * time.Hour

// ErrNotStarted is a wake whose developer ended before it took the task.
var ErrNotStarted = errors.New("the developer ended before it held the lock")

// Dispatcher runs rounds over the tasks of one store.
type Dispatcher struct {
	Store *state.Store
	// Config reads dispatch.yaml. It is called at the start of each round.
	Config func() (Config, error)
	// Reviewer is the reviewer App's login (with [bot]), Developer the
	// developer App's ("" reads no ask to read a head again), and User the
	// user's: whose reviews and comments Turn reads.
	Reviewer, Developer, User string
	// Look reads a started task's snapshot and decides whose turn it is;
	// nil is the TaskSnapshot from GitHub and TaskTurn. A variable for
	// tests.
	Look   func(ctx context.Context, t state.Task) (TaskSnapshot, Mover, string, error)
	Actor  Actor
	Notify Notifier
	// Notices is the notices file, which the gate and cage review write to
	// also: what the operator was told there is not told again. Empty reads
	// none.
	Notices string
	// Busy reports whether a developer runs in the task now.
	Busy func(name string) (bool, error)
	// Pulls and Cleaner keep the states of the tasks in step with GitHub at
	// the start of each round. With no Pulls, the round does not.
	Pulls   PullReader
	Cleaner Cleaner
	// PullsDir is the state directory: each round keeps the started tasks'
	// open pull requests there, for the screen (state.PullsFile). Empty
	// keeps none.
	PullsDir string
	// GitHub reads the started tasks' pull requests (the snapshot, and how
	// a developer's run ended).
	GitHub *github.Client
	// Repo is the repository the tasks are for, owner/name.
	Repo string
	Log  *slog.Logger
	// DryRun changes nothing in the store: the log says what would be done.
	DryRun bool
	// Plan is the project's planner (NewPlan); nil when it has none.
	Plan *PlanRunner
	// Sessions is where the developers' streams are; each round reads the
	// Claude account's usage from what was written there since the last, and keeps it in quota.File in
	// PullsDir. Empty reads none, and holds nothing.
	Sessions string
	// Probe asks claude for one small answer, and writes its stream as
	// usage-probe.jsonl in dir (the Sessions), where the usage is read
	// from. It runs while the agents are held for the usage, every
	// UsageProbeEvery (KindUsageProbe). Nil probes nothing.
	Probe func(ctx context.Context, dir string) error
	// Now is the clock; nil is time.Now. A variable for tests.
	Now func() time.Time
	// Events, when set, runs a round as soon as GitHub tells that a pull
	// request of a started task changed. The interval stays.
	Events *events.Part

	usage     *quota.State // what was read of the usage; nil until the first round
	usageHold string       // the hold last logged, to log each one once
	modelHeld string       // the same, of the task in the extra place alone

	timersLeft bool      // a timer stayed due after the last round's timers
	timersAt   time.Time // the time those timers were read at

	last   *Config    // the last config that was read well
	first  [12]string // what the first one fixed (Config.fixed)
	warned [12]string // what a change was last warned of

	lastTurn map[string]string // what each task was last found to be at, for the goals' notices

	turns        turns
	held, paused bool // this round, for the usage: no agent starts; or no developer does

	told map[string]bool // what tellOnce told of, to spare the read of the notices file

	moved, movedLast map[string]bool // the tasks that moved while they were read, in this round and the last
	readSoon         bool            // one of this round's did so for the first time in a row
	unread           []error         // what of those this round did not return as errors

	cleanFailed map[string]string // the last failure to remove a cancelled task's files, by task, logged once
}

// Run does a round every interval until ctx is done. A round that fails is
// logged and tried again; GitHub's rate limit makes the loop wait for the
// limit to reset. It fails only if the config cannot be read at the start.
func (d *Dispatcher) Run(ctx context.Context) error {
	var wake <-chan struct{}
	if d.Events != nil {
		wake = d.Events.Wake()
		defer d.Events.Close()
	}
	soon := false // the wait before this round was cut to movedGap
	for {
		err := d.round(ctx)
		if d.last == nil {
			return err // the first config could not be read: nothing to go on with
		}
		if err != nil && ctx.Err() == nil {
			d.Log.Warn("a round failed", "err", err)
		}
		wait := d.last.IntervalDuration()
		var limit *gate.RateLimitError
		if errors.As(err, &limit) {
			d.Log.Warn("waiting for GitHub's rate limit", "until", limit.Reset)
			// A reset that is already past (the clocks differ, or GitHub
			// refuses for another limit and names no later time) is no
			// time to wait for: the loop waits the interval, not nothing.
			if until := time.Until(limit.Reset); until > 0 {
				wait = until
			}
			soon = false
		} else {
			wait = d.waitFor(ctx, wait)
			// Never twice in a row: tasks that move in turn do not keep
			// the rounds seconds apart.
			if soon = d.readSoon && !soon; soon {
				wait = min(wait, movedGap)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		case <-wakeOf(wake, err):
			// A change comes with others (a check suite, a review): the
			// round waits for them, and takes them all.
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(eventGap):
			}
			select {
			case <-wake:
			default:
			}
		}
	}
}

// wakeOf is the channel of events, but none while GitHub's rate limit holds
// the loop: an event must not run a round inside the window.
func wakeOf(wake <-chan struct{}, err error) <-chan struct{} {
	var limit *gate.RateLimitError
	if errors.As(err, &limit) {
		return nil
	}
	return wake
}

// eventGap is how long a round waits after an event, for the events that
// follow it.
const eventGap = 2 * time.Second

// movedGap is how long Run waits before it reads a task again that moved
// while it was read: long enough for GitHub's lists to agree on a merge and
// the removal of its branch, and far less than the interval, as what
// depends on the task waits for it to end.
const movedGap = 5 * time.Second

// errMoved says that a task's branches or pull requests changed between the
// first and the last read of them, mostly by a merge. Nothing is decided on
// such a read.
var errMoved = errors.New("moved while they were read")

// firstMove reports whether err is only that the task moved while it was
// read, for the first round in a row. Every merge may do that: it is logged
// as no warning, and the task is read again soon. One that moved in the last
// round too may be something wrong (GitHub's lists do not agree): it is left
// to the caller, to be handled as any other error.
func (d *Dispatcher) firstMove(task string, err error) bool {
	if !errors.Is(err, errMoved) {
		return false
	}
	told := d.moved[task] // the end and the snapshot are read in one round
	d.moved[task] = true
	if d.movedLast[task] {
		return false
	}
	d.readSoon = true
	if !told {
		d.Log.Info("the task moved while it was read; it is left to the next round", "task", task, "err", err)
	}
	return true
}

// config reads the config of this round. Of what it says, only developers
// and interval take effect without a restart: the reviewer and the user
// whose reviews are read are set at start.
func (d *Dispatcher) config() (Config, error) {
	cfg, err := d.Config()
	if err != nil {
		if d.last == nil {
			return Config{}, err
		}
		// The file is half-written or broken: go on with the last good one.
		d.Log.Warn("cannot read the config; using the last one", "err", err)
		return *d.last, nil
	}
	if d.last == nil {
		d.first, d.warned = cfg.fixed(), cfg.fixed()
	} else if f := cfg.fixed(); f == d.first {
		d.warned = f // back to the start values: a new change is warned of again
	} else if f != d.warned {
		d.warned = f
		d.Log.Warn("the config changed what is fixed at start (agent, prompt, repository, reviewer, developer, user, the planner's, events, ci, ci_workflow); restart to apply it")
	}
	d.last = &cfg
	return cfg, nil
}

// Round is one round alone. With no next one to leave it to, a task whose
// snapshot moved while it was read is an error here, which Run leaves out.
func (d *Dispatcher) Round(ctx context.Context) error {
	err := d.round(ctx)
	return errors.Join(append(d.unread, err)...)
}

// round is one round: read the config, read the tasks, count the
// developers that run, decide whose turn each started task is, and act.
func (d *Dispatcher) round(ctx context.Context) error {
	d.movedLast, d.moved = d.moved, map[string]bool{}
	d.readSoon, d.unread = false, nil
	cfg, err := d.config()
	if err != nil {
		return err
	}
	if err := d.sync(ctx); err != nil {
		return err // GitHub's rate limit: nothing more can be read
	}
	// The timers that are due are handled before the tasks are read: a
	// retry of the reviewer is a change of a task's state.
	var errs []error
	if err := d.fireTimers(ctx); err != nil {
		errs = append(errs, err)
	}
	// After the sync, which ends the tasks.
	if err := d.remindEnded(ctx); err != nil {
		errs = append(errs, err)
	}
	tasks, err := d.Store.List(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	// While the account's usage is past a limit, no agent starts: no
	// developer is started or woken, and the planner is not started. A
	// developer that runs goes on to its end.
	held := d.checkUsage(ctx, cfg)
	d.held, d.paused = held, held || cfg.MaxDevelopers() == 0
	// The limit of the model that the task in the extra place was given
	// holds that task's developer alone (modelHold).
	d.logModelHold(tasks)
	d.turns.begin()
	// What is shown on the screen is read after the round's work, and a
	// failure of it (the rate limit too) never stops the round.
	defer d.recordPulls(ctx, tasks)
	// Developers that run now: the lock of the task says so. A task that
	// waits for a review or for the user has none, and counts for nothing.
	// A task whose developer waits for CI counts as one that runs, and
	// keeps that place for its wake: a short task is not kept waiting for
	// a free developer each time CI ends.
	// The task that holds the extra place counts for nothing here either:
	// its developer runs beyond the setting. Which task that is stays as it
	// was read here for the whole round.
	running, procs := 0, 0
	extra := ""
	idle, ciHeld := map[string]bool{}, map[string]bool{}
	// starting are the tasks whose developer was started and has the lock,
	// but whose state is still waiting: cage agent run makes the worktree
	// (a fetch, seconds) before it moves the task to running. Their
	// developers take places, and are not started again.
	starting := map[string]bool{}
	for i, t := range tasks {
		if t.Extra {
			extra = t.Name
		}
		if t.State == state.Waiting {
			// An error is no guess that one runs: a task that never
			// started may have no lock to look at yet.
			if busy, err := d.Busy(t.Name); err == nil && busy {
				starting[t.Name] = true
				if t.Name != extra {
					running++
					procs++
				}
			}
			continue
		}
		if !started(t.State) {
			continue
		}
		busy, err := d.Busy(t.Name)
		if err != nil {
			d.Log.Warn("cannot tell whether a developer runs", "task", t.Name, "err", err)
			busy = true // as if it runs: no more are started on a guess
		}
		if busy {
			if err == nil {
				d.tellLongRun(ctx, t)
				d.foundAt(t.Name, "its developer works on it now")
			}
			if t.Name != extra {
				running++
				procs++
			}
			continue
		}
		// Read again now that no developer runs: one that ended since the
		// list was read has written how it ended (to wait for CI, or ready),
		// and that decides its turn.
		if again, err := d.Store.Get(ctx, t.Name); err == nil {
			t, tasks[i] = again, again
			if !started(t.State) {
				continue
			}
		}
		idle[t.Name] = true
		if len(t.CIHeads) > 0 && t.Name != extra {
			ciHeld[t.Name] = true
			running++
		}
	}
	slots := cfg.MaxDevelopers() - running
	// One developer beyond the setting is the most: while more run than it
	// allows (the extra place was taken from a task whose developer still
	// runs, or the setting was lowered), the extra place waits. What this
	// round starts below keeps within the setting, so this holds for all of
	// it.
	extraFree := procs <= cfg.MaxDevelopers()
	d.Log.Debug("round", "tasks", len(tasks), "developers_running", running, "developers_max", cfg.MaxDevelopers(), "extra", extra)

	// The tasks that have started come first: they are nearer the end.
	for _, t := range tasks {
		if !idle[t.Name] {
			continue
		}
		// A task that waits for CI is woken in the place it holds, but
		// never past the developers that may run: developers: 0 pauses
		// it too. The task in the extra place needs none of theirs.
		free := slots > 0 || ciHeld[t.Name] && procs < cfg.MaxDevelopers()
		if t.Name == extra {
			free = extraFree
		}
		woke, err := d.one(ctx, t, !held && free)
		if err != nil {
			var limit *gate.RateLimitError
			if errors.As(err, &limit) {
				return err
			}
			err = fmt.Errorf("%s: %w", t.Name, err)
			if d.firstMove(t.Name, err) {
				d.unread = append(d.unread, err)
			} else {
				errs = append(errs, err)
			}
		}
		if woke && t.Name != extra {
			procs++
			if !ciHeld[t.Name] {
				slots--
			}
		}
	}
	if err := d.tellNotStarting(ctx, tasks); err != nil {
		errs = append(errs, fmt.Errorf("the tasks that do not start: %w", err))
	}
	d.turns.end()
	// The tasks that wait and may start, in the order of the queue.
	startable, err := d.Store.Startable(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, t := range startable {
		if held {
			break
		}
		if starting[t.Name] {
			continue
		}
		free := slots > 0
		if t.Name == extra {
			free = extraFree
		}
		if _, modelHeld := d.modelHoldNow(ctx, t.Name); !free || modelHeld {
			d.Log.Debug("no free developer, or its model's limit is used up", "task", t.Name)
			continue
		}
		if err := d.Actor.Start(ctx, t); err != nil {
			errs = append(errs, fmt.Errorf("%s: start: %w", t.Name, err))
			continue
		}
		if t.Name == extra {
			d.Log.Info("started the developer in the extra place", "task", t.Name)
			continue
		}
		slots--
	}
	// The planner reads the tasks as they are now, with this round's
	// starts.
	if held {
		err = nil
	} else if tasks, err = d.Store.List(ctx); err == nil {
		err = d.maybePlan(ctx, tasks)
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("planner: %w", err))
	}
	if tasks, err := d.Store.List(ctx); err != nil {
		errs = append(errs, err)
	} else if err := d.checkGoals(ctx, cfg.GoalTasks, tasks); err != nil {
		errs = append(errs, fmt.Errorf("goals: %w", err))
	}
	if err := d.checkPromises(ctx); err != nil {
		errs = append(errs, fmt.Errorf("promises: %w", err))
	}
	return errors.Join(errs...)
}

// look reads the task's snapshot, and whose turn it is.
func (d *Dispatcher) look(ctx context.Context, t state.Task) (TaskSnapshot, Mover, string, error) {
	if d.Look != nil {
		return d.Look(ctx, t)
	}
	s, err := d.snapshot(ctx, t)
	if err != nil {
		return s, "", "", err
	}
	m, why := TaskTurn(t, s, d.Reviewer, d.Developer, d.User)
	return s, m, why, nil
}

// one decides whose turn a task that has started, with no developer
// running, is, and wakes the developer with
// the one goal when it is the developer's. It reports whether a developer
// was woken.
func (d *Dispatcher) one(ctx context.Context, t state.Task, free bool) (bool, error) {
	s, m, why, err := d.look(ctx, t)
	if err != nil {
		// A task that cannot be read is left as it is: nothing in the store
		// changes on a guess.
		d.turns.keep(t.Name)
		return false, fmt.Errorf("reading the task: %w", err)
	}
	d.foundAt(t.Name, fmt.Sprintf("it is the turn of %s (%s)", m, why))
	// A developer that ended to wait is woken at its time, or earlier by
	// news; until then its turn is not the developer's for what the wait
	// itself leaves (waiting).
	var wakeTimer *state.Timer
	timedOut := false // the wake is for the time the developer asked for
	if tm, ok, err := d.Store.TimerOf(ctx, KindWake, t.Name); err != nil {
		return false, err
	} else if ok && !tm.Due.IsZero() && started(t.State) {
		if tm, err = d.markWait(ctx, tm, s); err != nil {
			return false, err
		}
		var wake, skip bool
		if m, why, wake, timedOut, skip = d.waiting(tm, s, m, why); skip {
			d.foundAt(t.Name, fmt.Sprintf("its developer waits until %s for %s", tm.Due.Format(time.RFC3339), WaitReason(tm)))
			d.Log.Debug("the developer waits", "task", t.Name, "until", tm.Due, "reason", WaitReason(tm))
			return false, nil
		} else if wake {
			wakeTimer = &tm
		}
	}
	if s.Unsettled() && (m == CI || m == Reviewer || m == User || m == Merge || m == Done || m == Stuck) {
		// GitHub has not worked out whether it conflicts: the turn may be
		// the developer's. Nothing is changed until it says.
		d.Log.Debug("GitHub has not worked out the merge yet", "task", t.Name)
		d.turns.keep(t.Name)
		return false, nil
	}
	switch {
	case m == Stuck:
		// The user's cage task retry, or a push, lifts it. As in any
		// other's turn, the head of the last wake is forgotten.
		if d.DryRun {
			if t.State != state.ReviewStuck {
				d.Log.Info("would move the task", "task", t.Name, "from", t.State, "to", state.ReviewStuck, "why", why)
			}
			return false, nil
		}
		if err := d.countCI(ctx, t, m); err != nil {
			return false, err
		}
		if err := d.Store.ForgetWakeHead(ctx, t.Name); err != nil {
			return false, err
		}
		if t.State == state.ReviewStuck {
			// Stuck before timers were kept: it gets its first now.
			_, _, err := d.armReviewRetry(ctx, t, false)
			return false, err
		}
		return false, d.stick(ctx, t, why)
	case t.State == state.ReviewStuck:
		// The head moved, or the give-up was forgotten: the task is open
		// again, and its turn is decided as any other's. One the user
		// retried since the round read it is pr_open already.
		if d.DryRun {
			d.Log.Info("would move the task", "task", t.Name, "from", t.State, "to", state.PROpen)
		} else if err := d.Store.PROpened(ctx, t.Name); err != nil && !errors.Is(err, state.ErrMove) {
			return false, err
		} else if err := d.Store.DropTimers(ctx, t.Name, KindReviewRetry); err != nil {
			// A push: the retries start again if the new head is given up on.
			return false, err
		} else {
			d.Log.Info("moved the task", "task", t.Name, "from", t.State, "to", state.PROpen, "turn", m)
		}
		t.State = state.PROpen
	}
	switch m {
	case CI, Reviewer, User, Merge, Done:
		// Someone else's turn. The count of wakes is never forgotten, but the head of the last wake is: the developer's turn
		// coming back on the same head is a new event, not a developer that
		// ended without a push.
		d.Log.Debug("someone else's turn", "task", t.Name, "turn", m, "why", why)
		d.tellLongTurn(ctx, t, s, m, why, d.held && m == Reviewer)
		if d.DryRun {
			return false, nil
		}
		if err := d.countCI(ctx, t, m); err != nil {
			return false, err
		}
		return false, d.Store.ForgetWakeHead(ctx, t.Name)
	case Developer, CIPassed:
	default:
		// A turn nobody listed is the developer's (Turn's rule).
		why = fmt.Sprintf("%s (an unknown turn %q)", why, m)
	}
	head := s.Heads()
	// What the last wake is compared with: the heads, and the reviewer's
	// change requests made on reading a head again at the developer's ask.
	// Such a request is a new event on the same heads, which may come
	// before this round sees the reviewer's turn between (cage review reads
	// the head again as soon as the ask is posted).
	// So is any request for changes that stands on a head: the developer
	// may have ended on that head with nothing left to do (as ready, or to
	// wait), and the request came after, with no round between that saw
	// someone else's turn.
	seen := head
	if r := d.rereads(s); r != "" && head != "" {
		seen += " " + r
	}
	if a := d.asks(s); a != "" && head != "" {
		seen += " " + a
	}
	w, err := d.Store.Wakes(ctx, t.Name)
	if err != nil {
		return false, err
	}
	// Waking does not mend the task when it was woken for the most times,
	// or when the head has not moved since a wake in which the developer
	// ran: it ended without a push, and would do the same again. A wake that
	// goes on with a run cage stopped, or one its model's usage limit cut
	// off, is not a new one: that run did not end of itself.
	// It is held to the limit only once wakes in which the developer did
	// not start have been counted after the stop.
	// A wake for CI's result on the heads the developer waited for CI on
	// is a new event, not a developer that ended without a push: the same
	// head does not stop it. One for CI that passed moves the task on, and
	// is neither counted nor held to the limit; one for CI that failed or
	// gave no result is.
	// A wake for CI that passed is counted after all when the heads have
	// not moved since the last wake in which the developer ran: it ended
	// to wait for CI again without a push, and would do so forever. Not
	// counted, it is held to the limit, as a stopped run is, only once
	// wakes in which the developer did not start have gone past it.
	// A wake for the time the developer asked for is what it asked for:
	// it is not counted, and is not a developer that ended without a
	// push, however often it waits on the same heads (the least wait keeps
	// it from being a loop). A wake that cancels the wait is counted as any.
	waited := len(t.CIHeads) > 0 || timedOut
	counted := !timedOut && (m != CIPassed || w.Head != "" && w.Head == seen)
	switch {
	case (w.Stopped || !counted) && w.N <= MaxWakes:
		if w.Stopped {
			why += "; your last run was cut off before it ended (cage stopped it, or its model's usage limit was used up), so check where that run left the work and go on; a command it had in the background ended with it, so run that again if you still need it"
		}
	case w.Stopped || !counted:
		return false, d.escalate(ctx, t, fmt.Sprintf("cage stopped waking the developer: it was woken %d times (a wake in which it did not start counts too: see the log), and it is still its turn (%s)", w.N, why))
	case w.N >= MaxWakes:
		return false, d.escalate(ctx, t, fmt.Sprintf("cage stopped waking the developer: it was woken %d times (a wake in which it did not start counts too: see the log), and it is still its turn (%s)", MaxWakes, why))
	case !waited && w.N > 0 && head != "" && w.Head == seen:
		return false, d.escalate(ctx, t, fmt.Sprintf("cage stopped waking the developer: it ended without a push (the heads of the task's branches are the same) after it was woken, and it is still its turn (%s)", why))
	}
	h, modelHeld := d.modelHoldNow(ctx, t.Name)
	if !free || modelHeld {
		d.Log.Debug("no free developer, or its model's limit is used up", "task", t.Name, "why", why)
		if modelHeld {
			d.foundAt(t.Name, h.Line(t.Name))
		}
		d.tellLongTurn(ctx, t, s, Developer, why, d.held || modelHeld || d.paused && !t.Extra)
		return false, nil
	}
	// The developer works again: nothing of the task is ready, and it waits
	// for CI on nothing, until it ends so again.
	if !d.DryRun && (len(t.ReadyHeads) > 0 || len(t.CIHeads) > 0) {
		if err := d.Store.ForgetReadyHead(ctx, t.Name); err != nil {
			return false, err
		}
	}
	pull := 0
	if len(s.Pulls) > 0 {
		pull = s.Pulls[0].Pull.Number
	}
	// The note is taken now, not read with the task: the operator may have
	// changed it, or taken it back, while GitHub was read, and one who takes
	// it back from here on is told that none waits. A wake that fails puts
	// it back. It decides nothing above: no developer is woken for a note
	// alone.
	if d.DryRun {
		t.Note, err = d.Store.NoteOf(ctx, t.Name)
	} else if t.Note, err = d.Store.TakeNote(ctx, t.Name); errors.Is(err, state.ErrNoNote) {
		err = nil
	}
	if err != nil {
		return false, err
	}
	recorded := make(chan struct{})
	defer close(recorded)
	wake := Wake{Task: t, Why: why, Pull: pull, Head: head, Message: Goal(t, s, why, d.Repo, d.Reviewer, d.Developer, d.User), Recorded: recorded}
	// The wait is over once the developer is woken: its timer goes before
	// the developer runs, which may end with a wait of its own at once. A
	// wake that fails puts it back.
	if wakeTimer != nil && !d.DryRun {
		if err := d.Store.DropTimers(ctx, t.Name, KindWake); err != nil {
			return false, errors.Join(err, d.Store.PutBackNote(context.WithoutCancel(ctx), t.Name, t.Note))
		}
	}
	if err := d.Actor.Wake(ctx, wake); err != nil {
		if !d.DryRun {
			if nerr := d.Store.PutBackNote(context.WithoutCancel(ctx), t.Name, t.Note); nerr != nil {
				err = errors.Join(err, nerr)
			}
		}
		d.tellLongTurn(ctx, t, s, Developer, fmt.Sprintf("%s; waking the developer fails: %v", why, err), false)
		if wakeTimer != nil && !d.DryRun {
			if _, serr := d.Store.SetTimer(context.WithoutCancel(ctx), *wakeTimer); serr != nil {
				err = errors.Join(err, serr)
			}
		}
		// A developer that ended before it took the task (claude not found)
		// is counted: it would fail the same way every round, and the count
		// sends the task to the user. It does not touch the head, because
		// the developer could not have pushed; one failure alone does not
		// stop the waking. Any other failure (a lock wait that timed out: it
		// may have started late) is not counted.
		if errors.Is(err, ErrNotStarted) && !d.DryRun {
			d.Log.Warn("the developer did not start; the wake is counted", "task", t.Name, "err", err)
			if rerr := d.Store.RecordWakeNotStarted(context.WithoutCancel(ctx), t.Name); rerr != nil {
				return false, errors.Join(fmt.Errorf("wake: %w", err), rerr)
			}
		}
		return false, fmt.Errorf("wake: %w", err)
	}
	if d.DryRun {
		return true, nil
	}
	// Recorded also when cage is stopping: the developer runs, and a stop of
	// it is recorded after this.
	return true, d.Store.RecordWake(context.WithoutCancel(ctx), t.Name, seen, counted)
}

// foundAt keeps what this round found a started task to be at.
func (d *Dispatcher) foundAt(task, at string) {
	if d.lastTurn == nil {
		d.lastTurn = map[string]string{}
	}
	d.lastTurn[task] = at
}

// countCI keeps since when a task whose developer ended as ready waits for
// CI, so that Turn gives CIWait and CIRunWait to it too: from the round that
// first sees CI with no result, not from the end, as CI may be run again on
// the head long after. A result ends the count. A developer that ended to
// wait for CI has its own (SetCIHeads).
func (d *Dispatcher) countCI(ctx context.Context, t state.Task, m Mover) error {
	switch {
	case len(t.CIHeads) > 0 || (m == CI) == !t.CISince.IsZero():
		return nil
	case m == CI:
		return d.Store.SetCISince(ctx, t.Name, t.Starts, d.now())
	}
	return d.Store.SetCISince(ctx, t.Name, t.Starts, time.Time{})
}

// rereads names the reviewer's change requests that answered the
// developer's ask to read a head again (review.Progress.Reread), on the
// task's open pull requests: "" when there is none.
func (d *Dispatcher) rereads(s TaskSnapshot) string {
	var out []string
	for _, p := range s.Pulls {
		pr := gate.PullRequest{Number: p.Pull.Number, HeadSHA: p.Pull.Head, Talk: p.Talk}
		if id := review.ProgressOf(pr, d.Reviewer, d.Developer, d.User).Reread; id != 0 {
			out = append(out, fmt.Sprintf("#%d:reread-%d", p.Pull.Number, id))
		}
	}
	return strings.Join(out, " ")
}

// started reports whether a task in st has started and not ended: a
// developer may run in it, and its pull request is read.
func started(st state.State) bool {
	return st == state.Running || st == state.PROpen || st == state.ReviewStuck
}

// stick moves the task to review_stuck, and tells the user.
func (d *Dispatcher) stick(ctx context.Context, t state.Task, why string) error {
	if err := d.Store.StuckOnReview(ctx, t.Name); err != nil {
		return err
	}
	n, delay, armErr := d.armReviewRetry(ctx, t, true)
	msg := why + "; the task is " + string(state.ReviewStuck) + ": cage task retry " + t.Name + " starts the reviewer on the head again"
	if delay > 0 {
		msg += fmt.Sprintf("; cage retries it in %s (retry %d of %d) if you do not", delay, n+1, len(ReviewRetryDelays))
	} else {
		msg += fmt.Sprintf("; cage retried it %d times and does not any more", len(ReviewRetryDelays))
	}
	d.Notify.Notify(ctx, t, notice.ReviewStuck, msg)
	return armErr
}

// escalate stops the waking of a task that waking does not mend: the task
// waits for a design decision, with why as its question, and the user is
// told.
func (d *Dispatcher) escalate(ctx context.Context, t state.Task, why string) error {
	if d.DryRun {
		d.Log.Info("would stop waking and ask for a design decision", "task", t.Name, "why", why)
		return nil
	}
	if err := d.Store.AskDesign(ctx, t.Name, why+"."); err != nil {
		return err
	}
	d.Notify.Notify(ctx, t, notice.DesignQuestion, why+"; the task waits for a design decision")
	return nil
}

// sync keeps the states of the tasks that have started in step with their
// pull requests, before the round decides what to start: a task
// whose pull request has merged or closed ends, and is cleaned as cage agent
// clean does, so that what depends on it can start; a running task with an
// open pull request becomes pr_open. A task in which a developer runs is left
// alone. A read that fails (a 502) leaves its task as it is, is logged, and
// the others go on; only the rate limit stops it, and is returned.
func (d *Dispatcher) sync(ctx context.Context) error {
	d.removeCancelled(ctx)
	if d.Pulls == nil {
		return nil
	}
	tasks, err := d.Store.List(ctx)
	if err != nil {
		d.Log.Warn("cannot read the tasks to keep them in step with GitHub", "err", err)
		return nil
	}
	for _, t := range tasks {
		if !started(t.State) {
			continue
		}
		busy, err := d.Busy(t.Name)
		if err != nil || busy {
			if err != nil {
				d.Log.Warn("cannot tell whether a developer runs", "task", t.Name, "err", err)
			}
			continue
		}
		end, err := TaskEnd(ctx, d.Pulls, d.Store, d.Repo, t.Name)
		if err != nil {
			var limit *gate.RateLimitError
			if errors.As(err, &limit) {
				return err
			}
			if !d.firstMove(t.Name, err) {
				d.Log.Warn("cannot read the pull requests of the task; it stays as it is", "task", t.Name, "err", err)
			}
			continue
		}
		switch end {
		case EndOpen:
			if t.State == state.Running {
				d.move(ctx, t, state.PROpen)
			}
		case EndMerged:
			d.move(ctx, t, state.Merged)
		case EndClosed:
			d.move(ctx, t, state.Closed)
		}
	}
	return nil
}

// removeCancelled removes what is left of the cancelled tasks, their
// worktrees and generated files: a cancel before cage 0.19.10 moved only
// the state, and a cancel that could not remove them leaves them. It reads
// nothing of GitHub, so it runs before the reads that may stop the round.
// A task the actor still has a run for is left to a later round (the lock
// is free between two of a run's sessions); so is one the Cleaner finds a
// developer in. A failure is logged once until it changes, and tried again
// each round.
func (d *Dispatcher) removeCancelled(ctx context.Context) {
	if d.DryRun || d.Cleaner == nil {
		return
	}
	tasks, err := d.Store.List(ctx)
	if err != nil {
		d.Log.Warn("cannot read the tasks to remove the cancelled ones' files", "err", err)
		return
	}
	for _, t := range tasks {
		if t.State != state.Cancelled {
			continue
		}
		if busy, err := d.Busy(t.Name); err != nil || busy {
			continue
		}
		_, err := d.Cleaner.Clean(ctx, t, state.Cancelled)
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != d.cleanFailed[t.Name] {
			if msg != "" {
				d.Log.Warn("cannot remove the files of the cancelled task", "task", t.Name, "err", err)
			}
			if d.cleanFailed == nil {
				d.cleanFailed = map[string]string{}
			}
			d.cleanFailed[t.Name] = msg
		}
	}
}

// move moves a task to the state its pull request says. A failure is
// logged, and the next round tries again.
func (d *Dispatcher) move(ctx context.Context, t state.Task, to state.State) {
	if d.DryRun {
		d.Log.Info("would move the task", "task", t.Name, "from", t.State, "to", to)
		return
	}
	var err error
	if to == state.PROpen {
		err = d.Store.PROpened(ctx, t.Name)
	} else {
		var done bool
		if done, err = d.Cleaner.Clean(ctx, t, to); err == nil && !done {
			return // a developer runs after all
		}
	}
	if err != nil {
		d.Log.Warn("cannot move the task", "task", t.Name, "to", to, "err", err)
		return
	}
	d.Log.Info("moved the task", "task", t.Name, "from", t.State, "to", to)
	if to == state.PROpen {
		return
	}
	if err := d.Store.DropTimers(ctx, t.Name); err != nil {
		d.Log.Warn("cannot drop the timers of the ended task", "task", t.Name, "err", err)
	}
	if to == state.Closed {
		d.tellBlocked(ctx, t)
	}
}

// tellBlocked tells the user of the tasks that wait on t, which ended
// without being merged: they do not start, and nothing else says so. It is
// told once, as the task ends; what waits on a cancelled one is told of
// later (tellNotStarting).
func (d *Dispatcher) tellBlocked(ctx context.Context, t state.Task) {
	tasks, err := d.Store.List(ctx)
	if err != nil {
		d.Log.Warn("cannot read the tasks that wait on the closed one", "task", t.Name, "err", err)
		return
	}
	for _, w := range tasks {
		if w.State != state.Waiting {
			continue
		}
		for _, dep := range w.DependsOn {
			if dep.Name == t.Name {
				d.Notify.Notify(ctx, w, notice.TaskBlocked, fmt.Sprintf("the task waits on %s, whose pull request was closed without a merge: it does not start. Take the dependency away (cage task depend %s --remove %s), make it wait on another task, or cancel it", t.Name, w.Name, t.Name))
			}
		}
	}
}

// recordPulls keeps the open pull requests of the started tasks in the
// state directory, drafts too and whether or not a developer runs: the
// screen shows them. A task whose pull requests cannot be read keeps what
// was last written of it, and the time written stays the old one then:
// the screen says how old what it shows is. Nothing here fails the round.
func (d *Dispatcher) recordPulls(ctx context.Context, tasks []state.Task) {
	if d.Pulls == nil || d.PullsDir == "" || d.DryRun {
		return
	}
	old, err := state.ReadOpenPulls(d.PullsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		d.Log.Warn("cannot read the pull requests kept for the screen; they are made afresh", "err", err)
	}
	var out []state.OpenPull
	stale := false
	for _, t := range tasks {
		if !started(t.State) {
			continue
		}
		branches, err := d.Pulls.TaskBranches(ctx, d.Repo, t.Name)
		var open []github.TaskPull
		if err == nil {
			open, err = d.Pulls.OpenTaskPulls(ctx, d.Repo, slices.Sorted(maps.Keys(branches)))
		}
		if err != nil {
			d.Log.Warn("cannot read the pull requests of the task for the screen", "task", t.Name, "err", err)
			var limit *gate.RateLimitError
			if errors.As(err, &limit) {
				return // the rest would fail as well; the file stays as it was
			}
			stale = true
			for _, p := range old.Pulls {
				if p.Task == t.Name {
					out = append(out, p)
				}
			}
			continue
		}
		for _, p := range open {
			out = append(out, state.OpenPull{Task: t.Name, Number: p.Number, Title: p.Title, Draft: p.Draft, URL: p.URL})
		}
	}
	if d.Events != nil && !stale { // a task not read keeps its subscriptions
		var numbers []int
		for _, p := range out {
			numbers = append(numbers, p.Number)
		}
		d.Events.Sync(ctx, numbers)
	}
	at := time.Now()
	if stale && !old.At.IsZero() {
		at = old.At
	}
	if err := state.WriteOpenPulls(d.PullsDir, state.OpenPulls{At: at, Pulls: out}); err != nil {
		d.Log.Warn("cannot keep the pull requests for the screen", "err", err)
	}
}
