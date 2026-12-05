package dispatch

import (
	"errors"
	"testing"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

func TestRoundKeepsTheOpenPullsForTheScreen(t *testing.T) {
	r, p, _ := syncRig(t)
	dir := t.TempDir()
	r.d.PullsDir = dir
	open, busy, none := r.add(t, state.Running), r.add(t, state.Running), r.add(t, state.Running)
	p.by[agent.TaskBranch(open)] = github.BranchPulls{Open: 2}
	p.by[agent.TaskBranch(busy)] = github.BranchPulls{Open: 1}
	_ = none
	r.busy[busy] = true // a developer runs: its draft is shown all the same
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := state.ReadOpenPulls(dir)
	if err != nil || got.At.IsZero() {
		t.Fatalf("pulls = %+v, %v", got, err)
	}
	count := map[string]int{}
	for _, q := range got.Pulls {
		count[q.Task]++
	}
	if count[open] != 2 || count[busy] != 1 || count[none] != 0 {
		t.Errorf("pulls by task = %v", count)
	}
}

func TestAPullsReadThatFailsKeepsWhatWasWrittenOfTheTask(t *testing.T) {
	r, p, _ := syncRig(t)
	dir := t.TempDir()
	r.d.PullsDir = dir
	a, b := r.add(t, state.Running), r.add(t, state.Running)
	p.by[agent.TaskBranch(a)] = github.BranchPulls{Open: 1}
	p.by[agent.TaskBranch(b)] = github.BranchPulls{Open: 1}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	p.errs[agent.TaskBranch(a)] = errors.New("502")
	p.by[agent.TaskBranch(b)] = github.BranchPulls{}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := state.ReadOpenPulls(dir)
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, q := range got.Pulls {
		count[q.Task]++
	}
	if count[a] != 1 || count[b] != 0 {
		t.Errorf("pulls by task = %v; want a kept (its read failed) and b gone (it has none open)", count)
	}
}

func TestNoPullsFileInADryRunOrWithoutADir(t *testing.T) {
	r, p, _ := syncRig(t)
	dir := t.TempDir()
	a := r.add(t, state.Running)
	p.by[agent.TaskBranch(a)] = github.BranchPulls{Open: 1}
	r.d.PullsDir, r.d.DryRun = dir, true
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := state.ReadOpenPulls(dir); err == nil {
		t.Error("a dry run kept the pulls")
	}
}

func TestTheTimeStaysTheOldOneWhenATasksReadFailed(t *testing.T) {
	r, p, _ := syncRig(t)
	dir := t.TempDir()
	r.d.PullsDir = dir
	a := r.add(t, state.Running)
	p.by[agent.TaskBranch(a)] = github.BranchPulls{Open: 1}
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	first, _ := state.ReadOpenPulls(dir)
	p.errs[agent.TaskBranch(a)] = errors.New("502")
	if err := r.d.Round(ctx); err != nil {
		t.Fatal(err)
	}
	again, _ := state.ReadOpenPulls(dir)
	if !again.At.Equal(first.At) || len(again.Pulls) != 1 {
		t.Errorf("at %v then %v, pulls %v; want the first time kept with the entry", first.At, again.At, again.Pulls)
	}
}
