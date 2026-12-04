package dispatch

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/state"
)

// PullReader reads what became of a task's pull requests.
type PullReader interface {
	TaskBranches(ctx context.Context, repo, name string) (map[string]string, error)
	OpenTaskPulls(ctx context.Context, repo string, branches []string) ([]github.TaskPull, error)
	PullEndOf(ctx context.Context, repo string, n int) (github.PullEnd, error)
	PullsOfBranch(ctx context.Context, repo, branch string) (github.BranchPulls, error)
}

// End is what became of a task's pull requests, as TaskEnd reads it.
type End int

const (
	// EndNone: the task has no pull request.
	EndNone End = iota
	// EndOpen: one of its pull requests is open; the task goes on.
	EndOpen
	// EndMerged and EndClosed end the task.
	EndMerged
	EndClosed
)

// TaskEnd reads whether the task name has ended, by the one rule of
// ADR-20261204T033039Z-486406ff, which the dispatcher and
// cage agent clean both use:
//
//   - with an open pull request on one of its branches, it has not;
//   - else by the pull requests the developer last ended as ready on: all
//     merged is merged, any closed without a merge is closed;
//   - with no such record, by the newest pull request of each of its
//     branches (those on GitHub, those seen, and its first, in either
//     form), the same way: a pull request opened again on a branch remakes
//     the one before. Not knowing which ended the task, a closed one does
//     not let what depends on it go on.
//
// A branch made while it reads makes it an error: the next read decides.
func TaskEnd(ctx context.Context, gh PullReader, store *state.Store, repo, name string) (End, error) {
	branches, err := gh.TaskBranches(ctx, repo, name)
	if err != nil {
		return EndNone, err
	}
	open, err := gh.OpenTaskPulls(ctx, repo, slices.Sorted(maps.Keys(branches)))
	if err != nil {
		return EndNone, err
	}
	if len(open) > 0 {
		return EndOpen, nil
	}
	// A task the store does not have (cage agent clean finds its worktree)
	// has seen nothing.
	seen, err := store.Pulls(ctx, name)
	if err != nil && !errors.Is(err, state.ErrNotFound) {
		return EndNone, err
	}
	var ready []state.Pull
	for _, p := range seen {
		if p.Head != "" {
			ready = append(ready, p)
		}
	}
	var end End
	if len(ready) > 0 {
		end, err = readyEnd(ctx, gh, repo, ready)
	} else {
		end, err = branchesEnd(ctx, gh, repo, name, branches, seen)
	}
	if err != nil || end != EndMerged && end != EndClosed {
		return end, err
	}
	again, err := gh.TaskBranches(ctx, repo, name)
	if err != nil {
		return EndNone, err
	}
	if !maps.Equal(again, branches) {
		return EndNone, fmt.Errorf("the branches of %s moved while they were read", name)
	}
	return end, nil
}

// readyEnd is the end of the pull requests ended as ready on.
func readyEnd(ctx context.Context, gh PullReader, repo string, ready []state.Pull) (End, error) {
	end := EndMerged
	for _, p := range ready {
		e, err := gh.PullEndOf(ctx, repo, p.Number)
		switch {
		case err != nil:
			return EndNone, err
		case e == github.PullOpen:
			return EndOpen, nil // opened again since it was read
		case e == github.PullClosed:
			end = EndClosed
		}
	}
	return end, nil
}

// branchesEnd is the end by the newest pull request of each branch.
func branchesEnd(ctx context.Context, gh PullReader, repo, name string, branches map[string]string, seen []state.Pull) (End, error) {
	all := map[string]bool{agent.TaskBranch(name): true, agent.StackBranch(name, 1): true}
	for b := range branches {
		all[b] = true
	}
	for _, p := range seen {
		all[p.Branch] = true
	}
	merged, closed := false, false
	for _, b := range slices.Sorted(maps.Keys(all)) {
		st, err := gh.PullsOfBranch(ctx, repo, b)
		switch {
		case err != nil:
			return EndNone, err
		case st.Open > 0:
			return EndOpen, nil
		case st.Merged+st.Closed == 0:
		case st.Last == github.PullMerged:
			merged = true
		default:
			closed = true
		}
	}
	switch {
	case closed:
		return EndClosed, nil
	case merged:
		return EndMerged, nil
	}
	return EndNone, nil
}
