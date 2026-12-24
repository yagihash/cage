package dispatch

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

type fakePulls struct {
	by    map[string]github.BranchPulls // by branch
	errs  map[string]error
	ends  map[int]github.PullEnd // by number
	reads int
}

func (p *fakePulls) TaskBranches(_ context.Context, _, name string) (map[string]string, error) {
	out := map[string]string{}
	for b := range p.by {
		if agent.IsTaskBranch(name, b) {
			out[b] = "h"
		}
	}
	for b, err := range p.errs {
		if agent.IsTaskBranch(name, b) && err != nil {
			out[b] = "h"
		}
	}
	return out, nil
}

func (p *fakePulls) OpenTaskPulls(_ context.Context, _ string, branches []string) ([]github.TaskPull, error) {
	var out []github.TaskPull
	for _, b := range branches {
		p.reads++
		if err := p.errs[b]; err != nil {
			return nil, err
		}
		for i := 0; i < p.by[b].Open; i++ {
			out = append(out, github.TaskPull{OpenPull: github.OpenPull{Number: 100 + i}, Branch: b})
		}
	}
	return out, nil
}

func (p *fakePulls) PullEndOf(_ context.Context, _ string, n int) (github.PullEnd, error) {
	return p.ends[n], nil
}

func (p *fakePulls) PullsOfBranch(_ context.Context, _, branch string) (github.BranchPulls, error) {
	p.reads++
	return p.by[branch], p.errs[branch]
}

type fakeCleaner struct {
	busy    map[string]bool
	cleaned []string
	err     error
}

func (c *fakeCleaner) Clean(_ context.Context, t state.Task, to state.State) (bool, error) {
	if c.busy[t.Name] {
		return false, nil
	}
	if c.err != nil {
		return false, c.err
	}
	c.cleaned = append(c.cleaned, t.Name)
	return true, nil
}

func syncRig(t *testing.T) (*rig, *fakePulls, *fakeCleaner) {
	r := newRig(t, 2)
	p := &fakePulls{by: map[string]github.BranchPulls{}, errs: map[string]error{}}
	c := &fakeCleaner{busy: map[string]bool{}}
	r.d.Pulls, r.d.Cleaner = p, c
	return r, p, c
}

// A started task whose pull request has ended moves, before the
// round decides what to start, so what depends on it starts in the same round.
func TestRoundEndsTaskAndStartsWhatDependsOnIt(t *testing.T) {
	r, p, c := syncRig(t)
	a := r.add(t, state.Running)
	b, err := r.store.AddAt(ctx, "b", "", state.Place{}, []string{a})
	if err != nil {
		t.Fatal(err)
	}
	p.by[agent.TaskBranch(a)] = github.BranchPulls{Merged: 1, Last: github.PullMerged}
	// The cleaner ends the task as the real one does.
	r.d.Cleaner = endingCleaner{r.store, c}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.state(t, a); got != state.Merged {
		t.Fatalf("a is %s, want merged", got)
	}
	if len(r.actor.starts) != 1 || r.actor.starts[0] != b.Name {
		t.Fatalf("started %v, want %s", r.actor.starts, b.Name)
	}
}

type endingCleaner struct {
	s *state.Store
	*fakeCleaner
}

func (e endingCleaner) Clean(ctx context.Context, t state.Task, to state.State) (bool, error) {
	done, err := e.fakeCleaner.Clean(ctx, t, to)
	if done {
		err = e.s.End(ctx, t.Name, to)
	}
	return done, err
}

func TestSyncClosedAndBusyAndOpen(t *testing.T) {
	r, p, c := syncRig(t)
	closed, busy, open := r.add(t, state.Running), r.add(t, state.Running), r.add(t, state.Running)
	p.by[agent.TaskBranch(closed)] = github.BranchPulls{Closed: 1, Last: github.PullClosed}
	p.by[agent.TaskBranch(busy)] = github.BranchPulls{Merged: 1, Last: github.PullMerged}
	p.by[agent.TaskBranch(open)] = github.BranchPulls{Open: 1}
	r.busy[busy] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.cleaned) != 1 || c.cleaned[0] != closed {
		t.Fatalf("cleaned %v, want only %s", c.cleaned, closed)
	}
	if got := r.state(t, open); got != state.PROpen {
		t.Fatalf("open is %s, want pr_open", got)
	}
	if got := r.state(t, busy); got != state.Running {
		t.Fatalf("a task with a developer running moved to %s", got)
	}
	// The cleaner found a developer after all: nothing is logged as moved.
	c.busy[closed] = true
	c.cleaned = nil
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.cleaned) != 0 {
		t.Fatalf("cleaned %v with a developer running", c.cleaned)
	}
}

// A GitHub error leaves the task as it is, and the round goes on.
func TestSyncGitHubErrorLeavesTaskAndGoesOn(t *testing.T) {
	r, p, c := syncRig(t)
	bad, good := r.add(t, state.Running), r.add(t, state.Running)
	p.errs[agent.TaskBranch(bad)] = errors.New("502 bad gateway")
	p.by[agent.TaskBranch(good)] = github.BranchPulls{Open: 1}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if r.state(t, bad) != state.Running || r.state(t, good) != state.PROpen || len(c.cleaned) != 0 {
		t.Fatal("the bad task moved, or the good one did not")
	}
	if !strings.Contains(r.logs.String(), "502 bad gateway") {
		t.Fatalf("the error is not logged:\n%s", r.logs)
	}
	// A failed clean is logged too, and the round does not fail.
	p.errs = map[string]error{}
	p.by[agent.TaskBranch(bad)] = github.BranchPulls{Merged: 1, Last: github.PullMerged}
	c.err = errors.New("disk full")
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.logs.String(), "disk full") {
		t.Fatalf("the clean's error is not logged:\n%s", r.logs)
	}
}

func TestSyncRateLimitStopsTheRound(t *testing.T) {
	r, p, _ := syncRig(t)
	a := r.add(t, state.Running)
	p.errs[agent.TaskBranch(a)] = &gate.RateLimitError{}
	err := r.d.Round(ctx)
	var limit *gate.RateLimitError
	if !errors.As(err, &limit) {
		t.Fatalf("got %v, want the rate limit", err)
	}
}

// A dry run says what it would move and changes nothing.
func TestSyncDryRunChangesNothing(t *testing.T) {
	r, p, c := syncRig(t)
	r.d.DryRun = true
	ended, open := r.add(t, state.Running), r.add(t, state.Running)
	p.by[agent.TaskBranch(ended)] = github.BranchPulls{Merged: 1, Last: github.PullMerged}
	p.by[agent.TaskBranch(open)] = github.BranchPulls{Open: 1}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if r.state(t, ended) != state.Running || r.state(t, open) != state.Running || len(c.cleaned) != 0 {
		t.Fatal("a dry run moved a task")
	}
	for _, want := range []string{"would move the task", ended, open} {
		if !strings.Contains(r.logs.String(), want) {
			t.Fatalf("the log lacks %q:\n%s", want, r.logs)
		}
	}
}

// A cancelled task's files are removed at each round, through the
// Cleaner, whatever its pull requests are; a dry run removes nothing.
func TestSyncRemovesCancelledTasks(t *testing.T) {
	r, _, c := syncRig(t)
	w := r.add(t, state.Waiting)
	if err := r.store.Cancel(ctx, w); err != nil {
		t.Fatal(err)
	}
	q := r.add(t, state.Running)
	if _, err := r.store.ForceCancel(ctx, q); err != nil {
		t.Fatal(err)
	}
	r.d.DryRun = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.cleaned) != 0 {
		t.Fatalf("a dry run cleaned %v", c.cleaned)
	}
	r.d.DryRun = false
	// The actor still has a run for q: it waits for a later round.
	r.busy[q] = true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.cleaned, []string{w}) {
		t.Fatalf("cleaned %v with a run for %s", c.cleaned, q)
	}
	c.cleaned = nil
	r.busy[q] = false
	// Without Pulls too: it reads nothing of GitHub.
	r.d.Pulls = nil
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	slices.Sort(c.cleaned)
	if want := []string{w, q}; !slices.Equal(c.cleaned, want) {
		t.Fatalf("cleaned %v, want %v", c.cleaned, want)
	}
	if r.state(t, w) != state.Cancelled || r.state(t, q) != state.Cancelled {
		t.Fatal("a cancelled task moved")
	}
}

// A task that waits on one whose pull request was closed without a merge
// never starts: the user is told once, as the task ends, of each task that
// waits on it.
func TestTheUserIsToldOfATaskThatWaitsOnAClosedOne(t *testing.T) {
	r, p, c := syncRig(t)
	a := r.add(t, state.Running)
	b, err := r.store.AddAt(ctx, "b", "", state.Place{}, []string{a})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Add(ctx, "waits on nothing", ""); err != nil {
		t.Fatal(err)
	}
	p.by[agent.TaskBranch(a)] = github.BranchPulls{Closed: 1, Last: github.PullClosed}
	r.d.Cleaner = endingCleaner{r.store, c}
	for range 3 {
		if err := r.d.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.state(t, a); got != state.Closed {
		t.Fatalf("a is %s, want closed", got)
	}
	if len(r.notify.told) != 1 || r.notify.told[0] != b.Name || !strings.Contains(r.notify.what[0], a) || !strings.Contains(r.notify.what[0], "cage task depend "+b.Name+" --remove "+a) {
		t.Errorf("told %v: %q", r.notify.told, r.notify.what)
	}
	if slices.Contains(r.actor.starts, b.Name) {
		t.Errorf("started %v", r.actor.starts)
	}
}
