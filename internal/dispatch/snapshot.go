package dispatch

import (
	"context"
	"fmt"

	"github.com/yagihash/cage/internal/agent"
	"github.com/yagihash/cage/internal/gate"
	"github.com/yagihash/cage/internal/github"
	"github.com/yagihash/cage/internal/task"
)

// Snapshot is what GitHub says of a started task, read once a round: whose
// turn it is and what the developer is told both come from it, so that
// they cannot disagree, and a task's pull request is read once
// (ADR-20261201T004307Z-c7a5e86a).
type Snapshot struct {
	// Pull is the task branch's open pull request; its Number is 0 when
	// there is none, and then only Ended is read.
	Pull github.OpenPull
	// Ended says, with no open pull request, that the branch has one that
	// merged or closed.
	Ended bool
	// ReviewerGaveUp says cage review gave up on the head: the task store
	// keeps it on the pull request's review task
	// (ADR-20261201T133514Z-6c4560b8).
	ReviewerGaveUp bool
	// CI is the CI App's check on the pull request's head.
	CI github.CIResult
	// Conflict says that the pull request cannot merge into Base. GitHub
	// computes it lazily: Unsettled says it has not yet, and Conflict is
	// then false.
	Conflict  bool
	Unsettled bool
	Base      string
	// Talk is the reviews and comments of the pull request, in order,
	// without the dismissed reviews (a dismissed review counts as none).
	Talk []gate.Talk
}

// snapshot reads the task's Snapshot. An error leaves the task alone this
// round: nothing is decided on half of it.
func (d *Dispatcher) snapshot(ctx context.Context, t task.Task) (Snapshot, error) {
	var s Snapshot
	var err error
	if s.Pull, err = d.GitHub.OpenPull(ctx, d.Repo, agent.TaskBranch(t.Name)); err != nil {
		return s, err
	}
	if s.Pull.Number == 0 {
		st, err := d.GitHub.PullsOfBranch(ctx, d.Repo, agent.TaskBranch(t.Name))
		s.Ended = st.Merged+st.Closed > 0
		return s, err
	}
	if s.CI, err = d.GitHub.CI(ctx, d.Repo, s.Pull.Head); err != nil {
		return s, err
	}
	mergeable, _, base, err := d.GitHub.PullMergeable(ctx, d.Repo, s.Pull.Number)
	if err != nil {
		return s, err
	}
	s.Conflict, s.Unsettled, s.Base = mergeable != nil && !*mergeable, mergeable == nil, base
	tl, err := d.GitHub.Timeline(ctx, d.Repo, s.Pull.Number)
	if err != nil {
		return s, err
	}
	s.Talk = tl.Live()
	k, ok, err := d.Store.ReviewOf(ctx, d.Repo, s.Pull.Number)
	if err != nil {
		return s, err
	}
	s.ReviewerGaveUp = ok && k.GaveUpHead == s.Pull.Head
	// One head for all of it: a push in the middle would pair CI of the
	// old head with what was said of the new one. The next round reads it
	// again.
	again, err := d.GitHub.OpenPull(ctx, d.Repo, agent.TaskBranch(t.Name))
	if err != nil {
		return s, err
	}
	if again.Number != s.Pull.Number || again.Head != s.Pull.Head {
		return s, fmt.Errorf("the pull request of %s moved while it was read", t.Name)
	}
	return s, nil
}
