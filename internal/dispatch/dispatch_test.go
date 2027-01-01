package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

var ctx = context.Background()

type fakeActor struct {
	mu     sync.Mutex
	starts []string
	wakes  []Wake
	err    error
}

func (a *fakeActor) Start(_ context.Context, t state.Task) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.starts = append(a.starts, t.Name)
	return a.err
}

func (a *fakeActor) Wake(_ context.Context, w Wake) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.wakes = append(a.wakes, w)
	return a.err
}

type fakeNotifier struct {
	told, what []string
	keys       map[string]bool
}

func (n *fakeNotifier) Notify(_ context.Context, t state.Task, _ notice.Kind, what string) {
	n.told = append(n.told, t.Name)
	n.what = append(n.what, what)
}

func (n *fakeNotifier) Remind(_ context.Context, task, what, _ string) error {
	n.told = append(n.told, task)
	n.what = append(n.what, what)
	return nil
}

func (n *fakeNotifier) NotifyOnce(ctx context.Context, t state.Task, k notice.Kind, key, what string) bool {
	if n.keys[key] {
		return true
	}
	if n.keys == nil {
		n.keys = map[string]bool{}
	}
	n.keys[key] = true
	n.Notify(ctx, t, k, what)
	return true
}

// reasonOf is a fake cause of the developer's turn, which the test sets:
// while it is on for a task, the task is the developer's turn, on its head.
// While none is on, the task is CI's turn.
type reasonOf struct {
	name string
	on   map[string]bool // by task name
	head string          // the head commit of the pull request
	err  error
}

// lookOf is a Dispatcher.Look over the fake causes.
func lookOf(rs []*reasonOf) func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
	return func(_ context.Context, t state.Task) (TaskSnapshot, Mover, string, error) {
		var names []string
		var s TaskSnapshot
		for _, r := range rs {
			if r.err != nil {
				return TaskSnapshot{}, "", "", r.err
			}
			if r.on[t.Name] {
				names = append(names, r.name)
				if len(s.Pulls) == 0 {
					s.Pulls = []Snapshot{{Pull: github.OpenPull{Number: 7, Head: r.head, Draft: true}}}
					if r.head != "" {
						s.Branches = map[string]string{agent.StackBranch(t.Name, 1): r.head}
					}
				}
			}
		}
		if len(names) == 0 {
			return TaskSnapshot{}, CI, "nothing holds", nil
		}
		return s, Developer, strings.Join(names, ", ") + " hold", nil
	}
}

type rig struct {
	d      *Dispatcher
	store  *state.Store
	actor  *fakeActor
	notify *fakeNotifier
	logs   *bytes.Buffer
	cfg    Config
	busy   map[string]bool
}

func newRig(t *testing.T, developers int, reasons ...*reasonOf) *rig {
	t.Helper()
	root := t.TempDir()
	st, err := state.Open(filepath.Join(root, "state"), filepath.Join(root, "state", "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{store: st, actor: &fakeActor{}, notify: &fakeNotifier{}, logs: &bytes.Buffer{}, busy: map[string]bool{}}
	r.cfg = Config{Developers: &developers, interval: time.Second}
	r.d = &Dispatcher{
		Store:  st,
		Config: func() (Config, error) { return r.cfg, nil },
		Look:   lookOf(reasons),
		Actor:  r.actor,
		Notify: r.notify,
		Busy:   func(name string) (bool, error) { return r.busy[name], nil },
		Repo:   "o/r",
		Log:    slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	return r
}

// add makes a task and moves it to st.
func (r *rig) add(t *testing.T, st state.State) string {
	t.Helper()
	tk, err := r.store.Add(ctx, "a task", "")
	if err != nil {
		t.Fatal(err)
	}
	switch st {
	case state.Waiting:
	case state.Running, state.PROpen:
		// Nothing moves a task to pr_open yet (a later part does, from
		// GitHub); the dispatcher treats the two alike.
		if err := r.store.Start(ctx, tk.Name); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("state %s", st)
	}
	return tk.Name
}

func (r *rig) state(t *testing.T, name string) state.State {
	t.Helper()
	tk, err := r.store.Get(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	return tk.State
}

// The number of developers is the setting, and tasks that
// wait for a review or for the user do not count; the setting is read again
// each round.
func TestStartsAsManyAsTheSettingAllows(t *testing.T) {
	r := newRig(t, 2)
	a, b, c := r.add(t, state.Waiting), r.add(t, state.Waiting), r.add(t, state.Waiting)
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.actor.starts; len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("started %v, want %s and %s, the oldest", got, a, b)
	}
	// The setting grows without a restart.
	n := 3
	r.cfg.Developers = &n
	r.actor.starts = nil
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.starts) != 3 {
		t.Errorf("after the setting grew, started %v", r.actor.starts)
	}
	_ = c
}

func TestRunningDevelopersTakeSlotsAndWaitingOnesDoNot(t *testing.T) {
	r := newRig(t, 2)
	running := r.add(t, state.Running)
	r.busy[running] = true
	waitsForReview := r.add(t, state.PROpen) // no developer runs in it
	waiting := r.add(t, state.Waiting)
	other := r.add(t, state.Waiting)
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.actor.starts; len(got) != 1 || got[0] != waiting {
		t.Errorf("started %v, want only %s (one developer runs; %s and %s do not count)", got, waiting, waitsForReview, other)
	}
	zero := 0
	r.cfg.Developers = &zero
	r.actor.starts = nil
	if err := r.d.Round(ctx); err != nil || len(r.actor.starts) != 0 {
		t.Errorf("developers: 0 started %v, %v", r.actor.starts, err)
	}
}

// A developer that was started holds the task's lock before the task is
// running (its worktree is made in between): a round in that time does not
// start it again, and counts its place.
func TestATaskThatIsStartingIsNotStartedAgain(t *testing.T) {
	r := newRig(t, 2)
	starting, next, last := r.add(t, state.Waiting), r.add(t, state.Waiting), r.add(t, state.Waiting)
	r.busy[starting] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.actor.starts; len(got) != 1 || got[0] != next {
		t.Errorf("started %v, want only %s (%s is starting, and %s has no place)", got, next, starting, last)
	}
	// In the extra place it takes none of the setting's.
	r.extra(t, starting)
	r.actor.starts = nil
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.actor.starts; len(got) != 2 || got[0] != next || got[1] != last {
		t.Errorf("beside a starting extra task, started %v, want %s and %s", got, next, last)
	}
}

// A waiting task whose lock cannot be looked at (it has none before its
// first start) is started all the same.
func TestAWaitingTaskWithoutALockIsStarted(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.Waiting)
	r.d.Busy = func(string) (bool, error) { return false, errors.New("no task") }
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.actor.starts; len(got) != 1 || got[0] != n {
		t.Errorf("started %v, want %s", got, n)
	}
}

func TestBusyThatCannotBeToldTakesTheSlot(t *testing.T) {
	r := newRig(t, 1)
	r.add(t, state.Running)
	r.d.Busy = func(string) (bool, error) { return false, errors.New("boom") }
	r.add(t, state.Waiting)
	if err := r.d.Round(ctx); err != nil || len(r.actor.starts) != 0 {
		t.Errorf("started %v on a guess, %v", r.actor.starts, err)
	}
}

// Only the tasks Startable returns are started, in its order: one
// that depends on a task not merged is held back.
func TestRoundStartsOnlyWhatIsStartable(t *testing.T) {
	r := newRig(t, 3)
	parent := r.add(t, state.Waiting)
	held, err := r.store.AddAt(ctx, "child", "", state.Place{}, []string{parent})
	if err != nil {
		t.Fatal(err)
	}
	free := r.add(t, state.Waiting)
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	got := r.actor.starts
	if len(got) != 2 || got[0] != parent || got[1] != free {
		t.Errorf("started %v, want %s then %s (not %s)", got, parent, free, held.Name)
	}
}

// The developer's turn wakes the developer
// once, with the one goal; someone else's turn wakes nobody.
func TestWakeMessages(t *testing.T) {
	conflict := &reasonOf{name: "conflict", on: map[string]bool{}}
	ci := &reasonOf{name: "ci", on: map[string]bool{}}
	r := newRig(t, 2, conflict, ci)
	both, others := r.add(t, state.PROpen), r.add(t, state.PROpen)
	conflict.on[both], ci.on[both] = true, true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.wakes) != 1 {
		t.Fatalf("woke %d developers, want 1 (someone else's turn wakes nobody; %s is CI's)", len(r.actor.wakes), others)
	}
	w := r.actor.wakes[0]
	if w.Task.Name != both || w.Pull != 7 || w.Why != "conflict, ci hold" {
		t.Errorf("woke %+v", w)
	}
	for _, want := range []string{"You are woken for task " + both + ": conflict, ci hold.", "- ready:", "- question:", "It is a draft."} {
		if !strings.Contains(w.Message, want) {
			t.Errorf("the message lacks %q:\n%s", want, w.Message)
		}
	}
}

func TestAWakeNeedsAFreeDeveloper(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}}
	r := newRig(t, 1, ci)
	busy := r.add(t, state.Running)
	r.busy[busy] = true
	idle := r.add(t, state.PROpen)
	ci.on[idle] = true
	if err := r.d.Round(ctx); err != nil || len(r.actor.wakes) != 0 {
		t.Fatalf("woke %v with no free developer, %v", r.actor.wakes, err)
	}
	r.busy[busy] = false
	if err := r.d.Round(ctx); err != nil || len(r.actor.wakes) != 1 {
		t.Fatalf("woke %v with a free developer, %v", r.actor.wakes, err)
	}
}

// A turn of the developer's that is not mended after MaxWakes wakes stops the
// waking, and the task waits for a design decision; the counts are in the
// store, so a new dispatcher goes on from them.
func TestAReasonThatIsNotMendedEndsAsADesignQuestion(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	for i := range MaxWakes {
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
		if len(r.actor.wakes) != i+1 {
			t.Fatalf("round %d: woke %d times", i+1, len(r.actor.wakes))
		}
		if i == 1 {
			// A restart loses nothing: a new dispatcher, the same store.
			d := *r.d
			d.last = nil
			r.d = &d
		}
	}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.wakes) != MaxWakes {
		t.Errorf("woke %d times, want %d and then stop", len(r.actor.wakes), MaxWakes)
	}
	if got := r.state(t, name); got != state.DesignQuestion {
		t.Errorf("the task is %s, want design_question", got)
	}
	if len(r.notify.told) != 1 || r.notify.told[0] != name {
		t.Errorf("the user was told %v", r.notify.told)
	}
	// Nobody is woken for a task that waits for a decision.
	if err := r.d.Round(ctx); err != nil || len(r.actor.wakes) != MaxWakes || len(r.notify.told) != 1 {
		t.Errorf("a design question was woken again: %d wakes, %v", len(r.actor.wakes), err)
	}
}

// A count is never forgotten by the dispatcher: a developer's turn that goes away and
// comes back adds to the same count, and the task asks for a design decision
// once it reaches MaxWakes.
func TestACountIsNeverForgotten(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	for i := range MaxWakes - 1 {
		ci.on[name] = true
		ci.head = fmt.Sprint("h", i)
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ci.on[name] = false // gone: the count stays
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.store.Wakes(ctx, name); got.N != MaxWakes-1 {
		t.Fatalf("wakes = %v: the count changed while the reason was gone", got)
	}
	ci.on[name] = true // comes back
	ci.head = "last-but-one"
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	ci.head = "last"
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.state(t, name); got != state.DesignQuestion || len(r.actor.wakes) != MaxWakes {
		t.Errorf("the task is %s after %d wakes, want design_question after %d", got, len(r.actor.wakes), MaxWakes)
	}
}

func TestAReasonThatCannotBeToldLeavesTheTask(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	ci.err = errors.New("GitHub is down")
	err := r.d.Round(ctx)
	if err == nil || !strings.Contains(err.Error(), "GitHub is down") {
		t.Fatalf("Round = %v", err)
	}
	if got, _ := r.store.Wakes(ctx, name); got.N != 1 {
		t.Errorf("wakes = %v: a failed read changed the count", got)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}}
	r := newRig(t, 2, ci)
	r.d.DryRun = true
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	for range MaxWakes + 2 {
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.state(t, name); got != state.Running {
		t.Errorf("a dry run moved the task to %s", got)
	}
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{}) {
		t.Errorf("a dry run counted wakes: %v", got)
	}
	// Nothing was counted, so the reason is never "not mended".
	if len(r.notify.told) != 0 || len(r.actor.wakes) != MaxWakes+2 {
		t.Errorf("told %v; woke %d times", r.notify.told, len(r.actor.wakes))
	}
}

func TestAFailedStartOrWakeDoesNotStopTheRound(t *testing.T) {
	r := newRig(t, 3)
	r.add(t, state.Waiting)
	r.add(t, state.Waiting)
	r.actor.err = errors.New("cannot start")
	err := r.d.Round(ctx)
	if err == nil || len(r.actor.starts) != 2 {
		t.Errorf("Round = %v after %d starts, want both tried", err, len(r.actor.starts))
	}
}

// The config: a bad file leaves the last good one in force, and what is
// fixed at start is not changed by it.
func TestConfigIsReadEachRound(t *testing.T) {
	r := newRig(t, 1)
	r.add(t, state.Waiting)
	r.add(t, state.Waiting)
	good := r.d.Config
	r.d.Config = func() (Config, error) { return Config{}, errors.New("half written") }
	if err := r.d.Round(ctx); err == nil {
		t.Fatal("the first config was not read, and Round did not fail")
	}
	r.d.Config = good
	if err := r.d.Round(ctx); err != nil || len(r.actor.starts) != 1 {
		t.Fatalf("Round = %v, started %v", err, r.actor.starts)
	}
	r.d.Config = func() (Config, error) { return Config{}, errors.New("half written") }
	r.actor.starts = nil
	if err := r.d.Round(ctx); err != nil || len(r.actor.starts) != 1 {
		t.Errorf("with a broken file: %v, started %v; want the last config's 1", err, r.actor.starts)
	}
	if !strings.Contains(r.logs.String(), "using the last one") {
		t.Errorf("log:\n%s", r.logs)
	}
	r.d.Config = func() (Config, error) {
		c := r.cfg
		c.Repository = "o/other"
		return c, nil
	}
	_ = r.d.Round(ctx)
	_ = r.d.Round(ctx)
	if n := strings.Count(r.logs.String(), "restart to apply it"); n != 1 {
		t.Errorf("warned %d times of a change of what is fixed, want once", n)
	}
}

// GitHub's rate limit makes the loop wait and log, not fail.
func TestRunWaitsForTheRateLimit(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	r := newRig(t, 1)
	r.d.Look = func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return TaskSnapshot{}, "", "", &gate.RateLimitError{Reset: time.Now().Add(50 * time.Millisecond)}
		}
		return TaskSnapshot{}, CI, "", nil
	}
	r.cfg.interval = time.Hour // only the limit's reset can start the next round
	r.add(t, state.PROpen)
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.d.Run(c) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := calls
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the loop did not try again after the limit's reset")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v, want nil at the end of ctx", err)
	}
	if !strings.Contains(r.logs.String(), "waiting for GitHub's rate limit") {
		t.Errorf("log:\n%s", r.logs)
	}
}

func TestRunFailsIfTheFirstConfigCannotBeRead(t *testing.T) {
	r := newRig(t, 1)
	r.d.Config = func() (Config, error) { return Config{}, errors.New("no file") }
	if err := r.d.Run(ctx); err == nil || !strings.Contains(err.Error(), "no file") {
		t.Errorf("Run = %v", err)
	}
}

// The whole frame once: a file, the real store, a task that is someone
// else's turn, the logging actor. It starts as many as the file says and
// wakes nobody.
func TestEndToEnd(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dispatch.yaml")
	write := func(developers int) {
		t.Helper()
		y := fmt.Sprintf("agent: agent.yaml\nprompt: developer.md\nrepository: o/r\nreviewer: yagihash-cage-reviewer\nuser: yagihash\ndevelopers: %d\ninterval: 5s\n", developers)
		if err := os.WriteFile(path, []byte(y), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(1)
	st, err := state.Open(filepath.Join(dir, "state"), filepath.Join(dir, "state", "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var names []string
	for range 3 {
		tk, err := st.Add(ctx, "work", "")
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tk.Name)
	}
	if err := st.Start(ctx, names[0]); err != nil { // a task in review: no developer runs
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	d := &Dispatcher{
		Store:  st,
		Config: func() (Config, error) { return LoadConfig(path) },
		Look: func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
			return TaskSnapshot{}, Reviewer, "", nil
		},
		Actor:  LogActor{log},
		Notify: LogNotifier{log},
		Busy:   func(string) (bool, error) { return false, nil },
		Repo:   "o/r",
		Log:    log,
	}
	if err := d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if strings.Count(out, "would start the developer") != 1 || !strings.Contains(out, names[1]) || strings.Contains(out, names[2]) {
		t.Errorf("one developer was to start, on %s:\n%s", names[1], out)
	}
	if strings.Contains(out, "would wake") {
		t.Errorf("someone else's turn woke a developer:\n%s", out)
	}
	// The file is read again: two developers now.
	write(2)
	logs.Reset()
	if err := d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(logs.String(), "would start the developer"); n != 2 {
		t.Errorf("after the setting changed, %d starts:\n%s", n, logs.String())
	}
}

// A developer is woken once on a head commit. If it ends without a
// push, it is still its turn on the same head, and the task goes
// at once to waiting for a design decision; a push makes a new head, and the
// developer is woken again, with the count going on.
func TestWakesOncePerHead(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	round := func() {
		t.Helper()
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	round() // woken on aaa
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{N: 1, Head: "aaa"}) {
		t.Fatalf("wakes = %v", got)
	}
	ci.head = "bbb" // it pushed, and the reason holds again
	round()
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{N: 2, Head: "bbb"}) || len(r.actor.wakes) != 2 {
		t.Fatalf("wakes = %v after %d wakes", got, len(r.actor.wakes))
	}
	round() // it did not push: same head
	if len(r.actor.wakes) != 2 || len(r.notify.told) != 1 {
		t.Errorf("woke %d times, told %v; want 2 and one telling", len(r.actor.wakes), r.notify.told)
	}
	if got := r.state(t, name); got != state.DesignQuestion {
		t.Errorf("the task is %s, want %s", got, state.DesignQuestion)
	}
}

// A run cage stopped is gone on with on the same head, also at the limit
// of wakes, and that wake is not counted; the wake after it is held to both
// again.
func TestAStoppedRunIsGoneOnWith(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	round := func() {
		t.Helper()
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for i := range MaxWakes {
		ci.head = fmt.Sprint("h", i)
		round()
	}
	if err := r.store.RecordStopped(ctx, name); err != nil {
		t.Fatal(err)
	}
	round() // same head, at the limit: goes on with the stopped run
	if got := r.state(t, name); got == state.DesignQuestion || len(r.actor.wakes) != MaxWakes+1 {
		t.Fatalf("the task is %s after %d wakes, want %d wakes and no design question", got, len(r.actor.wakes), MaxWakes+1)
	}
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{N: MaxWakes, Head: ci.head}) {
		t.Errorf("wakes = %v", got)
	}
	if msg := r.actor.wakes[MaxWakes].Message; !strings.Contains(msg, "your last run was cut off") || !strings.Contains(msg, "a command it had in the background ended with it") {
		t.Errorf("the wake does not say the run was stopped:\n%s", msg)
	}
	ci.head = "new"
	round()
	if got := r.state(t, name); got != state.DesignQuestion || len(r.actor.wakes) != MaxWakes+1 {
		t.Errorf("the task is %s after %d wakes, want design_question", got, len(r.actor.wakes))
	}
}

// A stopped run whose developer cannot start is not woken forever: the
// wakes in which it did not start are counted past the limit.
func TestAStoppedRunThatCannotStartReachesTheLimit(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.store.RecordStopped(ctx, name); err != nil {
		t.Fatal(err)
	}
	r.actor.err = fmt.Errorf("%w: claude not found", ErrNotStarted)
	for range MaxWakes + 1 {
		r.d.Round(ctx)
	}
	if got := r.state(t, name); got != state.DesignQuestion || len(r.actor.wakes) != MaxWakes+1 {
		t.Errorf("the task is %s after %d wakes, want design_question after %d", got, len(r.actor.wakes), MaxWakes+1)
	}
}

// Someone else's turn forgets the stopped run: the developer's next turn is
// new work, counted and held to the same head.
func TestSomeoneElsesTurnForgetsAStoppedRun(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.store.RecordStopped(ctx, name); err != nil {
		t.Fatal(err)
	}
	ci.on[name] = false // someone else's turn
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	ci.on[name] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{N: 2, Head: "aaa"}) {
		t.Errorf("wakes = %v", got)
	}
	if msg := r.actor.wakes[1].Message; strings.Contains(msg, "your last run was cut off") {
		t.Errorf("a new turn was told of the stopped run:\n%s", msg)
	}
}

// The count and the head are the task's, not a reason's: a task still the developer's on the head
// it was woken at goes to a design question, whichever reason holds now.
func TestOneReasonUnmovedStopsTheWake(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	cf := &reasonOf{name: "conflict", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci, cf)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	cf.on[name] = true // new reason on the same head: it was not woken for it
	if err := r.d.Round(ctx); err != nil || len(r.actor.wakes) != 1 {
		t.Fatalf("Round = %v, %d wakes: ci holds on the same head, so no wake", err, len(r.actor.wakes))
	}
	if got := r.state(t, name); got != state.DesignQuestion {
		t.Errorf("the task is %s", got)
	}
}

// A dry run changes nothing in the store, and says what it would do.
func TestDryRunDoesNotKeepHeads(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci)
	r.d.DryRun = true
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	for range 2 {
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{}) || len(r.actor.wakes) != 2 {
		t.Errorf("wakes %v, %d woken", got, len(r.actor.wakes))
	}
}

// The count of a reason that is only absent for a while (CI pending after a
// push) is kept, so a ci-ok that never passes still reaches MaxWakes.
func TestAFlappingReasonStillReachesTheLimit(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	for i := range MaxWakes {
		ci.on[name] = true
		ci.head = fmt.Sprint("h", i)
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
		ci.on[name] = false // pending after the push
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ci.on[name] = true
	ci.head = "last"
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.state(t, name); got != state.DesignQuestion || len(r.actor.wakes) != MaxWakes {
		t.Errorf("the task is %s after %d wakes, want design_question after %d", got, len(r.actor.wakes), MaxWakes)
	}
}

// A change of what is fixed at start is warned of each time it differs from
// the start values, also after it went back.
func TestWarnsAgainAfterTheConfigWentBack(t *testing.T) {
	r := newRig(t, 1)
	var cur Config
	r.d.Config = func() (Config, error) { return cur, nil }
	round := func(c Config) {
		t.Helper()
		cur = c
		r.logs.Reset()
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	a, b := r.cfg, r.cfg
	b.Agent = "other"
	round(a)
	for i, c := range []Config{b, a, b} {
		round(c)
		if got := strings.Contains(r.logs.String(), "what is fixed at start"); got != (c.Agent == "other") {
			t.Errorf("step %d: warned = %v", i, got)
		}
	}
	// events is read when cage up starts: turning it off is warned of too.
	off := false
	e := a
	e.Events = &off
	round(e)
	if !strings.Contains(r.logs.String(), "what is fixed at start") {
		t.Error("a change of events was not warned of")
	}
	// The GitHub client that reads CI is made at start: a change of the
	// CI's settings is warned of too.
	for name, c := range map[string]func(*Config){
		"ci.check":    func(c *Config) { c.CI.Check = "other" },
		"ci.app":      func(c *Config) { c.CI.App = "other" },
		"ci_workflow": func(c *Config) { c.CIWorkflow = ".github/workflows/other.yml" },
	} {
		round(a)
		ci := a
		c(&ci)
		round(ci)
		if !strings.Contains(r.logs.String(), "what is fixed at start") {
			t.Errorf("a change of %s was not warned of", name)
		}
	}
}

// A reason that went away and comes back on the same head is a new event:
// the developer is woken again, not taken to have ended without a push.
func TestAReasonBackOnTheSameHeadWakesAgain(t *testing.T) {
	ch := &reasonOf{name: "changes", on: map[string]bool{}, head: "H"}
	r := newRig(t, 2, ch)
	name := r.add(t, state.PROpen)
	ch.on[name] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	ch.on[name] = false // approved on H
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	ch.on[name] = true // a new request on H
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.state(t, name); got == state.DesignQuestion || len(r.actor.wakes) != 2 {
		t.Errorf("the task is %s after %d wakes, want 2 wakes and no design question", got, len(r.actor.wakes))
	}
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{N: 2, Head: "H"}) {
		t.Errorf("wakes = %v", got)
	}
}

// Wakes are counted per task: different reasons add to one count, and the
// task goes to a design question after MaxWakes wakes in all.
func TestTheCountIsTheTasks(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}}
	cf := &reasonOf{name: "conflict", on: map[string]bool{}}
	r := newRig(t, 2, ci, cf)
	name := r.add(t, state.PROpen)
	for i := range MaxWakes + 1 {
		ci.on[name], cf.on[name] = i%2 == 0, i%2 == 1
		ci.head, cf.head = fmt.Sprint("h", i), fmt.Sprint("h", i)
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.state(t, name); got != state.DesignQuestion || len(r.actor.wakes) != MaxWakes {
		t.Errorf("the task is %s after %d wakes, want design_question after %d", got, len(r.actor.wakes), MaxWakes)
	}
}

// A wake whose developer ended before it took the task is counted, and
// does not touch the head: it does not go to the user at the first failure,
// as a developer that ran and did not push would, but the count stops it.
func TestAWakeThatDidNotStartIsCounted(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	r.actor.err = fmt.Errorf("%w: claude not found", ErrNotStarted)
	for i := range MaxWakes {
		if err := r.d.Round(ctx); err == nil || !errors.Is(err, ErrNotStarted) {
			t.Fatalf("round %d = %v", i, err)
		}
		if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{N: i + 1}) {
			t.Fatalf("round %d: wakes = %v", i, got)
		}
	}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.state(t, name); got != state.DesignQuestion || len(r.actor.wakes) != MaxWakes {
		t.Errorf("the task is %s after %d wakes, want design_question after %d", got, len(r.actor.wakes), MaxWakes)
	}
}

// A wake that did not start between two in which the developer ran keeps
// the head of the first: a developer that ran on it and did not push is
// still seen.
func TestAWakeThatDidNotStartKeepsTheHead(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	// The head is the same, so the next round would ask the user; a wake
	// that did not start is recorded as the dispatcher would.
	if err := r.store.RecordWakeNotStarted(ctx, name); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{N: 2, Head: "aaa"}) {
		t.Fatalf("wakes = %v", got)
	}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.state(t, name); got != state.DesignQuestion || len(r.actor.wakes) != 1 {
		t.Errorf("the task is %s after %d wakes", got, len(r.actor.wakes))
	}
}

// Any other failure of a wake (a lock wait that timed out: the developer may
// have started late) is not counted.
func TestAFailedWakeIsNotCounted(t *testing.T) {
	ci := &reasonOf{name: "ci", on: map[string]bool{}, head: "aaa"}
	r := newRig(t, 2, ci)
	name := r.add(t, state.PROpen)
	ci.on[name] = true
	r.actor.err = errors.New("the lock wait timed out")
	if err := r.d.Round(ctx); err == nil {
		t.Fatal("a failed wake was not reported")
	}
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{}) {
		t.Errorf("wakes = %v", got)
	}
}

// A head on which GitHub has not worked out the merge is left alone when it
// looks like someone else's turn: the head of the last wake is kept.
func TestAnUnsettledMergeChangesNothing(t *testing.T) {
	r := newRig(t, 2)
	n := r.add(t, state.PROpen)
	if err := r.store.RecordWake(ctx, n, "h1", true); err != nil {
		t.Fatal(err)
	}
	r.d.Look = func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{Pulls: []Snapshot{{Unsettled: true}}}, Reviewer, "", nil
	}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if w, _ := r.store.Wakes(ctx, n); w != (state.WakeCount{N: 1, Head: "h1"}) {
		t.Errorf("wakes = %+v", w)
	}
}

// A turn nobody listed is the developer's.
func TestAnUnknownTurnWakesTheDeveloper(t *testing.T) {
	r := newRig(t, 2)
	r.add(t, state.PROpen)
	r.d.Look = func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{}, "", "odd", nil
	}
	if err := r.d.Round(ctx); err != nil || len(r.actor.wakes) != 1 {
		t.Errorf("Round = %v, %d wakes", err, len(r.actor.wakes))
	}
}

// A head cage review gave up on makes the
// task review_stuck once, and the user is told; nobody is woken. Once the
// give-up is lifted, the task is pr_open again and its turn is decided.
func TestAGiveUpMakesTheTaskReviewStuck(t *testing.T) {
	r := newRig(t, 2)
	n := r.add(t, state.PROpen)
	if err := r.store.RecordWake(ctx, n, "h1", true); err != nil {
		t.Fatal(err)
	}
	m := Stuck
	r.d.Look = func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
		return TaskSnapshot{Pulls: []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "h1"}}}, Branches: map[string]string{"b": "h1"}}, m, "cage review gave up on the head", nil
	}
	for i := 0; i < 2; i++ {
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := r.store.Get(ctx, n)
	if got.State != state.ReviewStuck || len(r.actor.wakes) != 0 || len(r.notify.told) != 1 {
		t.Errorf("task %s, %d wakes, told %v", got.State, len(r.actor.wakes), r.notify.told)
	}
	// As in any other's turn, the head of the last wake is forgotten.
	if w, _ := r.store.Wakes(ctx, n); w.Head != "" {
		t.Errorf("wakes = %+v", w)
	}
	m = Reviewer
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.store.Get(ctx, n); got.State != state.PROpen {
		t.Errorf("after the give-up was lifted: %s", got.State)
	}
}

// waitsForCI makes the task's developer one that ended while CI runs on
// head h of its pull request 7.
func (r *rig) waitsForCI(t *testing.T, name, h string) {
	t.Helper()
	tk, _ := r.store.Get(ctx, name)
	if err := r.store.SetCIHeads(ctx, name, []state.Pull{{Number: 7, Branch: agent.StackBranch(name, 1), Head: h}}, tk.Starts, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// lookAs is a Look that says m on head h for every task.
func lookAs(m *Mover, h *string) func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
	return func(_ context.Context, t state.Task) (TaskSnapshot, Mover, string, error) {
		s := TaskSnapshot{Pulls: []Snapshot{{Pull: github.OpenPull{Number: 7, Head: *h, Draft: true}}}, Branches: map[string]string{agent.StackBranch(t.Name, 1): *h}}
		return s, *m, string(*m), nil
	}
}

// A wake for CI that passed on the heads waited for CI on is not counted,
// nor held to the limit; one for CI that failed is counted, and the same
// head does not stop either.
func TestWakesForCIOnTheHeadsWaitedOn(t *testing.T) {
	r := newRig(t, 2)
	name := r.add(t, state.PROpen)
	m, h := CIPassed, "h1"
	r.d.Look = lookAs(&m, &h)
	for i := range MaxWakes + 2 {
		h = fmt.Sprint("h", i) // a push each time
		r.waitsForCI(t, name, h)
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.state(t, name); got == state.DesignQuestion || len(r.actor.wakes) != MaxWakes+2 {
		t.Fatalf("the task is %s after %d wakes", got, len(r.actor.wakes))
	}
	if got, _ := r.store.Wakes(ctx, name); got != (state.WakeCount{N: 0, Head: h}) {
		t.Errorf("wakes for CI that passed = %v", got)
	}
	// CI failed on the same head, again and again: counted, up to the
	// limit, and not stopped by the same head.
	m = Developer
	for range MaxWakes + 1 {
		r.waitsForCI(t, name, h)
		r.d.Round(ctx)
	}
	if got := r.state(t, name); got != state.DesignQuestion || len(r.actor.wakes) != 2*MaxWakes+2 {
		t.Errorf("the task is %s after %d wakes, want design_question after %d", got, len(r.actor.wakes), 2*MaxWakes+2)
	}
}

// A task whose developer waits for CI holds a developer's place: it is
// woken when CI ends though the others fill the rest, and no new task
// starts in its place.
func TestATaskThatWaitsForCIHoldsAPlace(t *testing.T) {
	r := newRig(t, 2)
	runs := r.add(t, state.Running)
	r.busy[runs] = true
	waits := r.add(t, state.PROpen)
	r.add(t, state.Waiting) // would start in a free place
	m, h := CI, "h1"
	r.d.Look = lookAs(&m, &h)
	r.waitsForCI(t, waits, h)
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.starts) != 0 {
		t.Errorf("started %v in the place of the task that waits for CI", r.actor.starts)
	}
	m = CIPassed
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.wakes) != 1 || r.actor.wakes[0].Task.Name != waits || len(r.actor.starts) != 0 {
		t.Errorf("wakes %d, starts %v", len(r.actor.wakes), r.actor.starts)
	}
}

// A developer that ends to wait for CI again with no push, on CI that
// passed, is woken counted, and reaches the limit; so does one that cannot
// start.
func TestWakesForCIThatPassedDoNotGoOnForever(t *testing.T) {
	for name, notStarted := range map[string]bool{"no push": false, "cannot start": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, 2)
			task := r.add(t, state.PROpen)
			m, h := CIPassed, "h1"
			r.d.Look = lookAs(&m, &h)
			if notStarted {
				r.actor.err = fmt.Errorf("%w: claude not found", ErrNotStarted)
			}
			for range MaxWakes + 3 {
				if r.state(t, task) == state.DesignQuestion {
					break
				}
				r.waitsForCI(t, task, h)
				r.d.Round(ctx)
			}
			if got := r.state(t, task); got != state.DesignQuestion {
				t.Errorf("the task is %s after %d wakes", got, len(r.actor.wakes))
			}
		})
	}
}

// developers: 0 pauses the wakes of tasks that wait for CI too, and no more
// developers run than it allows.
func TestATaskThatWaitsForCIKeepsToTheDevelopers(t *testing.T) {
	r := newRig(t, 1)
	a, b := r.add(t, state.PROpen), r.add(t, state.PROpen)
	m, h := CIPassed, "h1"
	r.d.Look = lookAs(&m, &h)
	r.waitsForCI(t, a, h)
	r.waitsForCI(t, b, h)
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.wakes) != 1 {
		t.Errorf("%d woken with one developer", len(r.actor.wakes))
	}
	zero := 0
	r.cfg.Developers = &zero
	r.actor.wakes = nil
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.actor.wakes) != 0 {
		t.Errorf("%d woken with developers: 0", len(r.actor.wakes))
	}
}

// A developer that ended to wait for CI after the round listed the tasks
// is read again: its turn is CI's, not the developer's.
func TestARoundReadsAnEndedTaskAgain(t *testing.T) {
	r := newRig(t, 2)
	n := r.add(t, state.PROpen)
	r.d.Busy = func(name string) (bool, error) {
		// The developer ends between the list and this look.
		if tk, _ := r.store.Get(ctx, name); len(tk.CIHeads) == 0 {
			r.waitsForCI(t, name, "h1")
		}
		return false, nil
	}
	var saw state.Task
	r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		saw = tk
		return TaskSnapshot{}, CI, "ci", nil
	}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if saw.Name != n || len(saw.CIHeads) == 0 {
		t.Errorf("the turn was decided on %+v", saw)
	}
}

// A wake forgets the heads waited for CI on: the task no longer waits.
func TestAWakeForgetsTheCIWait(t *testing.T) {
	r := newRig(t, 1)
	n := r.add(t, state.PROpen)
	m, h := CIPassed, "h1"
	r.d.Look = lookAs(&m, &h)
	r.waitsForCI(t, n, h)
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.store.Get(ctx, n); len(r.actor.wakes) != 1 || len(got.CIHeads) != 0 || !got.CISince.IsZero() {
		t.Errorf("%d wakes, and the task waits for CI on %v since %v", len(r.actor.wakes), got.CIHeads, got.CISince)
	}
}

// A developer that answers the reviewer's change request without a push,
// and asks it to read the head again, is not taken to have ended without a
// push: it is the reviewer's turn, and its next change request on the same
// head wakes the developer again. An answer without the ask is a developer
// that ended without a push.
func TestAnAnswerWithoutAPushWaitsForTheReviewer(t *testing.T) {
	const rev, dev, usr = "rev[bot]", "dev[bot]", "usr"
	for _, c := range []struct {
		answer string
		wakes  int
		want   state.State
	}{
		{"<!-- cage:rereview -->\nthe loop is bounded", 2, state.Running},
		{"the loop is bounded", 1, state.DesignQuestion},
	} {
		r := newRig(t, 2)
		name := r.add(t, state.PROpen)
		changes := gate.Talk{Login: rev, State: "CHANGES_REQUESTED", CommitID: "H", ReviewID: 1}
		talk := []gate.Talk{changes}
		r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
			s := TaskSnapshot{
				Pulls:    []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "H"}, CI: github.CIResult{State: github.CIPassed}, Talk: talk}},
				Branches: map[string]string{agent.StackBranch(tk.Name, 1): "H"},
			}
			m, why := TaskTurn(tk, s, rev, dev, usr)
			return s, m, why, nil
		}
		endReady := func() {
			t.Helper()
			tk, err := r.store.Get(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.store.SetReadyHeads(ctx, name, []state.Pull{{Number: 7, Branch: agent.StackBranch(name, 1), Head: "H"}}, tk.Starts); err != nil {
				t.Fatal(err)
			}
		}
		round := func() {
			t.Helper()
			if err := r.d.Round(ctx); err != nil {
				t.Fatal(err)
			}
		}
		endReady()
		round() // the reviewer requested changes on H: woken
		talk = append(talk, gate.Talk{Login: dev, Body: c.answer})
		endReady() // answered, no push
		round()
		talk = append(talk, changes) // read again, and changes requested again
		round()
		if got := r.state(t, name); len(r.actor.wakes) != c.wakes || got != c.want {
			t.Errorf("answer %q: %d wakes, the task is %s; want %d and %s", c.answer, len(r.actor.wakes), got, c.wakes, c.want)
		}
	}
}

// cage review reads the head again as soon as the developer asks, so its
// next change request may come before a round sees the reviewer's turn:
// that request still wakes the developer, and a developer that then ends
// with nothing new is taken to have ended without a push.
func TestAChangeRequestOnReadingAgainIsANewEvent(t *testing.T) {
	const rev, dev, usr = "rev[bot]", "dev[bot]", "usr"
	r := newRig(t, 2)
	r.d.Reviewer, r.d.Developer, r.d.User = rev, dev, usr
	name := r.add(t, state.PROpen)
	talk := []gate.Talk{{Login: rev, State: "CHANGES_REQUESTED", CommitID: "H", ReviewID: 1}}
	r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		s := TaskSnapshot{
			Pulls:    []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "H"}, CI: github.CIResult{State: github.CIPassed}, Talk: talk}},
			Branches: map[string]string{agent.StackBranch(tk.Name, 1): "H"},
		}
		m, why := TaskTurn(tk, s, rev, dev, usr)
		return s, m, why, nil
	}
	endReady := func() {
		t.Helper()
		tk, err := r.store.Get(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.store.SetReadyHeads(ctx, name, []state.Pull{{Number: 7, Branch: agent.StackBranch(name, 1), Head: "H"}}, tk.Starts); err != nil {
			t.Fatal(err)
		}
	}
	round := func() {
		t.Helper()
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	endReady()
	round() // woken on H
	// The developer asks, the reviewer reads H again and requests changes
	// again, and only then the developer ends as ready.
	talk = append(talk, gate.Talk{Login: dev, Body: "<!-- cage:rereview -->\nit is right"},
		gate.Talk{Login: rev, State: "CHANGES_REQUESTED", CommitID: "H", ReviewID: 2})
	endReady()
	round()
	if got := r.state(t, name); len(r.actor.wakes) != 2 || got == state.DesignQuestion {
		t.Fatalf("%d wakes, the task is %s; want 2 wakes and no design question", len(r.actor.wakes), got)
	}
	endReady() // ends with nothing new
	round()
	if got := r.state(t, name); len(r.actor.wakes) != 2 || got != state.DesignQuestion {
		t.Errorf("%d wakes, the task is %s; want 2 wakes and a design question", len(r.actor.wakes), got)
	}
}

// A change request made on reading the head again is told apart from the
// one before it, so a wait that saw the first is cancelled by the second.
func TestAskedOnHeadTellsAReadingAgainApart(t *testing.T) {
	d := &Dispatcher{Reviewer: "rev[bot]", Developer: "dev[bot]", User: "usr"}
	first := gate.Talk{Login: "rev[bot]", State: "CHANGES_REQUESTED", CommitID: "H", ReviewID: 1}
	snap := func(talk ...gate.Talk) TaskSnapshot {
		return TaskSnapshot{Pulls: []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "H"}, Talk: talk}}}
	}
	a := d.askedOnHead(snap(first))
	b := d.askedOnHead(snap(first, gate.Talk{Login: "dev[bot]", Body: "<!-- cage:rereview --> x"}, gate.Talk{Login: "rev[bot]", State: "CHANGES_REQUESTED", CommitID: "H", ReviewID: 2}))
	if a == "" || b == "" || a == b {
		t.Errorf("asked = %q and %q; want two different ones", a, b)
	}
}

// GitHub's rate limit with a reset that is already past does not make the
// loop spin: it waits the interval at least.
func TestRunWaitsTheIntervalWhenTheRateLimitsResetIsPast(t *testing.T) {
	r := newRig(t, 1)
	r.add(t, state.PROpen)
	var rounds atomic.Int64
	r.d.Look = func(context.Context, state.Task) (TaskSnapshot, Mover, string, error) {
		rounds.Add(1)
		return TaskSnapshot{}, "", "", &gate.RateLimitError{Reset: time.Now().Add(-3 * time.Second)}
	}
	c, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := r.d.Run(c); err != nil {
		t.Fatal(err)
	}
	if n := rounds.Load(); n != 1 {
		t.Errorf("%d rounds in less than the interval (%s), want 1", n, r.cfg.interval)
	}
}

// A developer that ended as ready on a head whose CI never runs is woken
// after CIWait. CI that is run again on the head long after the end has its
// own time.
func TestAReadyHeadWhoseCINeverRunsWakesTheDeveloper(t *testing.T) {
	r := newRig(t, 1)
	name := r.add(t, state.PROpen)
	now := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	r.d.Now = func() time.Time { return now }
	ci := github.CIResult{}
	r.d.Look = func(_ context.Context, tk state.Task) (TaskSnapshot, Mover, string, error) {
		s := TaskSnapshot{
			Pulls:    []Snapshot{{Pull: github.OpenPull{Number: 7, Head: "h1"}, CI: ci}},
			Branches: map[string]string{agent.StackBranch(tk.Name, 1): "h1"},
			At:       now,
		}
		m, why := TaskTurn(tk, s, "rev[bot]", "dev[bot]", "usr")
		return s, m, why, nil
	}
	if err := r.store.SetReadyHeads(ctx, name, []state.Pull{{Number: 7, Branch: agent.StackBranch(name, 1), Head: "h1"}}, 1); err != nil {
		t.Fatal(err)
	}
	wakesAfter := func(d time.Duration, want int, what string) {
		t.Helper()
		now = now.Add(d)
		r.round(t)
		if len(r.actor.wakes) != want {
			t.Fatalf("%s: %d wakes, want %d", what, len(r.actor.wakes), want)
		}
	}
	wakesAfter(0, 0, "the first round")
	wakesAfter(CIWait-time.Second, 0, "before CIWait")
	ci.State = github.CIPassed
	wakesAfter(time.Second, 0, "CI passed")
	ci.State = github.CIPending
	wakesAfter(3*CIRunWait, 0, "CI is run again")
	wakesAfter(CIWait, 1, "no result for CIWait")
	if why := r.actor.wakes[0].Why; !strings.Contains(why, "no result on the head for 10m0s") {
		t.Errorf("why = %q", why)
	}
	if tk, _ := r.store.Get(ctx, name); !tk.CISince.IsZero() || len(tk.ReadyHeads) != 0 {
		t.Errorf("after the wake: ready heads %v, CI since %v", tk.ReadyHeads, tk.CISince)
	}
}

func TestWakeOfRateLimit(t *testing.T) {
	w := make(chan struct{})
	if wakeOf(w, nil) == nil || wakeOf(w, &gate.RateLimitError{}) != nil {
		t.Fatal("wakeOf")
	}
}
